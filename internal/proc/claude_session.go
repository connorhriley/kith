package proc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/connorhriley/kith/internal/moduleapi"
)

// claudeSession is what Claude Code publishes about a running process in ~/.claude/sessions/<pid>.json.
type claudeSession struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	CWD             string `json:"cwd"`
	Name            string `json:"name"`
	HostSessionID   string `json:"hostSessionId"` // set by the desktop app
	Status          string `json:"status"`        // busy | idle | waiting (on the user)
	StatusUpdatedAt int64  `json:"statusUpdatedAt"`
}

// applyClaudeSession fills a with the exact session its process is running. It reports false when
// Claude published nothing usable, and the caller falls back to guessing from the newest transcript.
func applyClaudeSession(home string, a *moduleapi.DiscoveredAgent) bool {
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "sessions", strconv.Itoa(a.PID)+".json"))
	if err != nil {
		return false
	}
	var s claudeSession
	if json.Unmarshal(raw, &s) != nil || s.PID != a.PID || s.SessionID == "" || filepath.Base(s.SessionID) != s.SessionID {
		return false
	}
	log := readClaudeLog(claudeLogPath(home, s.CWD, s.SessionID))
	name := cleanText(s.Name, 90)
	at := s.StatusUpdatedAt
	var state, detail string
	switch {
	case log.question != "":
		state, detail = moduleapi.StateNeedsInput, log.question
	case s.Status == "waiting":
		state, detail = moduleapi.StateNeedsInput, firstNonEmptyStr(log.innerQuestion, "Waiting for you")
	case s.Status == "busy":
		state, detail = moduleapi.StateWorking, firstNonEmptyStr(log.activity, "Thinking")
		at = max(at, log.modifiedAt)
	case s.Status == "idle":
		state, detail = moduleapi.StateIdle, firstNonEmptyStr(firstSentence(log.lastMessage), "Finished")
	case s.Status == "":
		return false
	default: // A status this version doesn't know. Which session it is still holds.
		state, detail = moduleapi.StateWorking, firstNonEmptyStr(log.activity, "Working")
	}
	a.SessionKey, a.SessionName = s.SessionID, name
	a.Host.AppSessionID = s.HostSessionID
	a.LastPrompt, a.LastMessage = log.lastPrompt, log.lastMessage
	a.ActivityState, a.ActivityDetail, a.LastActivityAt = state, detail, at
	return true
}

func claudeLogPath(home, cwd, sessionID string) string {
	projects := filepath.Join(home, ".claude", "projects")
	p := filepath.Join(projects, encodeClaudeProjectDir(filepath.Clean(cwd)), sessionID+".jsonl")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if hits, _ := filepath.Glob(filepath.Join(projects, "*", sessionID+".jsonl")); len(hits) > 0 {
		return hits[0]
	}
	return p
}

type claudeLog struct {
	lastPrompt, lastMessage string
	activity                string // what the latest tool call is doing
	question                string // set while a question to the user is unanswered
	innerQuestion           string // the same, asked from inside a script the agent runs
	modifiedAt              int64
}

