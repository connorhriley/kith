package fleet

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/worktree"
)

func initFleetTestRepo(t *testing.T) string {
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
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src", "a.txt"), []byte("base-a\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "src", "b.txt"), []byte("base-b\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	return dir
}

func TestWorktreeIncludeAndTrustedSetupHook(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KITH_HOME", home)
	t.Setenv("KITH_STATE_DIR", filepath.Join(home, "state"))

	repoDir := initFleetTestRepo(t)
	// Add gitignored cache dir listed in .worktreeinclude + .kith.toml setup hook.
	_ = os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte(".cache/\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(repoDir, ".cache"), 0o755)
	_ = os.WriteFile(filepath.Join(repoDir, ".cache", "warm.bin"), []byte("cached-bytes"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, ".worktreeinclude"), []byte(".cache\n../escape\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, ".kith.toml"), []byte("[worktree]\nsetup = \"echo hooked > .setup-ran\"\n"), 0o644)

	// Before trusting .kith.toml: .worktreeinclude hydrates, but untrusted setup hook MUST NOT run.
	raw, err := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	_ = raw
	wt1 := filepath.Join(t.TempDir(), "wt1")
	_ = os.MkdirAll(wt1, 0o755)
	hydrated := worktree.HydrateWorktreeInclude(repoDir, wt1)
	if len(hydrated) != 1 || hydrated[0] != ".cache" {
		t.Fatalf("expected .cache hydrated (and ../escape skipped), got %+v", hydrated)
	}
	gotCache, err := os.ReadFile(filepath.Join(wt1, ".cache", "warm.bin"))
	if err != nil || string(gotCache) != "cached-bytes" {
		t.Fatalf("hydrated cache mismatch: %q err=%v", string(gotCache), err)
	}
	ran, untrusted, _, err := worktree.RunTrustedHook(repoDir, wt1, "kith/test", "setup")
	if err != nil || ran || !untrusted {
		t.Fatalf("expected untrusted hook to be skipped safely, got ran=%v untrusted=%v err=%v", ran, untrusted, err)
	}

	// Explicitly trust .kith.toml -> setup hook now runs cleanly.
	if _, _, err := worktree.TrustRepoHooks(repoDir); err != nil {
		t.Fatal(err)
	}
	ran, untrusted, _, err = worktree.RunTrustedHook(repoDir, wt1, "kith/test", "setup")
	if err != nil || !ran || untrusted {
		t.Fatalf("expected trusted setup hook to run, got ran=%v untrusted=%v err=%v", ran, untrusted, err)
	}
	marker, err := os.ReadFile(filepath.Join(wt1, ".setup-ran"))
	if err != nil || strings.TrimSpace(string(marker)) != "hooked" {
		t.Fatalf("setup hook marker missing: %q err=%v", string(marker), err)
	}
}

func TestFleetScopeAwareSchedulerAndSquashLand(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "kith-fl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	t.Setenv("KITH_HOME", tmp)
	t.Setenv("KITH_STATE_DIR", filepath.Join(tmp, "st"))

	coreSock := filepath.Join(tmp, "c.sock")
	fleetSock := filepath.Join(tmp, "f.sock")

	ctx, cancel := context.WithCancel(context.Background())
	coreSrv, err := daemon.Start(ctx, daemon.Options{
		SocketPath: coreSock,
		LockPath:   filepath.Join(tmp, "c.lock"),
		DBPath:     filepath.Join(tmp, "c.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		coreSrv.Stop()
		coreSrv.Wait()
	}()

	svc, err := StartService(ctx, Options{
		CoreSocket:    coreSock,
		FleetSocket:   fleetSock,
		DBPath:        filepath.Join(tmp, "f.db"),
		LogsDir:       filepath.Join(tmp, "logs"),
		MaxConcurrent: 2,
		Discover:      func() []moduleapi.DiscoveredAgent { return nil }, // Not this machine's real agents.
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		svc.Stop()
		svc.Wait()
	}()

	repoDir := initFleetTestRepo(t)

	// Verify Fleet registered itself with kithd module contract.
	mods := coreSrv.Engine().ListModules()
	if len(mods) != 1 || mods[0].Name != "fleet" {
		t.Fatalf("expected fleet registered on kithd, got %+v", mods)
	}

	// Enqueue 3 runs:
	// r1 touches src/a.txt (sleeps briefly then writes)
	// r2 touches src/a.txt (must wait for r1 because scopes overlap!)
	// r3 touches src/b.txt (disjoint scope -> runs in parallel with r1!)
	r1, err := svc.EnqueueRun(DispatchRequest{
		RepoDir:    repoDir,
		Title:      "Update a.txt first",
		Runner:     "cmd",
		CustomCmd:  "sleep 0.3; echo run1 > src/a.txt",
		ScopeGlobs: []string{"src/a.txt"},
		VerifyCmd:  "grep -q run1 src/a.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := svc.EnqueueRun(DispatchRequest{
		RepoDir:    repoDir,
		Title:      "Update a.txt second",
		Runner:     "cmd",
		CustomCmd:  "echo run2 > src/a.txt",
		ScopeGlobs: []string{"src/a.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r3, err := svc.EnqueueRun(DispatchRequest{
		RepoDir:    repoDir,
		Title:      "Update b.txt parallel",
		Runner:     "cmd",
		CustomCmd:  "echo run3 > src/b.txt",
		ScopeGlobs: []string{"src/b.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait for all 3 runs to reach ready_to_merge (default hold landing mode).
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		g1, _ := svc.store.GetRun(r1.ID)
		g2, _ := svc.store.GetRun(r2.ID)
		g3, _ := svc.store.GetRun(r3.ID)
		if g1.Status == RunReadyToMerge && g2.Status == RunReadyToMerge && g3.Status == RunReadyToMerge {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	g1, _ := svc.store.GetRun(r1.ID)
	g2, _ := svc.store.GetRun(r2.ID)
	g3, _ := svc.store.GetRun(r3.ID)
	if g1.Status != RunReadyToMerge || g2.Status != RunReadyToMerge || g3.Status != RunReadyToMerge {
		t.Fatalf("expected all 3 runs ready_to_merge, got r1=%s(%s) r2=%s(%s) r3=%s(%s)",
			g1.Status, g1.Diagnostics, g2.Status, g2.Diagnostics, g3.Status, g3.Diagnostics)
	}
	// Verify r2 did not start before r1 finished (scope serialized!).
	if g2.StartedAt < g1.StartedAt {
		t.Fatalf("expected overlapping r2 to serialize after r1")
	}
	// Verify main checkout is still untouched while runs are held at ready_to_merge.
	rawA, _ := os.ReadFile(filepath.Join(repoDir, "src", "a.txt"))
	if string(rawA) != "base-a\n" {
		t.Fatalf("hold mode mutated main checkout prematurely: %q", string(rawA))
	}

	// Land r1 with squash + cleanup via Fleet action routed through kithd's `module.action` proxy!
	proxyResp, err := coreSrv.Engine().ProxyModuleAction(moduleapi.ActionRequest{
		Module:  "fleet",
		Action:  "run.land",
		Payload: map[string]any{"runId": r1.ID, "strategy": "squash", "cleanup": true},
	})
	if err != nil || !proxyResp.OK {
		t.Fatalf("module.action run.land failed: err=%v resp=%+v", err, proxyResp)
	}

	rawA, _ = os.ReadFile(filepath.Join(repoDir, "src", "a.txt"))
	if strings.TrimSpace(string(rawA)) != "run1" {
		t.Fatalf("expected main src/a.txt to contain run1 after squash land, got %q", string(rawA))
	}
	// Verify worktree was automatically cleaned up.
	if _, err := os.Stat(g1.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s removed on cleanup land", g1.WorktreePath)
	}

	// Verify Attention Queue & declarative menu UI reflect remaining ready_to_merge runs.
	snap := svc.Snapshot(repoDir)
	if snap.Counts.ReadyToMerge != 2 {
		t.Fatalf("expected 2 remaining ready_to_merge items, got %+v", snap.Counts)
	}
	ui := BuildMenuUI(snap)
	rawUI, _ := json.Marshal(ui)
	if !strings.Contains(string(rawUI), "ready to land") {
		t.Fatalf("expected menu UI headerHint to mention ready to land, got %s", string(rawUI))
	}

	// Clean up remaining runs cleanly.
	_ = svc.CancelOrDiscardRun(r2.ID, true)
	_ = svc.CancelOrDiscardRun(r3.ID, true)
}
