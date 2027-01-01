package install

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallPreservesNonKithConfigsAndUninstallCleansUp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KITH_HOME", home)
	t.Setenv("KITH_STATE_DIR", filepath.Join(home, ".local/share/kith"))

	// Seed pre-existing user MCP servers and custom Claude hooks that must be preserved.
	claudeJSON := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudeJSON, []byte(`{"mcpServers":{"other":{"command":"foo"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeSettings := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(claudeSettings, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Read","hooks":[{"type":"command","command":"echo custom"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexToml := filepath.Join(codexDir, "config.toml")
	if err := os.WriteFile(codexToml, []byte("[mcp_servers.other]\ncommand = \"other\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Dry-run leaves files untouched.
	rep := Install(home, true)
	if !rep.OK {
		t.Fatalf("dry-run install failed: %+v", rep)
	}
	raw, _ := os.ReadFile(claudeJSON)
	if strings.Contains(string(raw), `"kith"`) {
		t.Fatal("dry-run modified .claude.json")
	}

	// Apply directly to JSON/TOML helpers (skipping live daemon spawn against test binary).
	bin := "/opt/homebrew/bin/kith"
	if err := upsertJSONMCP(claudeJSON, "mcpServers", map[string]any{"command": bin, "args": []string{"mcp"}}, false); err != nil {
		t.Fatal(err)
	}
	if err := upsertClaudeHooks(claudeSettings, bin, false); err != nil {
		t.Fatal(err)
	}
	if err := upsertCodexTOML(codexToml, bin, false); err != nil {
		t.Fatal(err)
	}

	// Verify both existing user servers/hooks AND new kith entries coexist without Cellar/node paths.
	rawClaude, _ := os.ReadFile(claudeJSON)
	var parsed map[string]map[string]any
	if err := json.Unmarshal(rawClaude, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["mcpServers"]["other"] == nil || parsed["mcpServers"]["kith"] == nil {
		t.Fatalf("expected both other and kith MCP entries: %s", string(rawClaude))
	}

	rawHooks, _ := os.ReadFile(claudeSettings)
	if !strings.Contains(string(rawHooks), "echo custom") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook pre --client claude") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook ask --client claude") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook stop --client claude") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook wait --client claude") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook event --client claude --type prompt") ||
		!strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook event --client claude --type notification") {
		t.Fatalf("claude hooks missing custom or kith entries: %s", string(rawHooks))
	}
	if strings.Contains(string(rawHooks), "Cellar") || strings.Contains(string(rawHooks), "node") {
		t.Fatalf("go hooks should not reference node or Cellar: %s", string(rawHooks))
	}

	rawCodex, _ := os.ReadFile(codexToml)
	if !strings.Contains(string(rawCodex), "[mcp_servers.other]") || !strings.Contains(string(rawCodex), `command = "/opt/homebrew/bin/kith"`) {
		t.Fatalf("unexpected codex config:\n%s", string(rawCodex))
	}

	// Uninstall removes kith while preserving "other".
	if _, err := removeJSONMCP(claudeJSON, "mcpServers", false); err != nil {
		t.Fatal(err)
	}
	rawAfter, _ := os.ReadFile(claudeJSON)
	if strings.Contains(string(rawAfter), `"kith"`) || !strings.Contains(string(rawAfter), `"other"`) {
		t.Fatalf("uninstall did not preserve other cleanly: %s", string(rawAfter))
	}
}

func TestEnsureMacAppBundleCreatesValidBundle(t *testing.T) {
	stateDir := t.TempDir()
	fakeBin := filepath.Join(stateDir, "kith-menubar")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	destBin, err := ensureMacAppBundle(stateDir, fakeBin, false)
	if err != nil {
		t.Fatalf("ensureMacAppBundle: %v", err)
	}
	expectedBin := filepath.Join(stateDir, "Kith.app", "Contents", "MacOS", "kith-menubar")
	if destBin != expectedBin {
		t.Fatalf("destBin = %q, want %q", destBin, expectedBin)
	}
	plistBytes, err := os.ReadFile(filepath.Join(stateDir, "Kith.app", "Contents", "Info.plist"))
	if err != nil {
		t.Fatalf("read Info.plist: %v", err)
	}
	plist := string(plistBytes)
	for _, want := range []string{"dev.kith.radar", "AppIcon", "<key>LSUIElement</key>", "<true/>"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("Info.plist missing %q:\n%s", want, plist)
		}
	}
	iconBytes, err := os.ReadFile(filepath.Join(stateDir, "Kith.app", "Contents", "Resources", "AppIcon.icns"))
	if err != nil || len(iconBytes) < 1000 || string(iconBytes[:4]) != "icns" {
		t.Fatalf("expected valid embedded AppIcon.icns (len=%d err=%v)", len(iconBytes), err)
	}
}

func TestDaemonLaunchAgentIsNotThrottled(t *testing.T) {
	t.Setenv("KITH_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	plist := daemonLaunchAgentPlist("/opt/homebrew/bin/kith")
	for _, want := range []string{"<key>ProcessType</key>\n  <string>Interactive</string>", "<string>/opt/homebrew/bin/kith</string>"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("LaunchAgent missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "/tmp/kith-daemon.log") {
		t.Fatalf("LaunchAgent should not log to shared /tmp:\n%s", plist)
	}
}

func TestShellQuoteAndXMLEscaping(t *testing.T) {
	if got := shellQuote("/opt/homebrew/bin/kith"); got != "/opt/homebrew/bin/kith" {
		t.Fatalf("expected safe path unquoted, got %q", got)
	}
	for _, dangerous := range []string{
		"/tmp/a;touch pwn/kith",
		"/tmp/a`id`/kith",
		"/tmp/a|cat/kith",
		"/tmp/a(b)/kith",
		"/tmp/a&b/kith",
		"/tmp/a'b/kith",
		"/tmp/a b/kith",
	} {
		q := shellQuote(dangerous)
		if !strings.HasPrefix(q, "'") || !strings.HasSuffix(q, "'") {
			t.Fatalf("expected %q to be single-quoted, got %q", dangerous, q)
		}
	}

	evil := `/tmp/<string>pwn</string>&"x"/kith`
	dPlist := daemonLaunchAgentPlist(evil)
	if strings.Contains(dPlist, "<string>pwn</string>") {
		t.Fatalf("daemon plist failed to XML-escape path:\n%s", dPlist)
	}
	rPlist := radarLaunchAgentPlist(evil, evil, evil)
	if strings.Contains(rPlist, "<string>pwn</string>") {
		t.Fatalf("radar plist failed to XML-escape path:\n%s", rPlist)
	}
	fPlist := fleetLaunchAgentPlist(evil)
	if strings.Contains(fPlist, "<string>pwn</string>") {
		t.Fatalf("fleet plist failed to XML-escape path:\n%s", fPlist)
	}
}

func TestUninstallRemovesHooksAndCodexAndDryRunDoesNotMutate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KITH_HOME", home)
	t.Setenv("KITH_STATE_DIR", filepath.Join(home, ".local/share/kith"))

	claudeSettings := filepath.Join(home, ".claude", "settings.json")
	cursorHooks := filepath.Join(home, ".cursor", "hooks.json")
	codexToml := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cursorHooks), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(codexToml), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(claudeSettings, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Read","hooks":[{"type":"command","command":"echo keep"}]}]}}`), 0o600)
	_ = os.WriteFile(cursorHooks, []byte(`{"version":1,"hooks":{"preToolUse":[{"command":"echo keep-cursor"}]}}`), 0o600)
	_ = os.WriteFile(codexToml, []byte("[mcp_servers.other]\ncommand = \"other\"\n"), 0o600)

	bin := "/opt/homebrew/bin/kith"
	if err := upsertClaudeHooks(claudeSettings, bin, false); err != nil {
		t.Fatal(err)
	}
	if err := upsertCursorHooks(cursorHooks, bin, false); err != nil {
		t.Fatal(err)
	}
	if err := upsertCodexTOML(codexToml, bin, false); err != nil {
		t.Fatal(err)
	}

	// Dry-run uninstall reports planned removals without modifying files.
	dryRep := Uninstall(true)
	if !dryRep.OK {
		t.Fatalf("dry-run uninstall failed: %+v", dryRep)
	}
	for _, c := range dryRep.Checks {
		if !strings.Contains(c.Detail, "would ") {
			t.Fatalf("expected dry-run detail to say 'would ...', got %+v", c)
		}
	}
	rawClaudeDry, _ := os.ReadFile(claudeSettings)
	if !strings.Contains(string(rawClaudeDry), "hook pre") {
		t.Fatalf("dry-run uninstall modified claude settings")
	}

	// Real uninstall removes Kith hooks and Codex section while preserving user entries.
	rep := Uninstall(false)
	if !rep.OK {
		t.Fatalf("uninstall failed: %+v", rep)
	}
	rawClaude, _ := os.ReadFile(claudeSettings)
	if strings.Contains(string(rawClaude), "hook pre") || strings.Contains(string(rawClaude), "hook event") || !strings.Contains(string(rawClaude), "echo keep") {
		t.Fatalf("claude hooks not cleaned cleanly:\n%s", string(rawClaude))
	}
	rawCursor, _ := os.ReadFile(cursorHooks)
	if strings.Contains(string(rawCursor), "hook pre") || strings.Contains(string(rawCursor), "hook event") || !strings.Contains(string(rawCursor), "echo keep-cursor") {
		t.Fatalf("cursor hooks not cleaned cleanly:\n%s", string(rawCursor))
	}
	rawCodex, _ := os.ReadFile(codexToml)
	if strings.Contains(string(rawCodex), "mcp_servers.kith") || !strings.Contains(string(rawCodex), "[mcp_servers.other]") {
		t.Fatalf("codex config not cleaned cleanly:\n%s", string(rawCodex))
	}
}

