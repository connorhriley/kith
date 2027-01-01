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

func TestAntigravityEditsAreLockedAndConflictsDenied(t *testing.T) {
	t.Setenv("KITH_HOOKS", "")
	t.Setenv("KITH_AGENT_ID", "")
	t.Setenv("KITH_AGENT_SCOPE", "")
	state, err := os.MkdirTemp("/tmp", "kith-ag-") // Unix socket paths must stay short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	sock := filepath.Join(state, "k.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := daemon.Start(ctx, daemon.Options{SocketPath: sock, LockPath: filepath.Join(state, "k.lock"), DBPath: filepath.Join(state, "k.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); srv.Wait() })
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	dc := daemon.NewClient(sock)
	claim := func(session, file string) bool {
		var resp engine.ClaimResponse
		err := dc.Call("claim", engine.ClaimRequest{RepoDir: dir, SessionID: session, Client: "cli", PID: os.Getpid(), Patterns: []string{file}}, &resp)
		return err == nil && resp.OK
	}
	pre := func(tool string, args map[string]any) map[string]any {
		payload, _ := json.Marshal(map[string]any{
			"conversationId": "ag-1", "workspacePaths": []string{dir}, "hookEventName": "PreToolUse",
			"toolCall": map[string]any{"id": "t1", "name": tool, "args": args},
		})
		var stdout, stderr bytes.Buffer
		if code := Run(Options{Phase: "pre", Client: "antigravity", SocketPath: sock, Stdin: bytes.NewReader(payload), Stdout: &stdout, Stderr: &stderr}); code != 0 {
			t.Fatalf("exit %d: Antigravity ignores hooks that fail", code)
		}
		var out map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("stdout %q: %v", stdout.String(), err)
		}
		return out
	}

	if !claim("holder", "held.txt") {
		t.Fatal("setup claim failed")
	}
	for _, tool := range []string{"edit_file", "write_file"} {
		out := pre(tool, map[string]any{"Path": filepath.Join(dir, "held.txt")})
		if reason, _ := out["reason"].(string); out["decision"] != "deny" || !strings.Contains(reason, "held.txt") {
			t.Fatalf("%s on a held file: %v, want a denial naming the file", tool, out)
		}
	}
	if out := pre("edit_file", map[string]any{"Path": filepath.Join(dir, "free.txt")}); len(out) != 0 {
		t.Fatalf("edit of a free file: %v, want {}", out)
	}
	if claim("holder", "free.txt") {
		t.Fatal("Antigravity's edit did not lock the file")
	}
	if out := pre("run_command", map[string]any{"CommandLine": "ls"}); len(out) != 0 {
		t.Fatalf("harmless command: %v, want {}", out)
	}
}
