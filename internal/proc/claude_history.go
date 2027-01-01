package proc

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"
)

// HistoryEntry is one step of a session as a person would retell it.
type HistoryEntry struct {
	Who   string   `json:"who"` // you | agent | did
	Text  string   `json:"text,omitempty"`
	Steps []string `json:"steps,omitempty"` // for "did": what it did, in order
	At    int64    `json:"at"`
}

// ClaudeHistory retells the recent part of a Claude session: what was asked, what it said, and what it did
// in between. sessionID and cwd come from Claude's own session record.
func ClaudeHistory(cwd, sessionID string, limit int) []HistoryEntry {
	home, err := os.UserHomeDir()
	if err != nil || sessionID == "" || strings.ContainsAny(sessionID, "/\\*?[") {
		return nil
	}
	return readClaudeHistory(claudeLogPath(home, cwd, sessionID), limit)
}

func readClaudeHistory(path string, limit int) []HistoryEntry {
	var out []HistoryEntry
	add := func(who, text string, at int64) {
		if text = cleanText(text, 6000); text != "" {
			out = append(out, HistoryEntry{Who: who, Text: text, At: at})
		}
	}
	for line := range strings.SplitSeq(string(readTailBytes(path, 2*1024*1024)), "\n") {
		if !strings.Contains(line, `"type":"user"`) && !strings.Contains(line, `"type":"assistant"`) {
			continue
		}
		var rec struct {
			Type      string    `json:"type"`
			Sidechain bool      `json:"isSidechain"`
			Meta      bool      `json:"isMeta"`
			Summary   bool      `json:"isCompactSummary"`
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			ToolUseResult json.RawMessage `json:"toolUseResult"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Sidechain || rec.Meta || rec.Summary {
			continue
		}
		at := rec.Timestamp.UnixMilli()
		var blocks []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		}
		var plain string
		if json.Unmarshal(rec.Message.Content, &plain) != nil {
			_ = json.Unmarshal(rec.Message.Content, &blocks)
		}
		switch rec.Type {
		case "user":
			for _, b := range blocks {
				if b.Type == "text" && !strings.HasPrefix(strings.TrimSpace(b.Text), "<") {
					plain += b.Text + "\n"
				}
			}
			// Text that starts with a tag comes from the app, not from a person.
			if !strings.HasPrefix(strings.TrimSpace(plain), "<") {
				add("you", plain, at)
			}
			var res struct {
				Questions []struct {
					Question string `json:"question"`
				} `json:"questions"`
				Answers map[string]string `json:"answers"`
			}
			if json.Unmarshal(rec.ToolUseResult, &res) == nil {
				for _, q := range res.Questions {
					add("agent", q.Question, at)
					add("you", res.Answers[q.Question], at)
				}
			}
		case "assistant":
			for _, b := range blocks {
				switch b.Type {
				case "text":
					add("agent", b.Text, at)
				case "tool_use":
					step := describeToolUse(b.Name, b.Input)
					if step == "" || b.Name == "AskUserQuestion" {
						continue
					}
					if n := len(out); n == 0 || out[n-1].Who != "did" {
						out = append(out, HistoryEntry{Who: "did", At: at})
					}
					last := &out[len(out)-1]
					if n := len(last.Steps); n == 0 || last.Steps[n-1] != step {
						last.Steps = append(last.Steps, step)
					}
				}
			}
		}
	}
	if len(out) > limit {
		out = slices.Clone(out[len(out)-limit:])
	}
	return out
}
