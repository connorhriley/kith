package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
)

type askPayload struct {
	ToolName       string            `json:"tool_name"`
	ToolInput      json.RawMessage   `json:"tool_input"`
	Suggestions    []json.RawMessage `json:"permission_suggestions"`
	TranscriptPath string            `json:"transcript_path"`
	AgentID        string            `json:"agent_id"`
}

// Codex shows its own prompt only after the hook ends, so the hook gives up once the user looks at Codex, and
// after a while in any case: they may be using Codex from another device.
const (
	codexHold         = 2 * time.Minute
	codexHoldTerminal = 30 * time.Second
)

// codexYield ends the wait of a Codex prompt when Codex should ask the user itself.
func codexYield(ctx context.Context, sock, sessionID string, host moduleapi.HostContext) {
	began := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(700 * time.Millisecond):
		}
		limit := codexHold
		switch proc.WhereIsUser(host) {
		case proc.AtAgent:
			limit = 0
		case proc.AtFleet:
			limit = codexHoldTerminal
		}
		if time.Since(began) >= limit {
			var ignored map[string]any
			_ = daemon.NewClient(sock).Call("session.defer", engine.SessionAsk{SessionKey: sessionID}, &ignored)
			return
		}
	}
}

// codexHandBack lets Codex ask at once, and tells Fleet that it is asking.
func codexHandBack(opts Options, p askPayload, sessionID string) {
	var ignored map[string]any
	_ = daemon.NewClient(opts.SocketPath).Call("session.asking", engine.SessionAsk{
		SessionKey: sessionID, Client: opts.Client, Tool: p.ToolName, Input: p.ToolInput,
	}, &ignored)
}

// runAsk offers an agent's prompt to Fleet and prints the user's decision. Claude shows its own prompt at the
// same time. On any doubt this ends without deciding anything, and the agent asks the user itself.
func runAsk(opts Options, raw []byte, sessionID string, owner int) int {
	var p askPayload
	if json.Unmarshal(raw, &p) != nil || p.ToolName == "" {
		return 0
	}
	if canPrompt, _ := proc.Attendance(owner); !canPrompt {
		return 0
	}
	codex := opts.Client == "codex"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	call := toolCall{path: p.transcript(sessionID), tool: p.ToolName}
	_ = json.Unmarshal(p.ToolInput, &call.input)
	if codex {
		host := proc.CaptureHostContext(owner, "")
		if proc.WhereIsUser(host) == proc.AtAgent {
			codexHandBack(opts, p, sessionID)
			return 0
		}
		go watch(ctx, cancel, owner, func() bool { return false })
		go codexYield(ctx, opts.SocketPath, sessionID, host)
	} else {
		go watch(ctx, cancel, owner, call.answered)
	}

	suggestions, _ := json.Marshal(p.Suggestions)
	var ans *engine.AskAnswer
	holdUntil(ctx, opts.SocketPath, "hook.ask", engine.SessionAsk{
		SessionKey: sessionID, Client: opts.Client, Blocking: codex, Tool: p.ToolName, Input: p.ToolInput, Suggestions: suggestions,
	}, &ans)
	if ans == nil || ctx.Err() != nil {
		return 0
	}
	writeJSON(opts.Stdout, map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PermissionRequest",
		"decision":      p.decision(*ans, opts.Client),
	}})
	return 0
}

