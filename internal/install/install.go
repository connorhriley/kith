package install

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/version"
)

//go:embed appicon.icns
var appIconICNS []byte

// CheckResult represents one pass/fail item from install, uninstall, or doctor.
type CheckResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Report summarizes an install, uninstall, or doctor run.
type Report struct {
	OK     bool          `json:"ok"`
	Binary string        `json:"binary"`
	Checks []CheckResult `json:"checks"`
}

type jsonMCPTarget struct {
	name            string
	path            string
	key             string
	createIfMissing bool
}

func jsonMCPTargets(home string) []jsonMCPTarget {
	return []jsonMCPTarget{
		{"claude-code-mcp", filepath.Join(home, ".claude.json"), "mcpServers", true},
		{"claude-desktop-mcp", filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json"), "mcpServers", false},
		{"cursor-mcp", filepath.Join(home, ".cursor", "mcp.json"), "mcpServers", false},
		{"antigravity-mcp", filepath.Join(home, ".gemini", "config", "mcp_config.json"), "mcpServers", false},
	}
}

func buildReport(bin string, checks []CheckResult) Report {
	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
			break
		}
	}
	return Report{OK: allOK, Binary: bin, Checks: checks}
}

func detailForMode(dryRun bool, liveDetail, dryDetail string) string {
	if dryRun {
		return dryDetail
	}
	return liveDetail
}

// StableBinaryPath resolves a Homebrew Cellar path to its stable symlink
// (e.g. /opt/homebrew/Cellar/kith/0.5.0/bin/kith -> /opt/homebrew/bin/kith) when valid.
func StableBinaryPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "kith"
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		real = exe
	}
	cellarRe := regexp.MustCompile(`^(/opt/homebrew|/usr/local)/Cellar/kith/[^/]+/bin/kith$`)
	if m := cellarRe.FindStringSubmatch(real); len(m) == 2 {
		stable := filepath.Join(m[1], "bin", "kith")
		if resolved, err := filepath.EvalSymlinks(stable); err == nil && resolved == real {
			return stable
		}
	}
	return real
}

// Install configures MCP servers, global Claude/Cursor hooks, and the macOS daemon LaunchAgent
// pointing directly at the single Go `kith` binary (no Node.js, no runtime-pinning).
func Install(targetDir string, dryRun bool) Report {
	bin := StableBinaryPath()
	home := version.HomeDir()
	var checks []CheckResult

	add := func(name string, err error, okDetail string) {
		if err != nil {
			checks = append(checks, CheckResult{Name: name, OK: false, Detail: err.Error()})
		} else {
			checks = append(checks, CheckResult{Name: name, OK: true, Detail: okDetail})
		}
	}

	// 1. JSON MCP client configs (Claude Code, Claude Desktop, Cursor, Antigravity).
	mcpEntry := map[string]any{
		"command": bin,
		"args":    []string{"mcp"},
	}
	for _, t := range jsonMCPTargets(home) {
		if !t.createIfMissing {
			if _, err := os.Stat(filepath.Dir(t.path)); err != nil {
				continue
			}
		}
		err := upsertJSONMCP(t.path, t.key, mcpEntry, dryRun)
		add(t.name, err, detailForMode(dryRun, t.path, "would configure "+t.path))
	}

	// 2. Codex TOML MCP config.
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if _, err := os.Stat(filepath.Dir(codexPath)); err == nil {
		err := upsertCodexTOML(codexPath, bin, dryRun)
		add("codex-mcp", err, detailForMode(dryRun, codexPath, "would configure "+codexPath))
	}

	// 3. Global Claude Code hooks (~/.claude/settings.json).
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	add("claude-hooks", upsertClaudeHooks(claudeSettings, bin, dryRun), detailForMode(dryRun, claudeSettings, "would configure "+claudeSettings))

	// 4. Global Cursor hooks (~/.cursor/hooks.json).
	if _, err := os.Stat(filepath.Join(home, ".cursor")); err == nil {
		cursorHooks := filepath.Join(home, ".cursor", "hooks.json")
		add("cursor-hooks", upsertCursorHooks(cursorHooks, bin, dryRun), detailForMode(dryRun, cursorHooks, "would configure "+cursorHooks))
	}

	// 5. macOS LaunchAgent for kith daemon + optional kith-menubar (skipped in KITH_HOME test sandboxes).
	if runtime.GOOS == "darwin" && os.Getenv("KITH_HOME") == "" {
		plist := filepath.Join(home, "Library", "LaunchAgents", "dev.kith.daemon.plist")
		err := installDaemonLaunchAgent(plist, bin, dryRun)
		add("daemon-autostart", err, detailForMode(dryRun, plist, "would install "+plist))

		menubarBin := filepath.Join(filepath.Dir(bin), "kith-menubar")
		if fi, statErr := os.Stat(menubarBin); statErr == nil && !fi.IsDir() {
			watchDir := targetDir
			if watchDir == "" {
				watchDir = home
			}
			launchBin := menubarBin
			if bundledBin, bErr := ensureMacAppBundle(version.StateDir(), menubarBin, dryRun); bErr == nil {
				launchBin = bundledBin
			}
			radarPlist := filepath.Join(home, "Library", "LaunchAgents", "dev.kith.radar.plist")
			rErr := installRadarLaunchAgent(radarPlist, launchBin, watchDir, bin, dryRun)
			add("menubar-autostart", rErr, detailForMode(dryRun, radarPlist, "would install "+radarPlist))
		}
	}

	// 6. Ensure daemon is running (unless dry-run).
	if !dryRun {
		dc := daemon.NewClient("")
		err := dc.EnsureRunning()
		add("daemon-live", err, version.SocketPath())
	} else {
		add("daemon-live", nil, "would start daemon at "+version.SocketPath())
	}

	return buildReport(bin, checks)
}

