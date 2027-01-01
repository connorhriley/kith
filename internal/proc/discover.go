package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/repo"
)

// knownHostApps maps lowercase process comm prefixes to canonical app display name + macOS bundle ID.
var knownHostApps = []struct {
	match    string
	appName  string
	bundleID string
}{
	{"claude", "Claude", "com.anthropic.claudefordesktop"},
	{"chatgpt", "ChatGPT", "com.openai.codex"},
	{"cursor", "Cursor", "com.todesktop.230313mzl4w4u92"},
	{"antigravity", "Antigravity", "com.google.antigravity"},
	{"code", "Visual Studio Code", "com.microsoft.VSCode"},
	{"electron", "Visual Studio Code", "com.microsoft.VSCode"},
	{"iterm2", "iTerm2", "com.googlecode.iterm2"},
	{"terminal", "Terminal", "com.apple.Terminal"},
	{"ghostty", "Ghostty", "com.mitchellh.ghostty"},
	{"warp", "Warp", "dev.warp.Warp-Stable"},
	{"wezterm", "WezTerm", "com.github.wez.wezterm"},
	{"kitty", "kitty", "net.kovidgoyal.kitty"},
	{"alacritty", "Alacritty", "org.alacritty"},
	{"zed", "Zed", "dev.zed.Zed"},
}

// CaptureHostContext builds a zero-fork HostContext for pid by walking ancestor processes
// via Inspect() and reading terminal environment variables. Safe for hot-path hooks (<0.1 ms).
func CaptureHostContext(pid int, cwd string) moduleapi.HostContext {
	hc := moduleapi.HostContext{
		PID:           pid,
		CWD:           cwd,
		TermProgram:   strings.TrimSpace(os.Getenv("TERM_PROGRAM")),
		TermSessionID: firstNonEmptyEnv("ITERM_SESSION_ID", "TERM_SESSION_ID"),
		TmuxPane:      strings.TrimSpace(os.Getenv("TMUX_PANE")),
	}
	if pid > 0 {
		if info, ok := Inspect(pid); ok && info.TTY != "" {
			hc.TTY = info.TTY
		}
		walkAncestorsHost(pid, &hc)
	}
	// Refine host app from TERM_PROGRAM when ancestor comm was ambiguous (e.g. login/tmux).
	if hc.AppName == "" && hc.TermProgram != "" {
		switch strings.ToLower(hc.TermProgram) {
		case "apple_terminal":
			hc.AppName, hc.AppBundleID = "Terminal", "com.apple.Terminal"
		case "iterm.app":
			hc.AppName, hc.AppBundleID = "iTerm2", "com.googlecode.iterm2"
		case "ghostty":
			hc.AppName, hc.AppBundleID = "Ghostty", "com.mitchellh.ghostty"
		case "warpterminal":
			hc.AppName, hc.AppBundleID = "Warp", "dev.warp.Warp-Stable"
		case "wezterm":
			hc.AppName, hc.AppBundleID = "WezTerm", "com.github.wez.wezterm"
		case "vscode":
			hc.AppName, hc.AppBundleID = "Visual Studio Code", "com.microsoft.VSCode"
		}
	}
	return hc
}

