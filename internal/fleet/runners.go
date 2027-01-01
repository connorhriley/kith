package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// RunSpec passes context into a runner adapter to build the exact command line and env.
type RunSpec struct {
	RunID        string
	Prompt       string
	FullPrompt   string // prompt enriched with concise kith brief context
	CustomCmd    string
	VerifyCmd    string // Fleet runs it afterwards, so the agent may run it too
	WorktreePath string
	Branch       string
	SessionID    string
	SocketPath   string
	Yolo         bool
	Resume       string // the runner's own session to continue
}

// runOutcome reads what the runner reported about itself: its own session id, for a follow-up, and why it
// stopped if that was an error. The last turn in the log counts.
func runOutcome(path string) (session, failure string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Type      string `json:"type"`
			SessionID string `json:"session_id"` // Claude
			ThreadID  string `json:"thread_id"`  // Codex
			IsError   bool   `json:"is_error"`
			Result    string `json:"result"`
			Message   any    `json:"message"`
			Error     struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "system", "thread.started":
			session, failure = firstNonEmptyStr(ev.SessionID, ev.ThreadID, session), ""
		case "result":
			failure = ""
			if ev.IsError {
				failure = ev.Result
			}
		case "turn.started", "turn.completed":
			failure = ""
		case "turn.failed":
			failure = ev.Error.Message
		case "error":
			if s, ok := ev.Message.(string); ok {
				failure = s
			}
		}
	}
	return session, strings.TrimSpace(failure)
}

// signedOutError reports whether a runner's last words mean that it has to sign in first.
func signedOutError(failure string) bool {
	low := strings.ToLower(failure)
	return slices.ContainsFunc([]string{"failed to authenticate", "not logged in", "please run /login", "invalid api key", "oauth", "401 unauthorized"},
		func(w string) bool { return strings.Contains(low, w) })
}

// explainFailure turns a runner's last words into one line that says what to do about it.
func explainFailure(runner, failure string, exitCode int) string {
	switch {
	case signedOutError(failure):
		switch runner {
		case "claude":
			return "Claude Code is signed out. Run claude auth login, then try again"
		case "codex":
			return "Codex is signed out. Run codex login, then try again"
		}
		return ClientName(runner) + " is signed out. Sign in, then try again"
	case failure != "":
		return firstLine(failure, 160)
	}
	return fmt.Sprintf("%s stopped with exit code %d", ClientName(runner), exitCode)
}

// RunnerInfo reports whether a built-in CLI runner is installed on this machine.
type RunnerInfo struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
}

// DetectRunners probes standard login PATH locations for claude, codex, gemini, and custom sh.
func DetectRunners() []RunnerInfo {
	check := func(name, label, bin string) RunnerInfo {
		p := resolveBinary(bin)
		return RunnerInfo{Name: name, Label: label, Available: p != "", Path: p}
	}
	return []RunnerInfo{
		check("claude", "Claude Code", "claude"),
		check("codex", "Codex CLI", "codex"),
		check("gemini", "Gemini CLI", "gemini"),
		{Name: "cmd", Label: "Custom Command", Available: true, Path: "/bin/sh"},
	}
}

// BuildRunnerCommand resolves the CLI executable and builds argv + env for runnerName.
func BuildRunnerCommand(runnerName string, spec RunSpec) (argv []string, env []string, err error) {
	baseEnv := append(os.Environ(),
		"KITH_AGENT_ID="+spec.SessionID,
		"KITH_SOCKET="+spec.SocketPath,
		"KITH_DISPATCH_RUN_ID="+spec.RunID,
		"KITH_WORKTREE="+spec.WorktreePath,
		"KITH_BRANCH="+spec.Branch,
		"KITH_PROMPT="+spec.Prompt,
	)

	switch strings.ToLower(strings.TrimSpace(runnerName)) {
	case "claude":
		bin := resolveBinary("claude")
		if bin == "" {
			return nil, nil, errors.New("Claude Code isn't installed or isn't on your PATH")
		}
		// Nobody is there to approve a tool, and looking at who holds what changes nothing.
		args := []string{bin, "-p", spec.FullPrompt, "--output-format", "stream-json", "--verbose", "--allowedTools", "mcp__kith__kith_brief"}
		// Exactly the check you chose. Claude reads these characters as patterns or separators, which could allow more.
		if check := strings.TrimSpace(spec.VerifyCmd); check != "" && !strings.ContainsAny(check, "()*,\n") {
			args = append(args, "Bash("+check+")")
		}
		if spec.Resume != "" {
			args = append(args, "--resume", spec.Resume)
		}
		if spec.Yolo {
			args = append(args, "--dangerously-skip-permissions")
		} else {
			args = append(args, "--permission-mode", "acceptEdits")
		}
		return args, baseEnv, nil

	case "codex":
		bin := resolveBinary("codex")
		if bin == "" {
			return nil, nil, errors.New("Codex isn't installed or isn't on your PATH")
		}
		args := []string{bin, "exec", "--json"}
		if spec.Yolo {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		} else {
			args = append(args, "--sandbox", "workspace-write")
		}
		if spec.Resume != "" {
			args = append(args, "resume", spec.Resume)
		}
		return append(args, "--", spec.FullPrompt), baseEnv, nil

	case "gemini":
		bin := resolveBinary("gemini")
		if bin == "" {
			return nil, nil, errors.New("Gemini CLI isn't installed or isn't on your PATH")
		}
		args := []string{bin, "-p", spec.FullPrompt}
		if spec.Yolo {
			args = append(args, "--approval-mode", "yolo")
		} else {
			args = append(args, "--approval-mode", "auto_edit")
		}
		return args, baseEnv, nil

	case "cmd", "sh", "custom":
		if strings.TrimSpace(spec.CustomCmd) == "" {
			return nil, nil, fmt.Errorf("custom command (--cmd) is required for runner 'cmd'")
		}
		return []string{"/bin/sh", "-c", spec.CustomCmd}, baseEnv, nil

	default:
		return nil, nil, fmt.Errorf("unknown runner %q (expected claude, codex, gemini, or cmd)", runnerName)
	}
}