// Uninstall removes Kith's MCP entries, hooks, macOS LaunchAgents, and Kith.app cleanly
// without disturbing non-Kith user configuration.
func Uninstall(dryRun bool) Report {
	home := version.HomeDir()
	var checks []CheckResult
	add := func(name string, err error, detail string) {
		if err != nil {
			checks = append(checks, CheckResult{Name: name, OK: false, Detail: err.Error()})
		} else {
			checks = append(checks, CheckResult{Name: name, OK: true, Detail: detail})
		}
	}

	// 1. Remove JSON MCP entries.
	for _, t := range jsonMCPTargets(home) {
		if _, err := os.Stat(t.path); err == nil {
			removed, err := removeJSONMCP(t.path, t.key, dryRun)
			if err != nil || removed {
				add(t.name, err, detailForMode(dryRun, "removed kith entry from "+t.path, "would remove kith entry from "+t.path))
			}
		}
	}

	// 2. Remove Codex TOML MCP section.
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if _, err := os.Stat(codexPath); err == nil {
		removed, err := removeCodexTOML(codexPath, dryRun)
		if err != nil || removed {
			add("codex-mcp", err, detailForMode(dryRun, "removed kith section from "+codexPath, "would remove kith section from "+codexPath))
		}
	}

	// 3. Remove Claude Code hooks.
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	if _, err := os.Stat(claudeSettings); err == nil {
		removed, err := removeClaudeHooks(claudeSettings, dryRun)
		if err != nil || removed {
			add("claude-hooks", err, detailForMode(dryRun, "removed kith hooks from "+claudeSettings, "would remove kith hooks from "+claudeSettings))
		}
	}

	// 4. Remove Cursor hooks.
	cursorHooks := filepath.Join(home, ".cursor", "hooks.json")
	if _, err := os.Stat(cursorHooks); err == nil {
		removed, err := removeCursorHooks(cursorHooks, dryRun)
		if err != nil || removed {
			add("cursor-hooks", err, detailForMode(dryRun, "removed kith hooks from "+cursorHooks, "would remove kith hooks from "+cursorHooks))
		}
	}

	// 5. Unload macOS LaunchAgents and remove Kith.app bundle.
	if runtime.GOOS == "darwin" && os.Getenv("KITH_HOME") == "" {
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		for _, agent := range []struct {
			name  string
			plist string
		}{
			{"daemon-autostart", filepath.Join(home, "Library", "LaunchAgents", "dev.kith.daemon.plist")},
			{"menubar-autostart", filepath.Join(home, "Library", "LaunchAgents", "dev.kith.radar.plist")},
		} {
			if _, err := os.Stat(agent.plist); err == nil {
				var rmErr error
				if !dryRun {
					_ = exec.Command("launchctl", "bootout", domain, agent.plist).Run()
					if err := os.Remove(agent.plist); err != nil && !errors.Is(err, os.ErrNotExist) {
						rmErr = err
					}
				}
				add(agent.name, rmErr, detailForMode(dryRun, "unloaded and removed "+agent.plist, "would unload and remove "+agent.plist))
			}
		}

		appDir := filepath.Join(version.StateDir(), "Kith.app")
		if _, err := os.Stat(appDir); err == nil {
			var rmErr error
			if !dryRun {
				rmErr = os.RemoveAll(appDir)
			}
			add("menubar-app", rmErr, detailForMode(dryRun, "removed "+appDir, "would remove "+appDir))
		}
	}

	// 6. Stop running daemon.
	if !dryRun {
		dc := daemon.NewClient("")
		var ignored map[string]any
		_ = dc.Call("shutdown", nil, &ignored)
	} else {
		add("daemon-stop", nil, "would shut down running daemon")
	}

	return buildReport(StableBinaryPath(), checks)
}

