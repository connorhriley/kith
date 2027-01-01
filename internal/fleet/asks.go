package fleet

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/hook"
	"github.com/connorhriley/kith/internal/moduleapi"
)

// Ask is a prompt the user can answer from Fleet.
type Ask struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"` // question | plan | permission
	Title     string        `json:"title"`
	Detail    string        `json:"detail,omitempty"` // the whole command, edit or plan
	Reason    string        `json:"reason,omitempty"` // why the agent wants it, in its words
	Always    string        `json:"always,omitempty"` // the rule that "always allow" would save
	Questions []AskQuestion `json:"questions,omitempty"`
	AskedAt   int64         `json:"askedAt"`
}

type AskQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
	Options     []AskOption `json:"options"`
}

type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

func describeAsk(a engine.SessionAsk) Ask {
	out := Ask{ID: a.ID, AskedAt: a.AskedAt, Kind: "permission"}
	var in map[string]any
	_ = json.Unmarshal(a.Input, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch a.Tool {
	case "AskUserQuestion":
		var q struct {
			Questions []AskQuestion `json:"questions"`
		}
		if json.Unmarshal(a.Input, &q) == nil && len(q.Questions) > 0 {
			out.Kind, out.Questions, out.Title = "question", q.Questions, q.Questions[0].Question
			return out
		}
		out.Title = "Has a question for you"
	case "ExitPlanMode":
		out.Kind, out.Title, out.Detail = "plan", "Approve this plan?", str("plan")
		return out
	case "Bash":
		out.Title, out.Detail = "Run this command?", str("command")
		if a.Client == "codex" {
			out.Reason = str("description")
		}
	case "apply_patch":
		out.Title, out.Detail, out.Reason = "Apply this patch?", str("command"), str("description")
	case "Write":
		out.Title, out.Detail = "Write "+str("file_path")+"?", str("content")
	case "Edit":
		out.Title = "Edit " + str("file_path") + "?"
		out.Detail = prefixLines("- ", str("old_string")) + "\n" + prefixLines("+ ", str("new_string"))
	case "WebFetch":
		out.Title, out.Detail = "Fetch this page?", str("url")
	default:
		name := a.Tool
		if parts := strings.Split(name, "__"); len(parts) == 3 && parts[0] == "mcp" {
			name = parts[2] + " from " + parts[1]
		}
		out.Title = "Use " + name + "?"
	}
	if out.Detail == "" {
		var pretty bytes.Buffer
		if json.Indent(&pretty, a.Input, "", "  ") == nil {
			out.Detail = pretty.String()
		}
	}
	out.Always = allowRuleText(a.Suggestions)
	return out
}

func prefixLines(prefix, s string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// allowRuleText spells out what "always allow" would save, such as "Bash(npm test)".
func allowRuleText(raw json.RawMessage) string {
	var all []json.RawMessage
	_ = json.Unmarshal(raw, &all)
	var names []string
	for _, s := range hook.AllowRules(all) {
		var v struct {
			Rules []struct {
				ToolName    string `json:"toolName"`
				RuleContent string `json:"ruleContent"`
			} `json:"rules"`
		}
		_ = json.Unmarshal(s, &v)
		for _, r := range v.Rules {
			if r.RuleContent != "" {
				names = append(names, r.ToolName+"("+r.RuleContent+")")
			} else {
				names = append(names, "every "+r.ToolName)
			}
		}
	}
	return strings.Join(names, ", ")
}

// applyLive adds what kithd knows at this moment: open prompts, idle agents it can wake, and messages.
func applyLive(items []Item, live engine.SessionLive) {
	byKey := make(map[string]*Item)
	for i := range items {
		if items[i].SessionKey != "" && items[i].RunID == "" {
			byKey[items[i].SessionKey] = &items[i]
		}
	}
	for _, a := range live.Asks {
		it := byKey[a.SessionKey]
		if it == nil || it.Ask != nil {
			continue // One at a time, oldest first.
		}
		if a.Deferred && it.State == moduleapi.StateIdle {
			continue // The turn was interrupted, which no hook reports.
		}
		ask := describeAsk(a)
		if !a.Deferred {
			it.Ask = &ask
		}
		it.State, it.UpdatedAt = moduleapi.StateNeedsInput, a.AskedAt
		it.Subtitle = ask.Title
		if ask.Kind == "permission" && ask.Detail != "" && strings.HasSuffix(ask.Title, "this command?") {
			it.Subtitle = "Wants to run " + firstLine(ask.Detail, 90)
		}
		it.StateDetail = it.Subtitle
	}
	for _, key := range live.Listening {
		if it := byKey[key]; it != nil {
			it.canWake = true
		}
	}
	for _, m := range live.Messages {
		it := byKey[m.SessionKey]
		switch {
		case it == nil:
		case m.DeliveredAt == 0:
			it.PendingReply = m.Text
		default:
			it.ReplyDelivered = time.Since(time.UnixMilli(m.DeliveredAt)) < 10*time.Minute
		}
	}
}
