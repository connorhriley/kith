package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/glob"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/repo"
)

// Options configures a `kith hook <phase>` invocation.
type Options struct {
	Phase       string // pre, post, stop, session-start, pre-commit
	Client      string // claude, cursor, auto
	RepoDir     string
	SessionID   string
	ToolName    string
	FilePath    string
	Command     string
	Enforcement string // block, warn, off
	SocketPath  string
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
}

// maxPayloadBytes must hold a whole file being written: a cut-off payload can't be parsed, and the
// edit would go through unchecked.
const maxPayloadBytes = 64 * 1024 * 1024

type hookPayload struct {
	SessionID      string `json:"session_id"`
	ConversationID string `json:"conversation_id"`
	AgentID        string `json:"agent_id"`
	SubagentID     string `json:"subagent_id"`
	AgentScope     string `json:"agent_scope"`
	CWD            string `json:"cwd"`
	ToolName       string `json:"tool_name"`
	ToolInput      struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		TargetFile   string `json:"target_file"`
		Path         string `json:"path"`
		Command      string `json:"command"`
	} `json:"tool_input"`
}

// Run executes a hook phase and returns the process exit code (0 = allow, 2 = conflict deny).
func Run(opts Options) int {
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("KITH_HOOKS")), "off") {
		writePassThrough(opts.Phase, opts.Client, opts.Stdout)
		return 0
	}

	var payload hookPayload
	if opts.Stdin != nil {
		if raw, err := io.ReadAll(io.LimitReader(opts.Stdin, maxPayloadBytes)); err == nil {
			trimmed := strings.TrimSpace(string(raw))
			if trimmed != "" {
				_ = json.Unmarshal([]byte(trimmed), &payload)
			}
		}
	}

	clientName := strings.TrimSpace(opts.Client)
	if clientName == "" {
		clientName = "claude"
	}

	if opts.Phase == "pre-commit" {
		return runAdvisoryPreCommit(opts)
	}

	filePath := firstNonEmpty(
		opts.FilePath,
		payload.ToolInput.FilePath,
		payload.ToolInput.NotebookPath,
		payload.ToolInput.TargetFile,
		payload.ToolInput.Path,
	)
	command := firstNonEmpty(opts.Command, payload.ToolInput.Command)
	toolName := firstNonEmpty(opts.ToolName, payload.ToolName, "Edit")
	startDir := resolveStartDir(opts.RepoDir, filePath, command, payload.CWD)
	dc := daemon.NewClient(opts.SocketPath)

	if opts.Phase == "session-start" {
		var ws engine.WorkspaceStatus
		if err := dc.Call("status", map[string]string{"targetDir": startDir}, &ws); err != nil {
			writePassThrough("session-start", clientName, opts.Stdout)
			return 0
		}
		text := FormatBriefQuiet(ws)
		if clientName == "cursor" {
			writeJSON(opts.Stdout, map[string]string{"additional_context": text})
		} else if text != "" {
			fmt.Fprintln(opts.Stdout, text)
		}
		return 0
	}

	sessionID := firstNonEmpty(
		opts.SessionID,
		os.Getenv("KITH_AGENT_ID"),
		payload.SessionID,
		payload.ConversationID,
	)
	if sessionID == "" {
		writePassThrough(opts.Phase, clientName, opts.Stdout)
		return 0
	}
	scope := firstNonEmpty(
		os.Getenv("KITH_AGENT_SCOPE"),
		payload.SubagentID,
		payload.AgentScope,
	)
	if scope == "" && payload.AgentID != "" && payload.AgentID != sessionID {
		scope = payload.AgentID
	}
	ownerPID := proc.ResolveOwnerPID()

	switch opts.Phase {
	case "pre":
		var resp engine.PreHookResponse
		err := dc.Call("hook.pre", engine.PreHookRequest{
			RepoDir:     startDir,
			Client:      clientName,
			SessionID:   sessionID,
			Scope:       scope,
			PID:         ownerPID,
			ToolName:    toolName,
			FilePath:    filePath,
			Command:     command,
			Enforcement: opts.Enforcement,
		}, &resp)
		if err != nil {
			// Fail open on daemon/transport errors so builders are never wedged.
			warn := fmt.Sprintf("[kith] Daemon unreachable (%v); allowing action. Run `kith doctor`.", err)
			writePreAllow(clientName, warn, opts.Stdout)
			return 0
		}
		if !resp.Allowed {
			if clientName == "cursor" {
				writeJSON(opts.Stdout, map[string]string{
					"permission":    "deny",
					"user_message":  resp.Message,
					"agent_message": resp.Message,
				})
			} else {
				fmt.Fprintln(opts.Stderr, resp.Message)
			}
			if resp.ExitCode != 0 {
				return resp.ExitCode
			}
			return 2
		}
		writePreAllow(clientName, resp.Message, opts.Stdout)
		return 0

	case "post":
		var resp engine.PostHookResponse
		err := dc.Call("hook.post", engine.PostHookRequest{
			RepoDir:   startDir,
			Client:    clientName,
			SessionID: sessionID,
			Scope:     scope,
			PID:       ownerPID,
			ToolName:  toolName,
			FilePath:  filePath,
		}, &resp)
		if err != nil {
			writePassThrough("post", clientName, opts.Stdout)
			return 0
		}
		if clientName == "cursor" {
			writeJSON(opts.Stdout, map[string]string{"additional_context": resp.Message})
		} else if resp.Message != "" {
			writeJSON(opts.Stdout, map[string]any{
				"systemMessage": resp.Message,
				"hookSpecificOutput": map[string]string{
					"hookEventName":     "PostToolUse",
					"additionalContext": resp.Message,
				},
			})
		}
		return 0

	case "stop":
		var ignored map[string]any
		_ = dc.Call("hook.stop", engine.StopHookRequest{
			RepoDir:   startDir,
			Client:    clientName,
			SessionID: sessionID,
			Scope:     scope,
			PID:       ownerPID,
		}, &ignored)
		writePassThrough("stop", clientName, opts.Stdout)
		return 0

	default:
		writePassThrough(opts.Phase, clientName, opts.Stdout)
		return 0
	}
}

