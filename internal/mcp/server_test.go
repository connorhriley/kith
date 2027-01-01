package mcp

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
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	return dir
}

func TestMCPPerRepoSessionsAndCleanupOnEOF(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "kith-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	sock := filepath.Join(tmp, "d.sock")
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := daemon.Start(ctx, daemon.Options{
		SocketPath: sock,
		LockPath:   filepath.Join(tmp, "d.lock"),
		DBPath:     filepath.Join(tmp, "state.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		srv.Stop()
		srv.Wait()
	}()

	repoA := initTestRepo(t)
	repoB := initTestRepo(t)

	// Send initialize, tools/list, kith_work on repoA, kith_work on repoB, kith_finish on repoA, then EOF.
	reqs := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2024-11-05"}},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list"},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{
			"name":      "kith_work",
			"arguments": map[string]any{"repo": repoA, "title": "Task A", "scopeGlobs": []string{"main.go"}},
		}},
		{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": map[string]any{
			"name":      "kith_work",
			"arguments": map[string]any{"repo": repoB, "title": "Task B", "scopeGlobs": []string{"main.go"}},
		}},
		{"jsonrpc": "2.0", "id": 5, "method": "tools/call", "params": map[string]any{
			"name":      "kith_finish",
			"arguments": map[string]any{"repo": repoA, "summary": "done A"},
		}},
	}
	var inBuf bytes.Buffer
	for _, r := range reqs {
		b, _ := json.Marshal(r)
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}
	var outBuf bytes.Buffer
	mcpSrv := NewServer(repoA, sock)
	if err := mcpSrv.ServeStdio(&inBuf, &outBuf); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != len(reqs) {
		t.Fatalf("expected %d responses, got %d:\n%s", len(reqs), len(lines), outBuf.String())
	}

	// Verify repoA and repoB got distinct sessions and BOTH are cleaned up on EOF (repoA via kith_finish, repoB via EOF Cleanup).
	wsA, _ := srv.Engine().GetStatus(repoA)
	wsB, _ := srv.Engine().GetStatus(repoB)
	if len(wsA.Repos[0].Locks) != 0 {
		t.Fatalf("expected repoA locks released via kith_finish, got %+v", wsA.Repos[0].Locks)
	}
	if len(wsB.Repos[0].Locks) != 0 || len(wsB.Repos[0].Sessions) != 0 {
		t.Fatalf("expected repoB session & locks released on MCP EOF, got sessions=%d locks=%d", len(wsB.Repos[0].Sessions), len(wsB.Repos[0].Locks))
	}
}
