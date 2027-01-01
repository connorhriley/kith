package proc

import "testing"

func TestClassifyAgentProcess(t *testing.T) {
	for _, tc := range []struct{ path, args, want string }{
		{"claude", "", "claude"},
		{"/Users/u/Library/Application Support/Claude/claude-code/2.1.358/ab/claude.app/Contents/MacOS/claude", "--verbose", "claude"},
		{"/Applications/Claude.app/Contents/MacOS/Claude", "", ""},
		{"claude", "-p fix the kith helper and grep output", "claude"},
		{"/opt/homebrew/bin/node", "/opt/homebrew/bin/codex exec hi", "codex"},
		{"/usr/bin/node", "/lib/node_modules/@google/gemini-cli/dist/index.js", "gemini"},
		{"/usr/bin/node", "server.js --note /claude", ""},
		{"codex", "mcp-server", ""},
		{"/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex", "-c features.x=true app-server --analytics", ""},
		{"codex", "exec fix the app-server", "codex"},
		{"kith-fleet", "daemon", ""},
	} {
		if got := classifyAgentProcess(tc.path, tc.args); got != tc.want {
			t.Errorf("classify(%q, %q) = %q, want %q", tc.path, tc.args, got, tc.want)
		}
	}
}

func TestParseProcessesKeepsSpacesInPaths(t *testing.T) {
	path := "/Users/u/Application Support/x/claude"
	rows := parseProcesses("  12   1 ??       "+path+"\n", "  12 "+path+" -p hello world\n")
	if len(rows) != 1 || rows[0].path != path || rows[0].args != "-p hello world" || rows[0].ppid != 1 {
		t.Fatalf("got %+v", rows)
	}
}

func TestDesktopAgentOutsideGitIsKept(t *testing.T) {
	if isBackgroundServer("", "/Users/me/notes") {
		t.Fatal("hid a desktop agent working in a plain folder")
	}
	if !isBackgroundServer("", "/") {
		t.Fatal("kept a server with no terminal or folder")
	}
}
