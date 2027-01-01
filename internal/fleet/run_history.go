package fleet

import (
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/connorhriley/kith/internal/proc"
)

const (
	checkStart  = "[kith-fleet] verify ("
	checkPassed = "[kith-fleet] check passed"
	checkFailed = "[kith-fleet] check failed"
	maxOutput   = 200 // lines kept from a check or a plain command
)

// runHistory retells a run's log the way a live session reads: what you asked, what the agent said, what it
// did in between, and how the check went ("check" while it runs, then "passed" or "failed").
func runHistory(rec RunRecord) []proc.HistoryEntry {
	var out []proc.HistoryEntry
	add := func(who, text string) *proc.HistoryEntry {
		out = append(out, proc.HistoryEntry{Who: who, Text: text, At: int64(len(out) + 1)})
		return &out[len(out)-1]
	}
	last := func(who string) *proc.HistoryEntry {
		if n := len(out); n > 0 && out[n-1].Who == who {
			return &out[n-1]
		}
		return nil
	}
	if rec.Prompt != "" {
		add("you", rec.Prompt)
	}
	raw, _ := os.ReadFile(rec.LogPath)
	inYou := false // a follow-up can have several lines
	var stray []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, checkStart):
			add("check", strings.TrimSuffix(strings.TrimPrefix(line, checkStart), "):"))
			inYou = false
			continue
		case line == checkPassed || line == checkFailed:
			if e := last("check"); e != nil {
				e.Who = strings.TrimPrefix(line, "[kith-fleet] check ")
			}
			continue
		case strings.HasPrefix(line, "[kith-fleet] ") || codexChatter(trimmed):
			continue
		case strings.HasPrefix(line, "[you] "):
			add("you", strings.TrimPrefix(line, "[you] "))
			inYou = true
			continue
		}
		if e := last("check"); e != nil {
			if trimmed != "" {
				e.Steps = append(e.Steps, line)
				e.Steps = e.Steps[max(0, len(e.Steps)-maxOutput):]
			}
			continue
		}
		if said, steps, ok := readAgentEvent(trimmed); ok {
			inYou = false
			for _, step := range steps {
				if e := last("did"); e != nil {
					e.Steps = append(e.Steps, step)
				} else {
					add("did", "").Steps = []string{step}
				}
			}
			if said != "" {
				add("agent", said)
			}
			continue
		}
		who := "agent"
		switch {
		case inYou:
			who = "you"
		case rec.Runner == "cmd":
			who = "output"
		case rec.Runner == "claude" || rec.Runner == "codex":
			// These speak in events. Anything else is their own logging.
			if trimmed != "" {
				stray = append(stray, line)
			}
			continue
		}
		if e := last(who); e != nil {
			e.Text += "\n" + line
		} else if trimmed != "" {
			add(who, line)
		}
	}
	if len(out) <= 1 && len(stray) > 0 { // It never got as far as speaking, so this is all there is.
		add("output", strings.Join(stray, "\n"))
	}
	for i := range out {
		out[i].Text = strings.TrimSpace(out[i].Text)
		if lines := strings.Split(out[i].Text, "\n"); out[i].Who == "output" && len(lines) > maxOutput {
			out[i].Text = strings.Join(lines[len(lines)-maxOutput:], "\n")
		}
	}
	return out
}

// agentStarted is false when the log ends in an error and the agent never said or did anything before it.
func agentStarted(rec RunRecord) bool {
	_, failure := runOutcome(rec.LogPath)
	return failure == "" || slices.ContainsFunc(runHistory(rec), func(e proc.HistoryEntry) bool { return e.Who == "agent" || e.Who == "did" })
}

// readAgentEvent reads one line of a Claude or Codex event stream. ok is false for plain text.
func readAgentEvent(line string) (said string, steps []string, ok bool) {
	if !strings.HasPrefix(line, "{") {
		return "", nil, false
	}
	var ev struct {
		Type string `json:"type"`
		Item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
		Message json.RawMessage `json:"message"` // an object from Claude, a string from Codex
	}
	if json.Unmarshal([]byte(line), &ev) != nil || ev.Type == "" {
		return "", nil, false
	}
	switch {
	case ev.Type == "item.completed" && ev.Item.Type == "agent_message":
		return strings.TrimSpace(ev.Item.Text), nil, true
	case ev.Type == "assistant":
		var msg struct {
			Model   string `json:"model"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(ev.Message, &msg)
		if msg.Model == "<synthetic>" { // Claude Code speaking for itself, to report an error that Fleet already shows.
			return "", nil, true
		}
		var text []string
		for _, c := range msg.Content {
			if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
				text = append(text, strings.TrimSpace(c.Text))
			}
		}
		said = strings.Join(text, "\n\n")
	case ev.Type != "item.completed":
		return "", nil, true // How a turn ended is the run's own status.
	}
	for l := range strings.SplitSeq(formatStreamJSONLine(line), "\n") {
		if step, found := strings.CutPrefix(l, "→ "); found {
			steps = append(steps, plainStep(step))
		}
	}
	return said, steps, true
}

var stepVerbs = map[string]string{
	"Run": "Running", "Bash": "Running", "Edit": "Editing", "MultiEdit": "Editing", "Write": "Writing",
	"Read": "Reading", "Grep": "Searching for", "Glob": "Looking for",
}

func plainStep(step string) string {
	verb, rest, found := strings.Cut(step, " ")
	if v := stepVerbs[verb]; v != "" && found {
		return v + " " + strings.Trim(rest, "`")
	}
	return step
}
