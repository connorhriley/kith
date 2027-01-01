package fleet

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/worktree"
)

func startSafetyFleet(t *testing.T) (*daemon.Server, *Service, string) {
	t.Helper()
	repoDir := initFleetTestRepo(t)          // Cleanups run last to first: the service must stop before its repo goes.
	tmp, err := os.MkdirTemp("/tmp", "kfs-") // Unix socket paths must stay short.
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KITH_HOME", tmp)
	t.Setenv("KITH_STATE_DIR", filepath.Join(tmp, "st"))
	ctx, cancel := context.WithCancel(context.Background())
	core, err := daemon.Start(ctx, daemon.Options{SocketPath: tmp + "/c.sock", LockPath: tmp + "/c.lock", DBPath: tmp + "/c.db"})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := StartService(ctx, Options{CoreSocket: tmp + "/c.sock", FleetSocket: tmp + "/f.sock", DBPath: tmp + "/f.db", LogsDir: tmp + "/logs", MaxConcurrent: 3, Discover: func() []moduleapi.DiscoveredAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.Stop()
		svc.Wait()
		cancel()
		core.Stop()
		core.Wait()
		_ = os.RemoveAll(tmp)
	})
	return core, svc, repoDir
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func enqueue(t *testing.T, svc *Service, req DispatchRequest) RunRecord {
	t.Helper()
	req.Runner = "cmd"
	rec, err := svc.EnqueueRun(req)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func waitRun(t *testing.T, svc *Service, id, what string, ok func(*RunRecord) bool) *RunRecord {
	t.Helper()
	var rec *RunRecord
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if rec, _ = svc.store.GetRun(id); rec != nil && ok(rec) {
			return rec
		}
	}
	t.Fatalf("run never became %s: %+v", what, rec)
	return nil
}

func waitStatus(t *testing.T, svc *Service, id, status string) *RunRecord {
	t.Helper()
	return waitRun(t, svc, id, status, func(r *RunRecord) bool { return r.Status == status })
}

func started(r *RunRecord) bool { return r.PID > 0 }

func wantMainUntouched(t *testing.T, repoDir string) {
	t.Helper()
	if raw, _ := os.ReadFile(filepath.Join(repoDir, "src", "a.txt")); string(raw) != "base-a\n" {
		t.Fatalf("main changed: %q", raw)
	}
}

func TestCancelDuringVerifyNeverLands(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "echo x > src/a.txt", VerifyCmd: "sleep 3", LandingMode: "auto_merge"})
	waitRun(t, svc, r.ID, "verifying", func(r *RunRecord) bool { return strings.HasPrefix(r.StatusDetail, "Checking with") })
	if err := svc.CancelOrDiscardRun(r.ID, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3500 * time.Millisecond)
	waitStatus(t, svc, r.ID, RunCancelled)
	wantMainUntouched(t, repoDir)
}

func TestDiscardRunningRunStaysDiscarded(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "sleep 20"})
	g := waitRun(t, svc, r.ID, "started", started)
	if err := svc.CancelOrDiscardRun(r.ID, true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	waitStatus(t, svc, r.ID, RunDiscarded)
	if _, err := os.Stat(g.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}
}

func TestRunningRunCannotLand(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "echo partial > src/a.txt; git commit -qam p; sleep 20"})
	waitRun(t, svc, r.ID, "started", started)
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err == nil {
		t.Fatal("landed a run that was still working")
	}
	wantMainUntouched(t, repoDir)
}

func TestFailedCommitIsNotReady(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	gitRun(t, repoDir, "config", "commit.gpgsign", "true")
	gitRun(t, repoDir, "config", "gpg.program", "/usr/bin/false")
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "echo x > src/a.txt", Strategy: "merge"})
	waitStatus(t, svc, r.ID, RunNeedsReview)
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err == nil {
		t.Fatal("landed a worktree with uncommitted work")
	}
	wantMainUntouched(t, repoDir)
}

