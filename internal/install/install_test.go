package install

import (
	"encoding/json"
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
	if !strings.Contains(string(rawHooks), "echo custom") || !strings.Contains(string(rawHooks), "/opt/homebrew/bin/kith hook pre --client claude") {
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
	if err := removeJSONMCP(claudeJSON, false); err != nil {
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
	plist := daemonLaunchAgentPlist("/opt/homebrew/bin/kith")
	for _, want := range []string{"<key>ProcessType</key>\n  <string>Interactive</string>", "<string>/opt/homebrew/bin/kith</string>"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("LaunchAgent missing %q:\n%s", want, plist)
		}
	}
}