// Doctor verifies Kith binary, git, live daemon RPC latency, SQLite store, installed hooks/MCP
// configs, and repository discovery.
func Doctor(targetDir, sockPath string) Report {
	bin := StableBinaryPath()
	home := version.HomeDir()
	var checks []CheckResult

	checks = append(checks, CheckResult{Name: "binary", OK: true, Detail: fmt.Sprintf("%s (%s %s/%s)", bin, version.Version, runtime.GOOS, runtime.GOARCH)})

	if gitOut, err := exec.Command("git", "--version").Output(); err == nil {
		checks = append(checks, CheckResult{Name: "git", OK: true, Detail: strings.TrimSpace(string(gitOut))})
	} else {
		checks = append(checks, CheckResult{Name: "git", OK: false, Detail: "git not found on PATH"})
	}

	dc := daemon.NewClient(sockPath)
	if err := dc.EnsureRunning(); err != nil {
		checks = append(checks, CheckResult{Name: "daemon", OK: false, Detail: err.Error()})
	} else {
		// Measure RPC latency after ensuring the daemon is up so startup time isn't conflated with ping latency.
		t0 := time.Now()
		if ping, err := dc.Ping(); err != nil {
			checks = append(checks, CheckResult{Name: "daemon", OK: false, Detail: err.Error()})
		} else {
			elapsed := time.Since(t0)
			checks = append(checks, CheckResult{
				Name:   "daemon",
				OK:     true,
				Detail: fmt.Sprintf("pid %d, v%s (%s RPC)", ping.PID, ping.Version, elapsed.Round(100*time.Microsecond)),
			})
			if fi, err := os.Stat(ping.DBPath); err == nil {
				checks = append(checks, CheckResult{
					Name:   "state-db",
					OK:     true,
					Detail: fmt.Sprintf("%s (%.2f MB)", ping.DBPath, float64(fi.Size())/(1024*1024)),
				})
			}
		}
	}

	// Verify installed client configs when present (detect stale/broken binary paths).
	checks = append(checks, checkInstalledConfigs(home)...)

	if targetDir != "" {
		if layout, err := repo.Discover(targetDir); err == nil {
			checks = append(checks, CheckResult{Name: "repository", OK: true, Detail: layout.CheckoutRoot})
		} else if kids := repo.DiscoverChildren(targetDir); len(kids) > 0 {
			checks = append(checks, CheckResult{Name: "workspace", OK: true, Detail: fmt.Sprintf("%s (%d repos)", targetDir, len(kids))})
		} else {
			checks = append(checks, CheckResult{Name: "repository", OK: true, Detail: "outside a Git repository (global daemon ready)"})
		}
	}

	return buildReport(bin, checks)
}