func TestRunWithoutChangesIsNotReady(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "true"})
	waitStatus(t, svc, r.ID, RunNeedsReview)
}

func TestDispatchFromLinkedWorktreeStartsFromPrimary(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	wt := filepath.Join(t.TempDir(), "feat")
	gitRun(t, repoDir, "worktree", "add", "-q", "-b", "feature", wt)
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, wt, "add", ".")
	gitRun(t, wt, "commit", "-qm", "wip")
	r := enqueue(t, svc, DispatchRequest{RepoDir: wt, CustomCmd: "echo x > src/a.txt"})
	g := waitStatus(t, svc, r.ID, RunReadyToMerge)
	if _, err := os.Stat(filepath.Join(g.WorktreePath, "wip.txt")); !os.IsNotExist(err) {
		t.Fatal("the run picked up another branch's unmerged work")
	}
}

func TestUntrustedVerifyIsRefused(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	if err := os.WriteFile(filepath.Join(repoDir, ".kith.toml"), []byte("[worktree]\nverify = \"true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnqueueRun(DispatchRequest{RepoDir: repoDir, Runner: "cmd", CustomCmd: "true"}); err == nil {
		t.Fatal("accepted an untrusted verify command")
	}
	if _, _, err := worktree.TrustRepoHooks(repoDir); err != nil {
		t.Fatal(err)
	}
	enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "true"})
}

func TestSecondFleetDaemonIsRefused(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "sleep 20"})
	waitRun(t, svc, r.ID, "started", started)
	dir := filepath.Dir(svc.fleetSock)
	if _, err := StartService(context.Background(), Options{CoreSocket: svc.coreSock, FleetSocket: svc.fleetSock, DBPath: dir + "/f.db", LogsDir: dir + "/logs"}); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second daemon: %v, want ErrAlreadyRunning", err)
	}
	if g, _ := svc.store.GetRun(r.ID); g.Status != RunRunning {
		t.Fatalf("the refused daemon changed the live run to %s", g.Status)
	}
}

func TestCancelDuringSetupReleasesLocks(t *testing.T) {
	core, svc, repoDir := startSafetyFleet(t)
	if err := os.WriteFile(filepath.Join(repoDir, ".kith.toml"), []byte("[worktree]\nsetup = \"sleep 1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := worktree.TrustRepoHooks(repoDir); err != nil {
		t.Fatal(err)
	}
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "sleep 20", ScopeGlobs: []string{"src/a.txt"}})
	waitStatus(t, svc, r.ID, RunRunning)
	time.Sleep(300 * time.Millisecond)
	if err := svc.CancelOrDiscardRun(r.ID, false); err != nil {
		t.Fatal(err)
	}
	if locks := core.Engine().GetAllStatus(repoDir).Repos[0].Locks; len(locks) != 0 {
		t.Fatalf("locks left behind: %+v", locks)
	}
}

func TestParallelRunsStartTogether(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	a := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "sleep 20", Parallel: true})
	b := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "sleep 20", Parallel: true})
	c := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "true"})
	waitRun(t, svc, a.ID, "started", started)
	waitRun(t, svc, b.ID, "started", started)
	if g, _ := svc.store.GetRun(c.ID); g.Status != RunQueued {
		t.Fatalf("an exclusive run started alongside others: %s", g.Status)
	}
}

func TestFailedRunLeavesNoOpenTask(t *testing.T) {
	_, svc, repoDir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: repoDir, CustomCmd: "exit 3"})
	waitStatus(t, svc, r.ID, RunFailed)
	eventually(t, "the run's task is closed", func() bool {
		var ws engine.WorkspaceStatus
		if err := svc.client.Call("status", map[string]string{"targetDir": repoDir}, &ws); err != nil || len(ws.Repos) == 0 {
			return false
		}
		for _, task := range ws.Repos[0].Tasks {
			if task.Status == "queued" || task.Status == "active" {
				return false
			}
		}
		return true
	})
}