func walkAncestorsHost(startPID int, hc *moduleapi.HostContext) {
	cur := startPID
	for step := 0; step < 12 && cur > 1; step++ {
		info, ok := Inspect(cur)
		if !ok {
			break
		}
		if hc.TTY == "" && info.TTY != "" {
			hc.TTY = info.TTY
		}
		// Skip step 0 ("claude" CLI itself) when looking for the enclosing GUI/terminal host app,
		// unless it is actually Claude Desktop (step > 0).
		if step > 0 {
			low := strings.ToLower(strings.TrimPrefix(info.Comm, "-"))
			for _, app := range knownHostApps {
				if low == app.match || strings.HasPrefix(low, app.match+" ") || strings.HasPrefix(low, app.match+"-") {
					// Prefer specific GUI terminal/editor over generic "electron" if we haven't set one yet.
					if hc.AppName == "" || (hc.AppName == "Visual Studio Code" && app.appName != "Visual Studio Code") {
						hc.AppName = app.appName
						hc.AppBundleID = app.bundleID
					}
					break
				}
			}
		}
		if info.PPID <= 1 || info.PPID == cur {
			break
		}
		cur = info.PPID
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// DiscoverAgents scans running OS processes for live coding agents (Claude Code, Codex,
// Gemini CLI, OpenCode, Aider) without requiring `kith install` or prior hook registration.
// Runs off the hot path (used by `kith-fleet` and `kith fleet` CLI/TUI).
func DiscoverAgents() []moduleapi.DiscoveredAgent {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	procs := listProcesses(ctx)
	if len(procs) == 0 {
		return nil
	}

	selfPID := os.Getpid()
	type candidate struct {
		client string
		pid    int
		ppid   int
		tty    string
		comm   string
		args   string
	}
	var cands []candidate
	clientByPID := make(map[int]string)
	for _, p := range procs {
		if p.pid <= 1 || p.pid == selfPID {
			continue
		}
		if c := classifyAgentProcess(p.path, p.args); c != "" {
			clientByPID[p.pid] = c
		}
	}
	for _, p := range procs {
		client := clientByPID[p.pid]
		// Launchers (npm shims, opencode) run the real agent as a direct child: show one row.
		if client == "" || clientByPID[p.ppid] == client {
			continue
		}
		pid, ppid, rawTTY, comm, args := p.pid, p.ppid, p.tty, filepath.Base(p.path), p.args
		tty := ""
		if rawTTY != "" && rawTTY != "??" && rawTTY != "?" {
			if strings.HasPrefix(rawTTY, "/dev/") {
				tty = rawTTY
			} else {
				tty = "/dev/" + rawTTY
			}
		}
		cands = append(cands, candidate{
			client: client, pid: pid, ppid: ppid, tty: tty, comm: comm, args: args,
		})
	}
	threads := codexDesktopThreads(ctx, procs)
	if len(cands) == 0 {
		return threads
	}

	pids := make([]int, 0, len(cands))
	for _, c := range cands {
		pids = append(pids, c.pid)
	}
	cwds := batchProcessCWDs(ctx, pids)

	agents := make([]moduleapi.DiscoveredAgent, 0, len(cands))
	for _, c := range cands {
		cwd := cwds[c.pid]
		var repoRoot, repoName, branch string
		if cwd != "" {
			if layout, err := repo.Discover(cwd); err == nil {
				repoRoot = layout.CheckoutRoot
				repoName = filepath.Base(layout.CheckoutRoot)
				_, branch, _ = repo.ReadHead(layout)
			}
		}
		if isBackgroundServer(c.tty, cwd) {
			continue
		}
		host := moduleapi.HostContext{PID: c.pid, CWD: cwd, TTY: c.tty}
		walkAncestorsHost(c.pid, &host)
		if host.TTY == "" && c.tty != "" {
			host.TTY = c.tty
		}
		var started string
		if info, ok := Inspect(c.pid); ok {
			started = info.StartTime
			if host.TTY == "" && info.TTY != "" {
				host.TTY = info.TTY
			}
		}
		agent := moduleapi.DiscoveredAgent{
			Client:    c.client,
			PID:       c.pid,
			PPID:      c.ppid,
			Comm:      c.comm,
			Args:      truncate(c.args, 140),
			CWD:       cwd,
			RepoRoot:  repoRoot,
			RepoName:  repoName,
			Branch:    branch,
			TTY:       host.TTY,
			Host:      host,
			StartedAt: started,
		}
		applySessionLog(&agent)
		agents = append(agents, agent)
	}
	return append(agents, threads...)
}

func codexDesktopThreads(ctx context.Context, procs []processRow) []moduleapi.DiscoveredAgent {
	for _, p := range procs {
		if !isCodexApp(p.path) {
			continue
		}
		var started time.Time
		if out, err := exec.CommandContext(ctx, "ps", "-o", "etime=", "-p", strconv.Itoa(p.pid)).Output(); err == nil {
			started = time.Now().Add(-parseElapsed(string(out)))
		}
		return discoverCodexThreads(codexHome(), p.pid, started, time.Now())
	}
	return nil
}

// parseElapsed reads the ps format [[dd-]hh:]mm:ss.
func parseElapsed(s string) time.Duration {
	days, clock, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		days, clock = "0", days
	}
	n, _ := strconv.Atoi(days)
	seconds := 0
	for part := range strings.SplitSeq(clock, ":") {
		v, _ := strconv.Atoi(part)
		seconds = seconds*60 + v
	}
	return time.Duration(n)*24*time.Hour + time.Duration(seconds)*time.Second
}

type processRow struct {
	pid, ppid int
	tty       string
	path      string // executable path; may contain spaces
	args      string // arguments after the executable
}

// listProcesses reads the process table. Paths can contain spaces ("Application Support"), so comm and
// args are each read as the last column of their own ps call and joined by PID.
func listProcesses(ctx context.Context) []processRow {
	commOut, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,tty=,comm=").Output()
	if err != nil {
		return nil
	}
	argsOut, _ := exec.CommandContext(ctx, "ps", "-axww", "-o", "pid=,args=").Output()
	return parseProcesses(string(commOut), string(argsOut))
}

func parseProcesses(commOut, argsOut string) []processRow {
	argsByPID := make(map[int]string)
	for line := range strings.SplitSeq(argsOut, "\n") {
		pidStr, rest := cutField(line)
		if pid, err := strconv.Atoi(pidStr); err == nil {
			argsByPID[pid] = rest
		}
	}
	var rows []processRow
	for line := range strings.SplitSeq(commOut, "\n") {
		pidStr, rest := cutField(line)
		ppidStr, rest := cutField(rest)
		tty, path := cutField(rest)
		pid, err := strconv.Atoi(pidStr)
		if err != nil || path == "" {
			continue
		}
		ppid, _ := strconv.Atoi(ppidStr)
		args := argsByPID[pid]
		if after, ok := strings.CutPrefix(args, path); ok {
			args = after
		} else {
			_, args = cutField(args)
		}
		rows = append(rows, processRow{pid: pid, ppid: ppid, tty: tty, path: path, args: strings.TrimSpace(args)})
	}
	return rows
}

func cutField(s string) (field, rest string) {
	s = strings.TrimSpace(s)
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

// classifyAgentProcess names the coding agent a process is, or "". It looks at the executable, the
// script an interpreter runs, and the first subcommand, never at prompt text further along.
func classifyAgentProcess(path, args string) string {
	lowPath := strings.ToLower(strings.TrimPrefix(path, "-"))
	name := filepath.Base(lowPath)
	first, _ := cutField(strings.ToLower(args))
	if name == "codex" {
		first = codexSubcommand(args)
	}
	switch first {
	case "mcp", "mcp-server", "app-server":
		return "" // Serves another tool; not an agent session.
	}
	switch name {
	case "claude":
		// The desktop app's window process is Claude.app/Contents/MacOS/Claude, but the Claude Code
		// it bundles also ends in claude.app/Contents/MacOS/claude, under a claude-code directory.
		if strings.HasSuffix(lowPath, "claude.app/contents/macos/claude") && !strings.Contains(lowPath, "/claude-code") {
			return ""
		}
		return "claude"
	case "codex", "gemini", "opencode", "aider":
		return name
	}
	if name == "node" || name == "bun" || strings.HasPrefix(name, "python") {
		for _, m := range []struct{ client, pkg string }{
			{"claude", "@anthropic-ai/claude-code"}, {"codex", "@openai/codex"},
			{"gemini", "@google/gemini-cli"}, {"opencode", "opencode-ai"}, {"aider", "/aider/"},
		} {
			if filepath.Base(first) == m.client || strings.Contains(first, m.pkg) {
				return m.client
			}
		}
	}
	return ""
}

var codexValueFlags = map[string]bool{
	"-c": true, "--config": true, "--enable": true, "--disable": true, "-m": true, "--model": true,
	"-p": true, "--profile": true, "-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true,
	"-i": true, "--image": true, "--cd": true, "--add-dir": true, "--local-provider": true, "--remote": true,
}

// codexSubcommand skips the options that can come first, such as -c key=value.
func codexSubcommand(args string) string {
	fields := strings.Fields(strings.ToLower(args))
	for i := 0; i < len(fields); i++ {
		switch f := fields[i]; {
		case codexValueFlags[f]:
			i++
		case !strings.HasPrefix(f, "-"):
			return f
		}
	}
	return ""
}

func batchProcessCWDs(ctx context.Context, pids []int) map[int]string {
	out := make(map[int]string, len(pids))
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			if target, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "cwd")); err == nil && target != "" {
				out[pid] = target
			}
		}
		return out
	}
	// macOS: single batched `lsof` across just the matched agent PIDs (~10-20ms total).
	pidStrs := make([]string, 0, len(pids))
	for _, pid := range pids {
		pidStrs = append(pidStrs, strconv.Itoa(pid))
	}
	cmd := exec.CommandContext(ctx, "lsof", "-a", "-d", "cwd", "-Fn", "-p", strings.Join(pidStrs, ","))
	raw, err := cmd.Output()
	if err != nil && len(raw) == 0 {
		return out
	}
	curPID := 0
	for line := range strings.SplitSeq(string(raw), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			curPID, _ = strconv.Atoi(line[1:])
		case 'n':
			if curPID > 0 && line[1:] != "" {
				out[curPID] = line[1:]
			}
		}
	}
	return out
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// isBackgroundServer reports whether a process has neither a terminal nor a working folder, so there is
// nothing to show or jump to. Desktop agents have no terminal either, but they do run in a folder,
// which need not be a Git repository.
func isBackgroundServer(tty, cwd string) bool {
	return tty == "" && (cwd == "" || cwd == "/")
}
