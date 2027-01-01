package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
)

// heldRepo starts a daemon and a repository in which another session holds b.txt.
func heldRepo(t *testing.T) (sock, dir string) {
	t.Helper()
	t.Setenv("KITH_HOOKS", "")
	t.Setenv("KITH_AGENT_ID", "")
	t.Setenv("KITH_AGENT_SCOPE", "")
	state, err := os.MkdirTemp("/tmp", "kith-hook-") // Unix socket paths must stay short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	sock = filepath.Join(state, "k.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := daemon.Start(ctx, daemon.Options{SocketPath: sock, LockPath: filepath.Join(state, "k.lock"), DBPath: filepath.Join(state, "k.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); srv.Wait() })
	dir = t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	var claim engine.ClaimResponse
	if err := daemon.NewClient(sock).Call("claim", engine.ClaimRequest{RepoDir: dir, SessionID: "holder", Client: "cli", PID: os.Getpid(), Patterns: []string{"b.txt"}}, &claim); err != nil || !claim.OK {
		t.Fatalf("%+v %v", claim, err)
	}
	return sock, dir
}

func TestLargeWriteIsStillChecked(t *testing.T) {
	sock, dir := heldRepo(t)
	payload, _ := json.Marshal(map[string]any{
		"session_id": "writer", "cwd": dir, "tool_name": "Write",
		"tool_input": map[string]string{"content": strings.Repeat("x", 3_000_000), "file_path": filepath.Join(dir, "b.txt")},
	})
	var stdout, stderr bytes.Buffer
	if code := Run(Options{Phase: "pre", Client: "claude", SocketPath: sock, Stdin: bytes.NewReader(payload), Stdout: &stdout, Stderr: &stderr}); code != 2 {
		t.Fatalf("exit %d, want 2 (refused); stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestCodexPatchIsCheckedForEveryFile(t *testing.T) {
	sock, dir := heldRepo(t)
	run := func(phase, patch string) (int, string) {
		payload, _ := json.Marshal(map[string]any{
			"session_id": "01a2d0db-f4c4-7da0-a4b7-4ee69d6bbde7", "cwd": dir, "tool_name": "apply_patch",
			"tool_input": map[string]string{"command": "*** Begin Patch\n" + patch + "\n*** End Patch"},
		})
		var stdout, stderr bytes.Buffer
		code := Run(Options{Phase: phase, Client: "codex", SocketPath: sock, Stdin: bytes.NewReader(payload), Stdout: &stdout, Stderr: &stderr})
		return code, stdout.String() + stderr.String()
	}
	if code, out := run("pre", "*** Add File: a.txt\n+git stash\n*** Update File: b.txt\n@@\n-x\n+y"); code != 2 || !strings.Contains(out, "b.txt") {
		t.Errorf("second file is held, got exit %d: %s", code, out)
	}
	if code, out := run("pre", "*** Update File: c.txt\n*** Move to: b.txt"); code != 2 {
		t.Errorf("moving onto a held file, got exit %d: %s", code, out)
	}
	if code, out := run("pre", "*** Add File: new dir/d.txt\n+git reset --hard"); code != 0 {
		t.Errorf("free file, got exit %d: %s", code, out)
	}
	if code, out := run("post", "*** Add File: new dir/d.txt\n+x"); code != 0 {
		t.Errorf("post: exit %d: %s", code, out)
	}
	var ws engine.WorkspaceStatus
	if err := daemon.NewClient(sock).Call("status", map[string]string{"targetDir": dir}, &ws); err != nil {
		t.Fatal(err)
	}
	for _, s := range ws.Repos[0].Sessions {
		if s.Client == "codex" && strings.Join(s.RecentFiles, ",") != "new dir/d.txt" {
			t.Errorf("recent files = %v", s.RecentFiles)
		}
	}
}

func TestCodexDecisionHasNoExtraFields(t *testing.T) {
	p := askPayload{ToolName: "Bash", Suggestions: []json.RawMessage{json.RawMessage(`{"type":"addRules","behavior":"allow"}`)}}
	if d := p.decision(engine.AskAnswer{Allow: true, Always: true}, "codex"); len(d) != 1 || d["behavior"] != "allow" {
		t.Errorf("allow = %v", d)
	}
	if d := p.decision(engine.AskAnswer{Message: "Use npm"}, "codex"); len(d) != 2 || d["behavior"] != "deny" || !strings.Contains(d["message"].(string), "Use npm") {
		t.Errorf("deny = %v", d)
	}
}