func TestAntigravityHooksKeepOtherHooksAndUserDisable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(p, []byte(`{"lint":{"Stop":[{"command":"echo hi"}]},"kith":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := upsertAntigravityHooks(p, "/opt/homebrew/bin/kith", false); err != nil {
		t.Fatal(err)
	}
	doc, err := readJSONObject(p)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := doc["kith"].(map[string]any)
	if doc["lint"] == nil || entry["enabled"] != false || entry["PreToolUse"] == nil {
		t.Fatalf("unexpected hooks.json: %v", doc)
	}
	if removed, err := removeAntigravityHooks(p, false); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if doc, _ = readJSONObject(p); doc["kith"] != nil || doc["lint"] == nil {
		t.Fatalf("after uninstall: %v", doc)
	}
}

func TestCodexHooksKeepTheirPlaceAndNeedReview(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	install := func(bin string) string {
		if err := upsertCodexHooks(path, bin, false); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(path)
		return string(raw)
	}
	first := install("/opt/homebrew/bin/kith")
	// The user adds a hook after Kith's. Installing again must not move Kith's behind it.
	doc, _ := readJSONObject(path)
	pre := doc["hooks"].(map[string]any)["PreToolUse"].([]any)
	doc["hooks"].(map[string]any)["PreToolUse"] = append(pre, map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "echo later"}}})
	if err := writeJSONAtomic(path, doc); err != nil {
		t.Fatal(err)
	}
	second := install("/opt/homebrew/bin/kith")
	if a, b := strings.Index(second, "hook pre --client codex"), strings.Index(second, "echo later"); a < 0 || a > b || strings.Count(second, "hook pre --client codex") != 1 {
		t.Errorf("moved or duplicated:\n%s", second)
	}
	if !strings.Contains(first, "echo mine") {
		t.Error("lost the user's hook")
	}
	if codexHooksReviewed(path) {
		t.Error("claims the user reviewed the hooks")
	}
	toml := ""
	for _, k := range []string{"pre_tool_use:1", "permission_request:0"} {
		toml += fmt.Sprintf("[hooks.state.%q]\ntrusted_hash = \"sha256:x\"\n\n", path+":"+k+":0")
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if !codexHooksReviewed(path) {
		t.Error("misses the user's review")
	}
	if removed, err := removeCodexHooks(path, false); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "kith") || !strings.Contains(string(raw), "echo later") {
		t.Errorf("after removal:\n%s", raw)
	}
}