// runWait sits with an idle Claude session. Exit code 2 from this background hook starts a new turn with
// what it printed.
func runWait(opts Options, sessionID string, owner int) int {
	if _, staysOpen := proc.Attendance(owner); !staysOpen {
		return 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watch(ctx, cancel, owner, func() bool { return false })
	var text *string
	holdUntil(ctx, opts.SocketPath, "hook.wait", engine.SessionMessage{SessionKey: sessionID}, &text)
	if text == nil || *text == "" {
		return 0
	}
	fmt.Fprintln(opts.Stderr, "The user sent you this from Kith Fleet:\n\n"+*text)
	return 2
}

// holdUntil waits on kithd for an answer. It reconnects when kithd restarts, but never starts one itself: a
// hook left over from before an upgrade would bring back the old version.
func holdUntil(ctx context.Context, sock, method string, params, out any) {
	dc := daemon.NewClient(sock)
	for failures := 0; failures < 30 && ctx.Err() == nil; failures++ {
		began := time.Now()
		err := dc.Hold(ctx, method, params, out)
		if err == nil || !errors.Is(err, daemon.ErrDisconnected) {
			return
		}
		if time.Since(began) > time.Minute {
			failures = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// watch cancels once done reports true or the agent has exited.
func watch(ctx context.Context, cancel context.CancelFunc, owner int, done func() bool) {
	started := proc.StartTime(owner)
	tick := time.NewTicker(700 * time.Millisecond)
	defer tick.Stop()
	for {
		if done() || os.Getppid() <= 1 || !proc.IsAlive(owner, started) {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (p askPayload) transcript(sessionID string) string {
	if p.AgentID != "" && p.AgentID != sessionID {
		sub := filepath.Join(strings.TrimSuffix(p.TranscriptPath, ".jsonl"), "subagents", "agent-"+filepath.Base(p.AgentID)+".jsonl")
		if _, err := os.Stat(sub); err == nil {
			return sub
		}
	}
	return p.TranscriptPath
}

func (p askPayload) decision(ans engine.AskAnswer, client string) map[string]any {
	if !ans.Allow {
		msg := "The user said no to this in Kith Fleet."
		if text := strings.TrimSpace(ans.Message); text != "" {
			msg = "The user said no to this in Kith Fleet, and wrote:\n\n" + text
		}
		return map[string]any{"behavior": "deny", "message": msg}
	}
	d := map[string]any{"behavior": "allow"}
	if client == "codex" {
		return d // It refuses the request if any other field is set.
	}
	switch p.ToolName {
	case "AskUserQuestion", "ExitPlanMode": // These need their input back, with the answers in it.
		in := map[string]any{}
		_ = json.Unmarshal(p.ToolInput, &in)
		if p.ToolName == "AskUserQuestion" {
			in["answers"] = ans.Answers
		}
		d["updatedInput"] = in
	}
	if rules := AllowRules(p.Suggestions); ans.Always && len(rules) > 0 {
		d["updatedPermissions"] = rules
	}
	return d
}

// AllowRules picks the suggestions that save an allow rule. Others would change the session's mode or open
// up whole directories, which "always allow this" doesn't mean.
func AllowRules(suggestions []json.RawMessage) []json.RawMessage {
	var out []json.RawMessage
	for _, s := range suggestions {
		var v struct {
			Type     string `json:"type"`
			Behavior string `json:"behavior"`
		}
		if json.Unmarshal(s, &v) == nil && v.Type == "addRules" && v.Behavior == "allow" {
			out = append(out, s)
		}
	}
	return out
}

// toolCall finds one tool call in a transcript and notices when it has a result. Claude doesn't tell a
// hook that the user answered in Claude itself.
type toolCall struct {
	path, tool string
	input      any
	id         string
	seen       time.Time
}

func (c *toolCall) answered() bool {
	fi, err := os.Stat(c.path)
	if err != nil || fi.ModTime().Equal(c.seen) {
		return false
	}
	c.seen = fi.ModTime()
	tail := string(proc.ReadTail(c.path, 1024*1024))
	results := make(map[string]bool)
	type use struct {
		id    string
		exact bool
	}
	type block struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Name      string `json:"name"`
		Input     any    `json:"input"`
		ToolUseID string `json:"tool_use_id"`
	}
	var uses []use
	for line := range strings.SplitSeq(tail, "\n") {
		if !strings.Contains(line, "tool_use") {
			continue
		}
		var rec struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			Block *block `json:"block"` // a tool called from inside a script has its own row
		}
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		var blocks []block
		_ = json.Unmarshal(rec.Message.Content, &blocks)
		if rec.Block != nil {
			blocks = append(blocks, *rec.Block)
		}
		for _, b := range blocks {
			switch {
			case b.Type == "tool_result":
				results[b.ToolUseID] = true
			case b.Type == "tool_use" && b.Name == c.tool:
				uses = append(uses, use{b.ID, reflect.DeepEqual(b.Input, c.input)})
			}
		}
	}
	if c.id == "" {
		// Lock on to an unanswered call: an identical earlier one already has its result.
		for _, u := range uses {
			if !results[u.id] && (u.exact || c.id == "") {
				c.id = u.id
				if u.exact {
					break
				}
			}
		}
	}
	return c.id != "" && results[c.id]
}