func runAdvisoryPreCommit(opts Options) int {
	if opts.Enforcement == "off" {
		return 0
	}
	cwd := opts.RepoDir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	layout, err := repo.Discover(cwd)
	if err != nil {
		return 0
	}
	cmd := exec.Command("git", "-c", "core.quotePath=false", "diff", "--cached", "--name-only")
	cmd.Dir = layout.CheckoutRoot
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	var staged []string
	for _, line := range strings.Split(string(out), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			staged = append(staged, t)
		}
	}
	if len(staged) == 0 {
		return 0
	}
	dc := daemon.NewClient(opts.SocketPath)
	var ws engine.WorkspaceStatus
	if err := dc.Call("status", map[string]string{"targetDir": layout.CheckoutRoot}, &ws); err != nil || len(ws.Repos) == 0 {
		return 0
	}
	locks := ws.Repos[0].Locks
	if len(locks) == 0 {
		return 0
	}
	var hits []string
	for _, f := range staged {
		for _, l := range locks {
			if glob.Overlaps(f, l.Pattern) {
				hits = append(hits, fmt.Sprintf("%s (%s: %s)", f, l.OwnerSessionID, l.Pattern))
				break
			}
		}
		if len(hits) >= 5 {
			break
		}
	}
	if len(hits) > 0 {
		fmt.Fprintf(opts.Stderr, "[kith] advisory: staged file(s) overlap active claims:\n")
		for _, h := range hits {
			fmt.Fprintf(opts.Stderr, "  - %s\n", h)
		}
		fmt.Fprintf(opts.Stderr, "Commit proceeds unblocked; run `kith brief` or `kith commit` if this is an agent.\n")
	}
	return 0
}