// readClaudeLog reads the end of a transcript, newest entry first.
func readClaudeLog(path string) claudeLog {
	var out claudeLog
	if fi, err := os.Stat(path); err == nil {
		out.modifiedAt = fi.ModTime().UnixMilli()
	}
	lines := strings.Split(string(readTailBytes(path, 384*1024)), "\n")
	answered := false // a user or tool-result entry is newer than the entry being read
	innerDone := make(map[string]bool)
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || line[0] != '{' {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			LastPrompt  string `json:"lastPrompt"`
			Message     struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			Block struct { // a tool called from inside a script
				Type      string         `json:"type"`
				ID        string         `json:"id"`
				Name      string         `json:"name"`
				Input     map[string]any `json:"input"`
				ToolUseID string         `json:"tool_use_id"`
			} `json:"block"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.IsSidechain {
			continue
		}
		switch rec.Type {
		case "last-prompt":
			if out.lastPrompt == "" && !strings.HasPrefix(strings.TrimSpace(rec.LastPrompt), "<") {
				out.lastPrompt = cleanText(rec.LastPrompt, 600)
			}
		case "user":
			answered = true
		case "host-row":
			b := rec.Block
			if b.Type == "tool_result" {
				innerDone[b.ToolUseID] = true
			} else if (b.Name == "AskUserQuestion" || b.Name == "ExitPlanMode") && !innerDone[b.ID] && out.innerQuestion == "" {
				out.innerQuestion = describeToolUse(b.Name, b.Input)
			}
		case "assistant":
			var blocks []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			}
			_ = json.Unmarshal(rec.Message.Content, &blocks)
			for j := len(blocks) - 1; j >= 0; j-- {
				b := blocks[j]
				if b.Type == "text" && out.lastMessage == "" {
					out.lastMessage = cleanText(b.Text, 2400)
				}
				if b.Type != "tool_use" || out.activity != "" {
					continue
				}
				out.activity = describeToolUse(b.Name, b.Input)
				if !answered && (b.Name == "AskUserQuestion" || b.Name == "ExitPlanMode") {
					out.question = out.activity
				}
			}
		}
		if out.lastPrompt != "" && out.lastMessage != "" && out.activity != "" {
			break
		}
	}
	return out
}

// describeToolUse says what a tool call is doing in plain words, or "" for calls that only wait.
func describeToolUse(name string, in map[string]any) string {
	str := func(k string) string { s, _ := in[k].(string); return cleanText(s, 110) }
	switch name {
	case "Poll", "TaskOutput", "BashOutput":
		return ""
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return "Editing " + filepath.Base(firstNonEmptyStr(str("file_path"), str("notebook_path"), "a file"))
	case "Read":
		return "Reading " + filepath.Base(firstNonEmptyStr(str("file_path"), "a file"))
	case "Grep", "Glob":
		return "Searching the code"
	case "WebSearch", "WebFetch":
		return "Looking something up on the web"
	case "Agent", "Task":
		return firstNonEmptyStr(str("description"), "Waiting on a helper agent")
	case "ExitPlanMode":
		return "Has a plan for you to approve"
	case "AskUserQuestion":
		if qs, _ := in["questions"].([]any); len(qs) > 0 {
			if q, _ := qs[0].(map[string]any); q != nil {
				if text, _ := q["question"].(string); text != "" {
					return cleanText(text, 160)
				}
			}
		}
		return "Asked you a question"
	case "Bash", "REPL":
		if d := str("description"); d != "" {
			return d
		}
		if c := str("command"); c != "" {
			return "Running " + c
		}
		return "Running a script"
	}
	if parts := strings.Split(name, "__"); len(parts) == 3 && parts[0] == "mcp" {
		name = strings.ReplaceAll(parts[2], "_", " ")
	}
	return "Using " + name
}

// cleanText drops control characters, so a transcript cannot send escape codes to the terminal, and
// caps the length in runes.
func cleanText(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > limit {
		return strings.TrimSpace(string(r[:limit-1])) + "…"
	}
	return s
}

func firstSentence(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.TrimLeft(strings.NewReplacer("**", "", "`", "").Replace(s), "# ")
	for i := 1; i+1 < len(s); i++ {
		if strings.ContainsRune(".!?", rune(s[i])) && s[i+1] == ' ' {
			s = s[:i+1]
			break
		}
	}
	return cleanText(s, 140)
}

// applySessionLog records what a is doing, from its exact session when known.
func applySessionLog(a *moduleapi.DiscoveredAgent) {
	if home, err := os.UserHomeDir(); err == nil && a.Client == "claude" && applyClaudeSession(home, a) {
		return
	}
	if a.Client == "codex" && applyCodexSession(codexHome(), a, time.Now()) {
		return
	}
	sig := InspectAgentTranscript(a.Client, firstNonEmptyStr(a.CWD, a.RepoRoot))
	a.TaskTitle, a.LastTool = sig.TaskTitle, sig.LastTool
	a.ActivityState, a.ActivityDetail, a.LastActivityAt = sig.ActivityState, sig.ActivityDetail, sig.LastActivityAt
	if a.LastActivityAt == 0 {
		a.LastActivityAt = time.Now().UnixMilli()
	}
}
