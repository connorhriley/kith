package install

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/version"
)

//go:embed appicon.icns
var appIconICNS []byte

// CheckResult represents one pass/fail item from install or doctor.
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
	jsonTargets := []struct {
		name string
		path string
		key  string
	}{
		{"claude-code-mcp", filepath.Join(home, ".claude.json"), "mcpServers"},
		{"claude-desktop-mcp", filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json"), "mcpServers"},
		{"cursor-mcp", filepath.Join(home, ".cursor", "mcp.json"), "mcpServers"},
		{"antigravity-mcp", filepath.Join(home, ".gemini", "config", "mcp_config.json"), "mcpServers"},
	}
	for _, t := range jsonTargets {
		if _, err := os.Stat(filepath.Dir(t.path)); err != nil && !strings.HasSuffix(t.name, "claude-code-mcp") {
			continue
		}
		err := upsertJSONMCP(t.path, t.key, mcpEntry, dryRun)
		add(t.name, err, t.path)
	}

	// 2. Codex TOML MCP config.
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if _, err := os.Stat(filepath.Dir(codexPath)); err == nil {
		err := upsertCodexTOML(codexPath, bin, dryRun)
		add("codex-mcp", err, codexPath)
	}

	// 3. Global Claude Code hooks (~/.claude/settings.json).
	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	add("claude-hooks", upsertClaudeHooks(claudeSettings, bin, dryRun), claudeSettings)

	// 4. Global Cursor hooks (~/.cursor/hooks.json).
	if _, err := os.Stat(filepath.Join(home, ".cursor")); err == nil {
		cursorHooks := filepath.Join(home, ".cursor", "hooks.json")
		add("cursor-hooks", upsertCursorHooks(cursorHooks, bin, dryRun), cursorHooks)
	}

	// 5. macOS LaunchAgent for kith daemon + optional kith-menubar (skipped in KITH_HOME test sandboxes).
	if runtime.GOOS == "darwin" && os.Getenv("KITH_HOME") == "" {
		plist := filepath.Join(home, "Library", "LaunchAgents", "dev.kith.daemon.plist")
		err := installDaemonLaunchAgent(plist, bin, dryRun)
		add("daemon-autostart", err, plist)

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
			add("menubar-autostart", rErr, radarPlist)
		}
	}

	// 6. Ensure daemon is running (unless dry-run).
	if !dryRun {
		dc := daemon.NewClient("")
		err := dc.EnsureRunning()
		add("daemon-live", err, version.SocketPath())
	}

	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
		}
	}
	return Report{OK: allOK, Binary: bin, Checks: checks}
}

// Uninstall removes Kith's MCP entries, hooks, and daemon LaunchAgent cleanly without disturbing user config.
func Uninstall(dryRun bool) Report {
	home := version.HomeDir()
	var checks []CheckResult
	add := func(name string, err error, detail string) {
		checks = append(checks, CheckResult{Name: name, OK: err == nil, Detail: detail})
	}

	for _, t := range []struct {
		name string
		path string
	}{
		{"claude-code-mcp", filepath.Join(home, ".claude.json")},
		{"claude-desktop-mcp", filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json")},
		{"cursor-mcp", filepath.Join(home, ".cursor", "mcp.json")},
		{"antigravity-mcp", filepath.Join(home, ".gemini", "config", "mcp_config.json")},
	} {
		if _, err := os.Stat(t.path); err == nil {
			err := removeJSONMCP(t.path, dryRun)
			add(t.name, err, "removed kith entry")
		}
	}

	if runtime.GOOS == "darwin" && os.Getenv("KITH_HOME") == "" {
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		plist := filepath.Join(home, "Library", "LaunchAgents", "dev.kith.daemon.plist")
		if _, err := os.Stat(plist); err == nil && !dryRun {
			_ = exec.Command("launchctl", "bootout", domain, plist).Run()
			_ = os.Remove(plist)
		}
		add("daemon-autostart", nil, "unloaded")

		radarPlist := filepath.Join(home, "Library", "LaunchAgents", "dev.kith.radar.plist")
		if _, err := os.Stat(radarPlist); err == nil && !dryRun {
			_ = exec.Command("launchctl", "bootout", domain, radarPlist).Run()
			_ = os.Remove(radarPlist)
		}
	}

	if !dryRun {
		dc := daemon.NewClient("")
		var ignored map[string]any
		_ = dc.Call("shutdown", nil, &ignored)
	}

	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
		}
	}
	return Report{OK: allOK, Binary: StableBinaryPath(), Checks: checks}
}