func checkInstalledConfigs(home string) []CheckResult {
	var out []CheckResult

	// Claude hooks check if ~/.claude/settings.json exists.
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	if doc, err := readJSONObject(claudeSettings); err == nil && len(doc) > 0 {
		if hasKithHooksInDoc(doc, []string{"SessionStart", "PreToolUse", "PostToolUse", "Stop"}) {
			out = append(out, CheckResult{Name: "claude-hooks", OK: true, Detail: claudeSettings})
		} else {
			out = append(out, CheckResult{Name: "claude-hooks", OK: true, Detail: "not configured (run `kith install` to enable)"})
		}
	}

	// Cursor hooks check if ~/.cursor/hooks.json exists.
	cursorHooks := filepath.Join(home, ".cursor", "hooks.json")
	if doc, err := readJSONObject(cursorHooks); err == nil && len(doc) > 0 {
		if hasKithHooksInDoc(doc, []string{"sessionStart", "preToolUse", "postToolUse", "stop"}) {
			out = append(out, CheckResult{Name: "cursor-hooks", OK: true, Detail: cursorHooks})
		} else {
			out = append(out, CheckResult{Name: "cursor-hooks", OK: true, Detail: "not configured (run `kith install` to enable)"})
		}
	}

	// Verify configured MCP binary paths exist when kith is registered.
	for _, t := range jsonMCPTargets(home) {
		doc, err := readJSONObject(t.path)
		if err != nil || len(doc) == 0 {
			continue
		}
		servers, _ := doc[t.key].(map[string]any)
		entry, _ := servers["kith"].(map[string]any)
		if entry == nil {
			continue
		}
		cmdStr, _ := entry["command"].(string)
		if filepath.IsAbs(cmdStr) {
			if _, statErr := os.Stat(cmdStr); statErr != nil {
				out = append(out, CheckResult{Name: t.name, OK: false, Detail: fmt.Sprintf("stale binary path %q in %s (run `kith install`)", cmdStr, t.path)})
				continue
			}
		}
		out = append(out, CheckResult{Name: t.name, OK: true, Detail: t.path})
	}

	return out
}

func hasKithHooksInDoc(doc map[string]any, events []string) bool {
	hooksMap, _ := doc["hooks"].(map[string]any)
	if hooksMap == nil {
		return false
	}
	for _, ev := range events {
		items, _ := hooksMap[ev].([]any)
		if slices.ContainsFunc(items, isKithHookEntry) {
			return true
		}
	}
	return false
}

func readJSONObject(filePath string) (map[string]any, error) {
	doc := make(map[string]any)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doc, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filePath, err)
	}
	return doc, nil
}

func isKithHookEntry(item any) bool {
	raw, _ := json.Marshal(item)
	s := string(raw)
	return strings.Contains(s, "kith") && strings.Contains(s, "hook ")
}

