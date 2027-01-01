package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// SessionAsk is a prompt an agent is showing right now: a question, a plan, or a tool it needs permission
// for. The same prompt stays open in the agent's own window, and whichever is answered first wins.
type SessionAsk struct {
	ID          string          `json:"id"`
	SessionKey  string          `json:"sessionKey"` // the client's own session id
	Client      string          `json:"client,omitempty"`
	Tool        string          `json:"tool"`
	Input       json.RawMessage `json:"input,omitempty"`
	Suggestions json.RawMessage `json:"suggestions,omitempty"` // permission rules the client offers to save
	AskedAt     int64           `json:"askedAt"`

	// Blocking means the client shows nothing until the hook returns. Once Deferred, only the client can answer.
	Blocking bool `json:"blocking,omitempty"`
	Deferred bool `json:"deferred,omitempty"`
}

// AskAnswer is what the user decided. Answers maps each question's text to the chosen or typed answer.
type AskAnswer struct {
	ID      string            `json:"id"`
	Allow   bool              `json:"allow"`
	Always  bool              `json:"always,omitempty"` // also save the rules the client suggested
	Answers map[string]string `json:"answers,omitempty"`
	Message string            `json:"message,omitempty"` // with a refusal: what to do instead
}

// SessionLive is what Kith can do for running sessions at this moment.
type SessionLive struct {
	Asks      []SessionAsk     `json:"asks"`
	Listening []string         `json:"listening"` // idle sessions that a message would wake
	Messages  []SessionMessage `json:"messages"`
	Sent      []SessionMessage `json:"sent,omitempty"` // delivered ones that a newer message replaced
}

type openAsk struct {
	SessionAsk
	answer chan AskAnswer
}

// OpenAsk records a prompt. The channel yields the answer, or closes when the prompt no longer matters.
func (e *Engine) OpenAsk(a SessionAsk) (string, <-chan AskAnswer) {
	var id [8]byte
	_, _ = rand.Read(id[:])
	a.ID, a.AskedAt = hex.EncodeToString(id[:]), time.Now().UnixMilli()
	o := &openAsk{SessionAsk: a, answer: make(chan AskAnswer, 1)}
	e.mu.Lock()
	e.asks[a.ID] = o
	e.mu.Unlock()
	e.broadcast("ask_opened", "")
	return a.ID, o.answer
}

// DeferAsks hands a session's blocking prompts back to the client, which then shows its own.
func (e *Engine) DeferAsks(key string) {
	changed := false
	e.mu.Lock()
	for id, o := range e.asks {
		if o.SessionKey == key && o.Blocking {
			close(o.answer)
			delete(e.asks, id)
			o.Deferred, o.Blocking = true, false
			e.deferred[id] = deferredAsk{o.SessionAsk, time.Now()}
			changed = true
		}
	}
	e.mu.Unlock()
	if changed {
		e.broadcast("ask_deferred", "")
	}
}

// NoteAsk records a prompt that only the client can answer.
func (e *Engine) NoteAsk(a SessionAsk) {
	var id [8]byte
	_, _ = rand.Read(id[:])
	a.ID, a.AskedAt, a.Deferred = hex.EncodeToString(id[:]), time.Now().UnixMilli(), true
	e.mu.Lock()
	e.deferred[a.ID] = deferredAsk{a, time.Now()}
	e.mu.Unlock()
	e.broadcast("ask_deferred", "")
}

type deferredAsk struct {
	SessionAsk
	since time.Time
}

// dropDeferredLocked forgets deferred prompts once the session does something else. A call that started
// alongside the prompt may still report in the first moment.
func (e *Engine) dropDeferredLocked(key string, grace time.Duration) bool {
	before := len(e.deferred)
	maps.DeleteFunc(e.deferred, func(_ string, d deferredAsk) bool {
		return d.SessionKey == key && time.Since(d.since) >= grace
	})
	return len(e.deferred) != before
}

