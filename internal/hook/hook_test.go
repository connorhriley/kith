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

func TestLargeWriteIsStillChecked(t *testing.T) {
	t.Setenv("KITH_HOOKS", "")
	t.Setenv("KITH_AGENT_ID", "")
	t.Setenv("KITH_AGENT_SCOPE", "")
	state, err := os.MkdirTemp("/tmp", "kith-hook-") // Unix socket paths must stay short.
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
	var claim engine.ClaimResponse
	if err := daemon.NewClient(sock).Call("claim", engine.ClaimRequest{RepoDir: dir, SessionID: "holder", Client: "cli", PID: os.Getpid(), Patterns: []string{"b.txt"}}, &claim); err != nil || !claim.OK {
		t.Fatalf("%+v %v", claim, err)
	}
	payload, _ := json.Marshal(map[string]any{
		"session_id": "writer", "cwd": dir, "tool_name": "Write",
		"tool_input": map[string]string{"content": strings.Repeat("x", 3_000_000), "file_path": filepath.Join(dir, "b.txt")},
	})
	var stdout, stderr bytes.Buffer
	if code := Run(Options{Phase: "pre", Client: "claude", SocketPath: sock, Stdin: bytes.NewReader(payload), Stdout: &stdout, Stderr: &stderr}); code != 2 {
		t.Fatalf("exit %d, want 2 (refused); stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
}