func resolveBinary(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".local", "bin", name),
		filepath.Join(home, ".npm-global", "bin", name),
		filepath.Join("/opt/homebrew/bin", name),
		filepath.Join("/usr/local/bin", name),
	}
	if name == "codex" { // The ChatGPT app brings its own.
		for _, apps := range []string{"/Applications", filepath.Join(home, "Applications")} {
			candidates = append(candidates, filepath.Join(apps, "ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"),
				filepath.Join(apps, "ChatGPT.app/Contents/Resources/codex"))
		}
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return c
		}
	}
	return ""
}

// FormatReadableLog turns raw runner output (including Claude `--output-format stream-json` NDJSON)
// into crisp, human-readable progress lines while preserving plain-text logs as-is.
func FormatReadableLog(raw string, maxLines int) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimRight(raw, "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || codexChatter(trimmed) {
			continue
		}
		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			if formatted := formatStreamJSONLine(trimmed); formatted != "" {
				out = append(out, formatted)
			}
			continue
		}
		out = append(out, line)
	}
	if maxLines > 0 && len(out) > maxLines {
		out = out[len(out)-maxLines:]
	}
	return strings.Join(out, "\n")
}

func formatStreamJSONLine(line string) string {
	var ev struct {
		Type       string  `json:"type"`
		Subtype    string  `json:"subtype"`
		Result     string  `json:"result"`
		DurationMs int64   `json:"duration_ms"`
		TotalCost  float64 `json:"total_cost_usd"`
		IsError    bool    `json:"is_error"`
		Message    struct {
			Content []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil || ev.Type == "" {
		return ""
	}
	switch ev.Type {
	case "item.completed", "turn.failed", "error":
		return formatCodexEvent(line)
	case "thread.started":
		return "[codex] Session started"
	case "system":
		if ev.Subtype == "init" {
			return "[claude] Session started"
		}
		return ""
	case "assistant":
		var parts []string
		for _, c := range ev.Message.Content {
			switch c.Type {
			case "tool_use":
				detail := ""
				if fp, ok := c.Input["file_path"].(string); ok && fp != "" {
					detail = " " + inWorktree(fp)
				} else if cmd, ok := c.Input["command"].(string); ok && cmd != "" {
					detail = " `" + firstLine(cmd, 64) + "`"
				} else if pat, ok := c.Input["pattern"].(string); ok && pat != "" {
					detail = " " + pat
				}
				parts = append(parts, fmt.Sprintf("→ %s%s", c.Name, detail))
			case "text":
				if txt := strings.TrimSpace(c.Text); txt != "" {
					parts = append(parts, firstLine(txt, 140))
				}
			}
		}
		return strings.Join(parts, "\n")
	case "result":
		sec := float64(ev.DurationMs) / 1000.0
		status := "Done"
		if ev.IsError {
			status = "Error"
		}
		summary := ""
		if ev.Result != "" {
			summary = ": " + firstLine(ev.Result, 100)
		}
		if ev.TotalCost > 0 {
			return fmt.Sprintf("[claude] %s (%.1fs, $%.3f)%s", status, sec, ev.TotalCost, summary)
		}
		return fmt.Sprintf("[claude] %s (%.1fs)%s", status, sec, summary)
	default:
		return ""
	}
}

// codexChatter matches what codex exec prints about itself before it starts.
func codexChatter(line string) bool {
	return strings.HasPrefix(line, "Reading additional input from stdin") ||
		strings.HasPrefix(line, "WARNING: This thread is configured to ask a human") ||
		strings.HasPrefix(line, "- To review requests yourself") ||
		strings.HasPrefix(line, "- To change the thread's saved reviewer") ||
		strings.HasPrefix(line, "- To disable approval prompts")
}

// inWorktree drops the long path to a run's own worktree: …/worktrees/<repo>/<branch>/<file>.
func inWorktree(path string) string {
	if _, rest, ok := strings.Cut(path, "/worktrees/"); ok {
		if parts := strings.SplitN(rest, "/", 3); len(parts) == 3 {
			return parts[2]
		}
	}
	return path
}

// formatCodexEvent renders one line of `codex exec --json`.
func formatCodexEvent(line string) string {
	var ev struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
		Item struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Command string `json:"command"`
			Tool    string `json:"tool"`
			Query   string `json:"query"`
			Message string `json:"message"`
			Level   string `json:"severity"`
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		} `json:"item"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return ""
	}
	if ev.Type != "item.completed" {
		return "[codex] Error: " + firstLine(firstNonEmptyStr(ev.Error.Message, ev.Message), 140)
	}
	switch it := ev.Item; it.Type {
	case "agent_message":
		return firstLine(it.Text, 140)
	case "command_execution":
		command := it.Command
		if _, inner, ok := strings.Cut(command, " -lc "); ok {
			command = strings.Trim(inner, `'"`)
		}
		return "→ Run `" + firstLine(command, 64) + "`"
	case "file_change":
		var names []string
		for _, c := range it.Changes {
			names = append(names, inWorktree(c.Path))
		}
		return "→ Edit " + strings.Join(names, ", ")
	case "mcp_tool_call":
		return "→ " + it.Tool
	case "web_search":
		return "→ Search " + it.Query
	case "error":
		if it.Level != "warning" {
			return "[codex] " + firstLine(it.Message, 140)
		}
	}
	return ""
}