// CloseAsk forgets a prompt whose hook has gone.
func (e *Engine) CloseAsk(id string) {
	e.mu.Lock()
	_, open := e.asks[id]
	delete(e.asks, id)
	e.mu.Unlock()
	if open {
		e.broadcast("ask_closed", "")
	}
}

// AnswerAsk passes the user's decision to the waiting hook.
func (e *Engine) AnswerAsk(ans AskAnswer) error {
	e.mu.Lock()
	o, ok := e.asks[ans.ID]
	if !ok {
		e.mu.Unlock()
		return errors.New("that has already been answered")
	}
	if ans.Allow && o.Tool == "AskUserQuestion" {
		var in struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		_ = json.Unmarshal(o.Input, &in)
		for _, q := range in.Questions {
			if strings.TrimSpace(ans.Answers[q.Question]) == "" {
				e.mu.Unlock()
				return errors.New("answer every question first")
			}
		}
	}
	delete(e.asks, ans.ID)
	o.answer <- ans
	e.mu.Unlock()
	e.broadcast("ask_closed", "")
	return nil
}

// ListenForMessage waits for a message on behalf of an idle session. A newer listener replaces an older one,
// whose channel closes.
func (e *Engine) ListenForMessage(key string) <-chan string {
	ch := make(chan string, 1)
	e.mu.Lock()
	if old, ok := e.listeners[key]; ok {
		close(old)
	}
	if m, ok := e.messages[key]; ok && m.DeliveredAt == 0 {
		delete(e.listeners, key)
		m.DeliveredAt = time.Now().UnixMilli()
		e.messages[key] = m
		ch <- m.Text
	} else {
		e.listeners[key] = ch
	}
	e.mu.Unlock()
	e.broadcast("session_listening", "")
	return ch
}

// StopListening removes ch if it is still the listener for key.
func (e *Engine) StopListening(key string, ch <-chan string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cur, ok := e.listeners[key]; ok && (<-chan string)(cur) == ch {
		delete(e.listeners, key)
	}
}

// SessionMoved notes that a session's main agent did something, so it is no longer idle. With a new prompt,
// nothing it asked before is still open.
func (e *Engine) SessionMoved(key, scope string, prompted bool) {
	key = strings.TrimSpace(key)
	if key == "" || strings.TrimSpace(scope) != "" {
		return
	}
	e.mu.Lock()
	if ch, ok := e.listeners[key]; ok {
		close(ch)
		delete(e.listeners, key)
	}
	settled := e.dropDeferredLocked(key, time.Second)
	e.mu.Unlock()
	if settled {
		e.broadcast("ask_closed", "")
	}
	if prompted {
		e.SettleAsks(key, scope)
	}
}

// SettleAsks closes the prompts of a session whose main agent has stopped or moved on.
func (e *Engine) SettleAsks(key, scope string) {
	key = strings.TrimSpace(key)
	if key == "" || strings.TrimSpace(scope) != "" {
		return
	}
	e.mu.Lock()
	changed := e.dropDeferredLocked(key, 0)
	for id, o := range e.asks {
		if o.SessionKey == key {
			close(o.answer)
			delete(e.asks, id)
			changed = true
		}
	}
	e.mu.Unlock()
	if changed {
		e.broadcast("ask_closed", "")
	}
}

// SessionLive lists open prompts, oldest first, with idle sessions that can be woken and recent messages.
func (e *Engine) SessionLive() SessionLive {
	out := SessionLive{Asks: []SessionAsk{}, Listening: []string{}, Messages: e.SessionMessages()}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, o := range e.asks {
		out.Asks = append(out.Asks, o.SessionAsk)
	}
	for _, d := range e.deferred {
		out.Asks = append(out.Asks, d.SessionAsk)
	}
	slices.SortFunc(out.Asks, func(a, b SessionAsk) int { return int(a.AskedAt - b.AskedAt) })
	for key := range e.listeners {
		out.Listening = append(out.Listening, key)
	}
	slices.Sort(out.Listening)
	out.Sent = slices.Clone(e.sent)
	return out
}