// Doctor verifies Kith binary, git, live daemon RPC latency, SQLite store, and repository discovery.
func Doctor(targetDir, sockPath string) Report {
	bin := StableBinaryPath()
	var checks []CheckResult

	checks = append(checks, CheckResult{Name: "binary", OK: true, Detail: fmt.Sprintf("%s (%s %s/%s)", bin, version.Version, runtime.GOOS, runtime.GOARCH)})

	if gitOut, err := exec.Command("git", "--version").Output(); err == nil {
		checks = append(checks, CheckResult{Name: "git", OK: true, Detail: strings.TrimSpace(string(gitOut))})
	} else {
		checks = append(checks, CheckResult{Name: "git", OK: false, Detail: "git not found on PATH"})
	}

	dc := daemon.NewClient(sockPath)
	t0 := time.Now()
	if err := dc.EnsureRunning(); err != nil {
		checks = append(checks, CheckResult{Name: "daemon", OK: false, Detail: err.Error()})
	} else if ping, err := dc.Ping(); err != nil {
		checks = append(checks, CheckResult{Name: "daemon", OK: false, Detail: err.Error()})
	} else {
		elapsed := time.Since(t0)
		checks = append(checks, CheckResult{
			Name:   "daemon",
			OK:     true,
			Detail: fmt.Sprintf("pid %d, v%s (%s)", ping.PID, ping.Version, elapsed.Round(100*time.Microsecond)),
		})
		if fi, err := os.Stat(ping.DBPath); err == nil {
			checks = append(checks, CheckResult{
				Name:   "state-db",
				OK:     true,
				Detail: fmt.Sprintf("%s (%.2f MB)", ping.DBPath, float64(fi.Size())/(1024*1024)),
			})
		}
	}

	if targetDir != "" {
		if layout, err := repo.Discover(targetDir); err == nil {
			checks = append(checks, CheckResult{Name: "repository", OK: true, Detail: layout.CheckoutRoot})
		} else if kids := repo.DiscoverChildren(targetDir); len(kids) > 0 {
			checks = append(checks, CheckResult{Name: "workspace", OK: true, Detail: fmt.Sprintf("%s (%d repos)", targetDir, len(kids))})
		} else {
			checks = append(checks, CheckResult{Name: "repository", OK: false, Detail: "not a git repository"})
		}
	}

	allOK := true
	for _, c := range checks {
		if !c.OK {
			allOK = false
		}
	}
	return Report{OK: allOK, Binary: bin, Checks: checks}
}

func upsertJSONMCP(filePath, sectionKey string, entry map[string]any, dryRun bool) error {
	doc := make(map[string]any)
	if raw, err := os.ReadFile(filePath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", filePath, err)
		}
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

func removeJSONMCP(filePath string, dryRun bool) error {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if servers, ok := doc["mcpServers"].(map[string]any); ok {
		delete(servers, "kith")
		if !dryRun {
			return writeJSONAtomic(filePath, doc)
		}
	}
	return nil
}

func upsertClaudeHooks(filePath, bin string, dryRun bool) error {
	doc := make(map[string]any)
	if raw, err := os.ReadFile(filePath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", filePath, err)
		}
	}
	hooksMap, _ := doc["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	quoted := shellQuote(bin)
	setHook := func(event, matcher, cmd string) {
		existing, _ := hooksMap[event].([]any)
		filtered := make([]any, 0, len(existing)+1)
		for _, item := range existing {
			raw, _ := json.Marshal(item)
			if strings.Contains(string(raw), "kith") && strings.Contains(string(raw), "hook ") {
				continue
			}
			filtered = append(filtered, item)
		}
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

func upsertCursorHooks(filePath, bin string, dryRun bool) error {
	doc := make(map[string]any)
	if raw, err := os.ReadFile(filePath); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", filePath, err)
		}
	}
	doc["version"] = 1
	hooksMap, _ := doc["hooks"].(map[string]any)
	if hooksMap == nil {
		hooksMap = make(map[string]any)
	}
	quoted := shellQuote(bin)
	setHook := func(event, cmd string) {
		existing, _ := hooksMap[event].([]any)
		filtered := make([]any, 0, len(existing)+1)
		for _, item := range existing {
			raw, _ := json.Marshal(item)
			if strings.Contains(string(raw), "kith") && strings.Contains(string(raw), "hook ") {
				continue
			}
			filtered = append(filtered, item)
		}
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

func upsertCodexTOML(filePath, bin string, dryRun bool) error {
	raw, _ := os.ReadFile(filePath)
	content := string(raw)
	section := fmt.Sprintf("[mcp_servers.kith]\ncommand = %q\nargs = [\"mcp\"]\n", bin)

	re := regexp.MustCompile(`(?ms)^\[mcp_servers\.kith\]\n.*?(?:^\[|\z)`)
	if loc := re.FindStringIndex(content); loc != nil {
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

// daemonLaunchAgentPlist renders the kithd LaunchAgent. ProcessType is Interactive because every
// agent edit waits on this daemon; launchd throttles CPU and disk I/O for jobs that leave it unset.
func daemonLaunchAgentPlist(bin string) string {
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
  <string>/tmp/kith-daemon.log</string>
  <key>StandardErrorPath</key>
  <string>/tmp/kith-daemon.log</string>
</dict>
</plist>
`, bin)
}

func installDaemonLaunchAgent(plistPath, bin string, dryRun bool) error {
	plist := daemonLaunchAgentPlist(bin)
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain, plistPath).Run()
	return exec.Command("launchctl", "bootstrap", domain, plistPath).Run()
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
`, version.Version, version.Version)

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
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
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
`, menubarBin, watchDir, kithBin)
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain, plistPath).Run()
	return exec.Command("launchctl", "bootstrap", domain, plistPath).Run()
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
	if !strings.ContainsAny(s, " \t'\"\\$") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
