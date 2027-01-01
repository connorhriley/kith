package proc

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
)

// TranscriptSignal holds read-only live status extracted from an agent's local session log.
// Strictly read-only, capped to a 16 KB tail read (<1 ms), zero subprocesses.
type TranscriptSignal struct {
	TaskTitle      string
	LastTool       string
	ActivityState  string
	ActivityDetail string
	LastActivityAt int64
}

// InspectAgentTranscript inspects the newest local session transcript matching client + cwd
// so zero-config `kith fleet` surfaces real task context and `Needs input` before hooks are installed.
func InspectAgentTranscript(client, cwd string) TranscriptSignal {
	if strings.TrimSpace(cwd) == "" {
		return TranscriptSignal{}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return TranscriptSignal{}
	}
	switch strings.ToLower(client) {
	case "claude":
		return inspectClaudeTranscript(home, cwd)
	default:
		return TranscriptSignal{}
	}
}

func inspectClaudeTranscript(home, cwd string) TranscriptSignal {
	projectsDir := filepath.Join(home, ".claude", "projects")
	// Claude encodes project paths by replacing path separators (and dots/underscores) with '-'.
	cleanCWD := filepath.Clean(cwd)
	candidates := []string{
		encodeClaudeProjectDir(cleanCWD),
		strings.ReplaceAll(cleanCWD, "/", "-"),
	}
	var projDir string
	for _, c := range candidates {
		p := filepath.Join(projectsDir, c)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			projDir = p
			break
		}
	}
	if projDir == "" {
		return TranscriptSignal{}
	}

	entries, err := os.ReadDir(projDir)
	if err != nil {
		return TranscriptSignal{}
	}
	type jsonlFile struct {
		path    string
		modTime time.Time
		isAgent bool
	}
	var files []jsonlFile
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		info, err := ent.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		files = append(files, jsonlFile{
			path:    filepath.Join(projDir, ent.Name()),
			modTime: info.ModTime(),
			isAgent: strings.HasPrefix(ent.Name(), "agent-"),
		})
	}
	if len(files) == 0 {
		return TranscriptSignal{}
	}
	sort.Slice(files, func(i, j int) bool {
		// Prefer main session logs unless an agent sub-log is much newer.
		if files[i].isAgent != files[j].isAgent {
			if files[i].modTime.Sub(files[j].modTime).Abs() < 10*time.Second {
				return !files[i].isAgent
			}
		}
		return files[i].modTime.After(files[j].modTime)
	})

	newest := files[0]
	age := time.Since(newest.modTime)
	if age > 4*time.Hour {
		return TranscriptSignal{}
	}

	tail := readTailBytes(newest.path, 24*1024)
	if len(tail) == 0 {
		return TranscriptSignal{}
	}
	lines := strings.Split(string(tail), "\n")
	if len(lines) > 1 {
		// First line may be truncated mid-JSON if file exceeded 24 KB.
		lines = lines[1:]
	}

	var sig TranscriptSignal
	sig.LastActivityAt = newest.modTime.UnixMilli()

	var lastRole string
	var lastStopReason string
	var pendingTool string

	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || line[0] != '{' {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Role       string          `json:"role"`
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec.Type != "user" && rec.Type != "assistant" {
			continue
		}
		if rec.Type == "user" {
			txt, isToolResult := extractClaudeText(rec.Message.Content)
			if lastRole == "" {
				if isToolResult {
					lastRole = "tool_result"
				} else {
					lastRole = "user"
				}
			}
			if sig.TaskTitle == "" && !isToolResult && txt != "" {
				sig.TaskTitle = cleanPromptTitle(txt, 56)
			}
		} else if rec.Type == "assistant" {
			toolName, toolDetail := extractClaudeToolUse(rec.Message.Content)
			if sig.LastTool == "" && toolName != "" {
				if toolDetail != "" {
					sig.LastTool = toolName + " " + toolDetail
				} else {
					sig.LastTool = toolName
				}
			}
			if lastRole == "" {
				lastRole = "assistant"
				lastStopReason = rec.Message.StopReason
				if toolName != "" {
					pendingTool = toolName
				}
			}
		}
		if lastRole != "" && sig.TaskTitle != "" {
			break
		}
	}

	// Infer truthful attention state from last event + file age.
	switch {
	case age < 4*time.Second:
		sig.ActivityState = moduleapi.StateWorking
		if sig.LastTool != "" {
			sig.ActivityDetail = "Running " + sig.LastTool
		} else {
			sig.ActivityDetail = "Working"
		}
	case lastRole == "assistant" && (pendingTool == "AskUserQuestion" || pendingTool == "ExitPlanMode") && age < 30*time.Minute:
		sig.ActivityState = moduleapi.StateNeedsInput
		sig.ActivityDetail = "Waiting for your answer, " + formatShortAge(age)
	case lastRole == "assistant" && pendingTool != "" && age < 30*time.Minute:
		// The log looks the same for a slow tool and a permission prompt, so never guess that it needs
		// approval: every long build would raise a false alarm. Claude's Notification hook reports real prompts.
		sig.ActivityState = moduleapi.StateWorking
		sig.ActivityDetail = "Running " + sig.LastTool + ", " + formatShortAge(age)
	case lastRole == "assistant" && (lastStopReason == "end_turn" || pendingTool == "") && age >= 2*time.Second && age < 25*time.Minute:
		sig.ActivityState = moduleapi.StateNeedsInput
		sig.ActivityDetail = "Waiting for reply, " + formatShortAge(age)
	case age >= 20*time.Minute:
		sig.ActivityState = moduleapi.StateIdle
		sig.ActivityDetail = "Idle " + formatShortAge(age)
	default:
		sig.ActivityState = moduleapi.StateWorking
		if sig.LastTool != "" {
			sig.ActivityDetail = "Last: " + sig.LastTool
		} else {
			sig.ActivityDetail = "Active " + formatShortAge(age)
		}
	}
	return sig
}

func encodeClaudeProjectDir(cwd string) string {
	var b strings.Builder
	b.Grow(len(cwd))
	for i := 0; i < len(cwd); i++ {
		c := cwd[i]
		if c == '/' || c == '.' || c == '_' {
			b.WriteByte('-')
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func readTailBytes(path string, maxBytes int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return nil
	}
	offset := fi.Size() - maxBytes
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(f, maxBytes))
	return data
}

func extractClaudeText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false
	}
	hasToolResult := false
	for _, bl := range blocks {
		if bl.Type == "tool_result" {
			hasToolResult = true
		}
		if bl.Type == "text" && strings.TrimSpace(bl.Text) != "" {
			return bl.Text, false
		}
	}
	return "", hasToolResult
}

func extractClaudeToolUse(raw json.RawMessage) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var blocks []struct {
		Type  string         `json:"type"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", ""
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].Type == "tool_use" && blocks[i].Name != "" {
			detail := ""
			if fp, ok := blocks[i].Input["file_path"].(string); ok && fp != "" {
				detail = filepath.Base(fp)
			} else if cmd, ok := blocks[i].Input["command"].(string); ok && cmd != "" {
				detail = cleanPromptTitle(cmd, 28)
			}
			return blocks[i].Name, detail
		}
	}
	return "", ""
}

func cleanPromptTitle(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	// Strip XML-ish system/command tags if present at start.
	if strings.HasPrefix(s, "<") {
		if idx := strings.LastIndex(s, ">"); idx > 0 && idx+1 < len(s) {
			rest := strings.TrimSpace(s[idx+1:])
			if rest != "" {
				s = rest
			}
		}
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}

func formatShortAge(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", max(1, int(d.Seconds())))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}