func filterNonKithHooks(items []any) ([]any, int) {
	filtered := make([]any, 0, len(items))
	removed := 0
	for _, item := range items {
		if isKithHookEntry(item) {
			removed++
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, removed
}

func upsertJSONMCP(filePath, sectionKey string, entry map[string]any, dryRun bool) error {
	doc, err := readJSONObject(filePath)
	if err != nil {
		return err
	}
	servers, _ := doc[sectionKey].(map[string]any)
	if servers == nil {
		servers = make(map[string]any)
	}
	servers["kith"] = entry
	doc[sectionKey] = servers
	if dryRun {
		return nil
	}
	return writeJSONAtomic(filePath, doc)
}

func removeJSONMCP(filePath, sectionKey string, dryRun bool) (bool, error) {
	doc, err := readJSONObject(filePath)
	if err != nil {
		return false, err
	}
	if sectionKey == "" {
		sectionKey = "mcpServers"
	}
	servers, ok := doc[sectionKey].(map[string]any)
	if !ok {
		return false, nil
	}
	if _, exists := servers["kith"]; !exists {
		return false, nil
	}
	delete(servers, "kith")
	if dryRun {
		return true, nil
	}
	return true, writeJSONAtomic(filePath, doc)
}

func upsertClaudeHooks(filePath, bin string, dryRun bool) error {
	doc, err := readJSONObject(filePath)
	if err != nil {
		return err
	}
	hooksMap, _ := doc["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	quoted := shellQuote(bin)
	setHook := func(event, matcher, cmd string) {
		existing, _ := hooksMap[event].([]any)
		filtered, _ := filterNonKithHooks(existing)
		entry := map[string]any{
			"hooks": []map[string]any{
				{"type": "command", "command": cmd},
			},
		}
		if matcher != "" {
			entry["matcher"] = matcher
		}
		filtered = append(filtered, entry)
		hooksMap[event] = filtered
	}
	setHook("SessionStart", "", quoted+" hook session-start --client claude")
	setHook("PreToolUse", "Edit|Write|MultiEdit|NotebookEdit|Bash", quoted+" hook pre --client claude")
	setHook("PostToolUse", "Edit|Write|MultiEdit|NotebookEdit|Bash", quoted+" hook post --client claude")
	setHook("Stop", "", quoted+" hook stop --client claude")
	doc["hooks"] = hooksMap
	if dryRun {
		return nil
	}
	return writeJSONAtomic(filePath, doc)
}

func removeClaudeHooks(filePath string, dryRun bool) (bool, error) {
	return removeHooksFromJSON(filePath, []string{"SessionStart", "PreToolUse", "PostToolUse", "Stop"}, dryRun)
}

func upsertCursorHooks(filePath, bin string, dryRun bool) error {
	doc, err := readJSONObject(filePath)
	if err != nil {
		return err
	}
	doc["version"] = 1
	hooksMap, _ := doc["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	quoted := shellQuote(bin)
	setHook := func(event, cmd string) {
		existing, _ := hooksMap[event].([]any)
		filtered, _ := filterNonKithHooks(existing)
		filtered = append(filtered, map[string]any{"command": cmd})
		hooksMap[event] = filtered
	}
	setHook("sessionStart", quoted+" hook session-start --client cursor")
	setHook("preToolUse", quoted+" hook pre --client cursor")
	setHook("postToolUse", quoted+" hook post --client cursor")
	setHook("stop", quoted+" hook stop --client cursor")
	doc["hooks"] = hooksMap
	if dryRun {
		return nil
	}
	return writeJSONAtomic(filePath, doc)
}

func removeCursorHooks(filePath string, dryRun bool) (bool, error) {
	return removeHooksFromJSON(filePath, []string{"sessionStart", "preToolUse", "postToolUse", "stop"}, dryRun)
}

func removeHooksFromJSON(filePath string, events []string, dryRun bool) (bool, error) {
	doc, err := readJSONObject(filePath)
	if err != nil {
		return false, err
	}
	hooksMap, ok := doc["hooks"].(map[string]any)
	if !ok || hooksMap == nil {
		return false, nil
	}
	totalRemoved := 0
	for _, ev := range events {
		existing, ok := hooksMap[ev].([]any)
		if !ok {
			continue
		}
		filtered, removed := filterNonKithHooks(existing)
		if removed == 0 {
			continue
		}
		totalRemoved += removed
		if len(filtered) == 0 {
			delete(hooksMap, ev)
		} else {
			hooksMap[ev] = filtered
		}
	}
	if totalRemoved == 0 {
		return false, nil
	}
	if len(hooksMap) == 0 {
		delete(doc, "hooks")
	} else {
		doc["hooks"] = hooksMap
	}
	if dryRun {
		return true, nil
	}
	return true, writeJSONAtomic(filePath, doc)
}

var codexKithSectionRe = regexp.MustCompile(`(?ms)^\[mcp_servers\.kith\]\r?\n.*?(?:^\[|\z)`)

func upsertCodexTOML(filePath, bin string, dryRun bool) error {
	raw, _ := os.ReadFile(filePath)
	content := string(raw)
	section := fmt.Sprintf("[mcp_servers.kith]\ncommand = %q\nargs = [\"mcp\"]\n", bin)

	if loc := codexKithSectionRe.FindStringIndex(content); loc != nil {
		end := loc[1]
		if end > loc[0] && content[end-1] == '[' {
			end--
		}
		content = content[:loc[0]] + section + "\n" + strings.TrimLeft(content[end:], "\n")
	} else {
		if len(content) > 0 && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if len(content) > 0 {
			content += "\n"
		}
		content += section
	}
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filePath, []byte(content), 0o600)
}

func removeCodexTOML(filePath string, dryRun bool) (bool, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	content := string(raw)
	loc := codexKithSectionRe.FindStringIndex(content)
	if loc == nil {
		return false, nil
	}
	end := loc[1]
	if end > loc[0] && content[end-1] == '[' {
		end--
	}
	before := strings.TrimRight(content[:loc[0]], "\r\n")
	after := strings.TrimLeft(content[end:], "\r\n")
	var updated string
	switch {
	case before == "" && after == "":
		updated = ""
	case before == "":
		updated = after
	case after == "":
		updated = before + "\n"
	default:
		updated = before + "\n\n" + after
	}
	if dryRun {
		return true, nil
	}
	return true, os.WriteFile(filePath, []byte(updated), 0o600)
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func daemonLogPath() string {
	return filepath.Join(version.StateDir(), "logs", "kith-daemon.log")
}

// daemonLaunchAgentPlist renders the kithd LaunchAgent. ProcessType is Interactive because every
// agent edit waits on this daemon; launchd throttles CPU and disk I/O for jobs that leave it unset.
func daemonLaunchAgentPlist(bin string) string {
	logPath := xmlEscape(daemonLogPath())
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.kith.daemon</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ProcessType</key>
  <string>Interactive</string>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(bin), logPath, logPath)
}

func radarLaunchAgentPlist(menubarBin, watchDir, kithBin string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.kith.radar</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>%s</string>
    <string>%s</string>
    <string>--daemon</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`, xmlEscape(menubarBin), xmlEscape(watchDir), xmlEscape(kithBin))
}

func writeAndLoadLaunchAgent(plistPath, content string, dryRun bool) error {
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(content), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain, plistPath).Run()
	return exec.Command("launchctl", "bootstrap", domain, plistPath).Run()
}

func installDaemonLaunchAgent(plistPath, bin string, dryRun bool) error {
	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(daemonLogPath()), 0o700); err != nil {
			return err
		}
	}
	return writeAndLoadLaunchAgent(plistPath, daemonLaunchAgentPlist(bin), dryRun)
}

// ensureMacAppBundle creates or atomically updates <stateDir>/Kith.app so macOS treats
// kith-menubar as a real LSUIElement app bundle with Kith's native icon for UserNotifications.
func ensureMacAppBundle(stateDir, menubarBin string, dryRun bool) (string, error) {
	appDir := filepath.Join(stateDir, "Kith.app")
	contentsDir := filepath.Join(appDir, "Contents")
	macOSDir := filepath.Join(contentsDir, "MacOS")
	resDir := filepath.Join(contentsDir, "Resources")
	destBin := filepath.Join(macOSDir, "kith-menubar")
	if dryRun {
		return destBin, nil
	}
	if err := os.MkdirAll(macOSDir, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(resDir, 0o755); err != nil {
		return "", err
	}

	escVer := xmlEscape(version.Version)
	infoPlist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>en</string>
  <key>CFBundleDisplayName</key>
  <string>Kith</string>
  <key>CFBundleExecutable</key>
  <string>kith-menubar</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>CFBundleIdentifier</key>
  <string>dev.kith.radar</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>Kith</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>%s</string>
  <key>CFBundleVersion</key>
  <string>%s</string>
  <key>LSMinimumSystemVersion</key>
  <string>12.0</string>
  <key>LSUIElement</key>
  <true/>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
`, escVer, escVer)

	if err := os.WriteFile(filepath.Join(contentsDir, "Info.plist"), []byte(infoPlist), 0o644); err != nil {
		return "", err
	}
	if len(appIconICNS) > 0 {
		if err := os.WriteFile(filepath.Join(resDir, "AppIcon.icns"), appIconICNS, 0o644); err != nil {
			return "", err
		}
	}

	// Copy to a fresh inode before renaming so macOS never rejects a replaced mapped executable.
	src, err := os.Open(menubarBin)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmpBin := destBin + ".new"
	dst, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		_ = os.Remove(tmpBin)
		return "", err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpBin)
		return "", err
	}
	if err := os.Chmod(tmpBin, 0o755); err != nil {
		_ = os.Remove(tmpBin)
		return "", err
	}
	if err := os.Rename(tmpBin, destBin); err != nil {
		_ = os.Remove(tmpBin)
		return "", err
	}

	if runtime.GOOS == "darwin" {
		_ = exec.Command("codesign", "--force", "--deep", "--sign", "-", "--identifier", "dev.kith.radar", appDir).Run()
		lsregister := "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
		if _, err := os.Stat(lsregister); err == nil {
			_ = exec.Command(lsregister, "-f", appDir).Run()
		}
	}
	return destBin, nil
}

func installRadarLaunchAgent(plistPath, menubarBin, watchDir, kithBin string, dryRun bool) error {
	return writeAndLoadLaunchAgent(plistPath, radarLaunchAgentPlist(menubarBin, watchDir, kithBin), dryRun)
}

func writeJSONAtomic(filePath string, doc any) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := filePath + ".kith-tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filePath)
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '_', '@', '%', '+', '=', ':', ',', '.', '/', '-':
			continue
		default:
			safe = false
		}
		if !safe {
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
