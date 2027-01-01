package engine

import (
	"errors"
	"strings"
	"time"
)

const (
	maxMessageBytes = 16 * 1024
	messageKeep     = 12 * time.Hour
)

// SessionMessage is something the user wrote for a running agent. Kith's hook hands it over at the agent's
// next tool call, or when the agent is about to stop.
type SessionMessage struct {
	SessionKey  string `json:"sessionKey"` // the client's own session id
	Text        string `json:"text"`
	SentAt      int64  `json:"sentAt"`
	DeliveredAt int64  `json:"deliveredAt,omitempty"`
}

// SetSessionMessage queues text for a session, replacing whatever is still waiting. Empty text withdraws it.
func (e *Engine) SetSessionMessage(key, text string) error {
	key, text = strings.TrimSpace(key), strings.TrimSpace(text)
	if key == "" {
		return errors.New("sessionKey is required")
	}
	if len(text) > maxMessageBytes {
		return errors.New("that message is too long; keep it under 16 KB")
	}
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, m := range e.messages {
		if now.Sub(time.UnixMilli(m.SentAt)) > messageKeep {
			delete(e.messages, k)
		}
	}
	if text == "" {
		if m, ok := e.messages[key]; ok && m.DeliveredAt > 0 {
			return errors.New("it already has that message")
		}
		delete(e.messages, key)
		return nil
	}
	if old, ok := e.messages[key]; ok && old.DeliveredAt > 0 {
		if e.sent = append(e.sent, old); len(e.sent) > 200 {
			e.sent = e.sent[1:]
		}
	}
	m := SessionMessage{SessionKey: key, Text: text, SentAt: now.UnixMilli()}
	if ch, ok := e.listeners[key]; ok { // It is idle: this wakes it now.
		delete(e.listeners, key)
		m.DeliveredAt = now.UnixMilli()
		ch <- text
	}
	e.messages[key] = m
	return nil
}

// SessionMessages lists queued and recently delivered messages.
func (e *Engine) SessionMessages() []SessionMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]SessionMessage, 0, len(e.messages))
	for _, m := range e.messages {
		out = append(out, m)
	}
	return out
}

// TakeSessionMessage hands over the waiting message, once. Only hooks for Claude Code and Codex can
// pass one on, and
// a subagent (non-empty scope) must not swallow what was meant for the main agent.
func (e *Engine) TakeSessionMessage(client, key, scope string) string {
	if (client != "claude" && client != "codex") || strings.TrimSpace(scope) != "" {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.messages[strings.TrimSpace(key)]
	if !ok || m.DeliveredAt > 0 {
		return ""
	}
	m.DeliveredAt = time.Now().UnixMilli()
	e.messages[m.SessionKey] = m
	return m.Text
}