// FormatBriefQuiet builds a concise multi-repo situational summary for SessionStart hooks.
// Returns "" when nothing is active so solo sessions stay silent.
func FormatBriefQuiet(ws engine.WorkspaceStatus) string {
	var blocks []string
	for _, r := range ws.Repos {
		if len(r.Sessions) == 0 && len(r.Locks) == 0 && len(r.Tasks) == 0 && len(r.Handoffs) == 0 {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "[kith] %s (%s mode): %d active session(s), %d claim(s)",
			filepath.Base(r.CheckoutRoot), r.WorkflowMode, len(r.Sessions), len(r.Locks))
		if len(r.Tasks) > 0 {
			fmt.Fprintf(&b, ", %d task(s)", len(r.Tasks))
		}
		b.WriteByte('\n')
		for i, s := range r.Sessions {
			if i >= 6 {
				fmt.Fprintf(&b, "  ... +%d more sessions\n", len(r.Sessions)-6)
				break
			}
			recent := ""
			if len(s.RecentFiles) > 0 {
				tail := s.RecentFiles
				if len(tail) > 4 {
					tail = tail[len(tail)-4:]
				}
				recent = " | recent: " + strings.Join(tail, ", ")
			}
			fmt.Fprintf(&b, "  - %s [%s]%s\n", s.ID, s.Client, recent)
		}
		if len(r.Handoffs) > 0 {
			h := r.Handoffs[0]
			fmt.Fprintf(&b, "  Latest handoff (%s by %s): %s\n", h.Kind, h.SessionID, truncate(h.Summary, 160))
		}
		blocks = append(blocks, strings.TrimRight(b.String(), "\n"))
	}
	return strings.Join(blocks, "\n\n")
}

var (
	cdPrefixRe = regexp.MustCompile(`(?:^|[;&|]\s*)cd\s+(?:"([^"]+)"|'([^']+)'|([^\s;&|]+))`)
	gitCRe     = regexp.MustCompile(`\bgit\s+-C\s+(?:"([^"]+)"|'([^']+)'|([^\s;&|]+))`)
)

func resolveStartDir(flagRepo, filePath, command, payloadCWD string) string {
	if strings.TrimSpace(flagRepo) != "" {
		return flagRepo
	}
	baseCWD := strings.TrimSpace(payloadCWD)
	if baseCWD == "" {
		baseCWD, _ = os.Getwd()
	}
	if fp := strings.TrimSpace(filePath); fp != "" {
		candidate := fp
		if !filepath.IsAbs(candidate) && baseCWD != "" {
			candidate = filepath.Join(baseCWD, candidate)
		}
		dir := filepath.Dir(candidate)
		if _, err := repo.Discover(dir); err == nil {
			return dir
		}
	}
	if cmd := strings.TrimSpace(command); cmd != "" {
		for _, re := range []*regexp.Regexp{gitCRe, cdPrefixRe} {
			if m := re.FindStringSubmatch(cmd); len(m) == 4 {
				target := firstNonEmpty(m[1], m[2], m[3])
				if target != "" {
					if !filepath.IsAbs(target) && baseCWD != "" {
						target = filepath.Join(baseCWD, target)
					}
					if _, err := repo.Discover(target); err == nil {
						return target
					}
				}
			}
		}
	}
	return baseCWD
}

func writePassThrough(phase, client string, w io.Writer) {
	if client == "cursor" {
		if phase == "pre" {
			writeJSON(w, map[string]string{"permission": "allow"})
		} else {
			writeJSON(w, map[string]string{"additional_context": ""})
		}
	}
}

func writePreAllow(client, msg string, w io.Writer) {
	if client == "cursor" {
		out := map[string]string{"permission": "allow"}
		if msg != "" {
			out["user_message"] = msg
			out["agent_message"] = msg
		}
		writeJSON(w, out)
		return
	}
	if msg != "" {
		writeJSON(w, map[string]any{
			"hookSpecificOutput": map[string]string{
				"hookEventName":     "PreToolUse",
				"additionalContext": msg,
			},
		})
	}
}

func writeJSON(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = w.Write(append(b, '\n'))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}
