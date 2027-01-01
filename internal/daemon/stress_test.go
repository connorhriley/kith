package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/store"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "shared.ts"), []byte("export const shared = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		p := filepath.Join(dir, "src", fmt.Sprintf("file-%d.ts", i))
		if err := os.WriteFile(p, []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-m", "initial")
	return dir
}

// shortSocketDir creates a short temp directory under /tmp so macOS's 104-byte AF_UNIX path limit is never hit.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "kith-st-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func TestStress50ConcurrentHooksOverUnixSocket(t *testing.T) {
	repoDir := initTempGitRepo(t)
	stateDir := shortSocketDir(t)
	sockPath := filepath.Join(stateDir, "kithd.sock")
	lockPath := filepath.Join(stateDir, "kithd.lock")
	dbPath := filepath.Join(stateDir, "state.db")

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Start(ctx, Options{SocketPath: sockPath, LockPath: lockPath, DBPath: dbPath})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		srv.Wait()
	})

	pid := os.Getpid()
	sharedFile := filepath.Join(repoDir, "src", "shared.ts")

	var sharedWins atomic.Int32
	var sharedDenies atomic.Int32
	var disjointWins atomic.Int32
	var transportErrs atomic.Int32

	start := time.Now()
	var wg sync.WaitGroup

	// 25 workers race for the same shared file (exactly 1 must win, 24 must be denied).
	for i := range 25 {
		i := i
		wg.Go(func() {
			c := NewClient(sockPath)
			var resp engine.PreHookResponse
			err := c.Call("hook.pre", engine.PreHookRequest{
				RepoDir:   repoDir,
				Client:    "claude",
				SessionID: fmt.Sprintf("contender-%d", i),
				PID:       pid,
				ToolName:  "Edit",
				FilePath:  sharedFile,
			}, &resp)
			if err != nil {
				transportErrs.Add(1)
				return
			}
			if resp.Allowed {
				sharedWins.Add(1)
			} else if resp.ExitCode == 2 {
				sharedDenies.Add(1)
			}
		})
	}

	// 25 workers concurrently claim disjoint files (all 25 must succeed).
	for i := range 25 {
		i := i
		wg.Go(func() {
			c := NewClient(sockPath)
			var resp engine.PreHookResponse
			err := c.Call("hook.pre", engine.PreHookRequest{
				RepoDir:   repoDir,
				Client:    "claude",
				SessionID: fmt.Sprintf("disjoint-%d", i),
				PID:       pid,
				ToolName:  "Edit",
				FilePath:  filepath.Join(repoDir, "src", fmt.Sprintf("file-%d.ts", i)),
			}, &resp)
			if err != nil {
				transportErrs.Add(1)
				return
			}
			if resp.Allowed {
				disjointWins.Add(1)
			}
		})
	}

	wg.Wait()
	elapsed := time.Since(start)

	if transportErrs.Load() != 0 {
		t.Fatalf("expected 0 transport errors across 50 parallel hooks, got %d", transportErrs.Load())
	}
	if sharedWins.Load() != 1 || sharedDenies.Load() != 24 {
		t.Fatalf("shared contention: wins=%d denies=%d, want wins=1 denies=24", sharedWins.Load(), sharedDenies.Load())
	}
	if disjointWins.Load() != 25 {
		t.Fatalf("disjoint claims: wins=%d, want 25", disjointWins.Load())
	}
	if elapsed > 10*time.Second {
		t.Fatalf("50 concurrent hooks took %v (too slow)", elapsed)
	}

	// Verify passive WAL checkpoint succeeds cleanly under active state.
	srv.Engine().CheckpointWAL()
	ws := srv.Engine().GetAllStatus(repoDir)
	if len(ws.Repos) != 1 || len(ws.Repos[0].Locks) != 26 {
		t.Fatalf("expected 26 total active locks (1 shared + 25 disjoint), got %d", len(ws.Repos[0].Locks))
	}
}

func TestDaemonSigkillCrashRecoveryAndPersistence(t *testing.T) {
	// Build a temporary real kith binary so we can test genuine SIGKILL + socket auto-restart.
	binDir := t.TempDir()
	kithBin := filepath.Join(binDir, "kith")
	build := exec.Command("go", "build", "-o", kithBin, "../../cmd/kith")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build kith: %v\n%s", err, string(out))
	}

	repoDir := initTempGitRepo(t)
	stateDir := shortSocketDir(t)
	sockPath := filepath.Join(stateDir, "kithd.sock")

	env := append(os.Environ(),
		"KITH_STATE_DIR="+stateDir,
		"KITH_SOCKET="+sockPath,
	)

	// Start daemon #1 directly so we hold its PID for SIGKILL.
	d1 := exec.Command(kithBin, "daemon", "--socket", sockPath)
	d1.Env = env
	if err := d1.Start(); err != nil {
		t.Fatalf("start daemon 1: %v", err)
	}

	// Wait until socket responds to ping.
	client := NewClient(sockPath)
	deadline := time.Now().Add(5 * time.Second)
	var ping1 PingResult
	for time.Now().Before(deadline) {
		if err := client.callOnce("ping", defaultTimeout, nil, &ping1); err == nil && ping1.PID > 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if ping1.PID == 0 {
		_ = d1.Process.Kill()
		t.Fatalf("daemon 1 never became reachable")
	}

	// Populate durable state: session + lock + handoff + workflowMode + enforcement.
	var pre engine.PreHookResponse
	if err := client.callOnce("hook.pre", defaultTimeout, engine.PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "survivor", PID: os.Getpid(),
		ToolName: "Edit", FilePath: filepath.Join(repoDir, "src", "shared.ts"),
	}, &pre); err != nil || !pre.Allowed {
		_ = d1.Process.Kill()
		t.Fatalf("hook.pre failed: %v %+v", err, pre)
	}
	var modeRes map[string]string
	if err := client.callOnce("mode.set", defaultTimeout, map[string]string{"repoDir": repoDir, "mode": "worktrees"}, &modeRes); err != nil {
		_ = d1.Process.Kill()
		t.Fatalf("mode.set failed: %v", err)
	}
	var enfRes map[string]string
	if err := client.callOnce("config.set", defaultTimeout, map[string]string{"enforcement": "warn"}, &enfRes); err != nil {
		_ = d1.Process.Kill()
		t.Fatalf("config.set failed: %v", err)
	}
	var ho store.HandoffRecord
	if err := client.callOnce("handoff.write", defaultTimeout, engine.HandoffRequest{
		RepoDir: repoDir, SessionID: pre.SessionID, Kind: "note", Summary: "survives sigkill",
	}, &ho); err != nil {
		_ = d1.Process.Kill()
		t.Fatalf("handoff.write failed: %v", err)
	}

	// Hard-kill daemon #1 with SIGKILL (leaves stale kithd.sock behind).
	if err := d1.Process.Kill(); err != nil {
		t.Fatalf("kill daemon 1: %v", err)
	}
	_, _ = d1.Process.Wait()

	// Start daemon #2 over the stale socket and lockfile.
	d2 := exec.Command(kithBin, "daemon", "--socket", sockPath)
	d2.Env = env
	if err := d2.Start(); err != nil {
		t.Fatalf("start daemon 2: %v", err)
	}
	t.Cleanup(func() {
		_ = client.callOnce("shutdown", defaultTimeout, nil, nil)
		_ = d2.Process.Kill()
		_, _ = d2.Process.Wait()
	})

	var ping2 PingResult
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := client.callOnce("ping", defaultTimeout, nil, &ping2); err == nil && ping2.PID > 0 && ping2.PID != ping1.PID {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if ping2.PID == 0 || ping2.PID == ping1.PID {
		t.Fatalf("daemon 2 did not replace crashed daemon 1 (pid1=%d pid2=%d)", ping1.PID, ping2.PID)
	}

	// Confirm every piece of durable state survived the crash.
	var ws engine.WorkspaceStatus
	if err := client.callOnce("status.all", defaultTimeout, map[string]string{"focusDir": repoDir}, &ws); err != nil {
		t.Fatalf("status.all after recovery: %v", err)
	}
	if ws.EnforcementMode != "warn" {
		t.Fatalf("enforcementMode = %q, want warn", ws.EnforcementMode)
	}
	if len(ws.Repos) != 1 {
		t.Fatalf("repos count = %d, want 1", len(ws.Repos))
	}
	r := ws.Repos[0]
	if r.WorkflowMode != "worktrees" {
		t.Fatalf("workflowMode = %q, want worktrees", r.WorkflowMode)
	}
	if len(r.Sessions) != 1 || len(r.Locks) != 1 || len(r.Handoffs) != 1 {
		t.Fatalf("recovered state mismatch: sessions=%d locks=%d handoffs=%d", len(r.Sessions), len(r.Locks), len(r.Handoffs))
	}
	if r.Handoffs[0].Summary != "survives sigkill" {
		t.Fatalf("recovered handoff summary = %q", r.Handoffs[0].Summary)
	}
}

func TestLegacyCoordImportAndIdempotence(t *testing.T) {
	repoDir := initTempGitRepo(t)

	// Create a realistic legacy .coord/state.db with workflow_mode and handoffs.
	coordDir := filepath.Join(repoDir, ".coord")
	if err := os.MkdirAll(coordDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(coordDir, "state.db")
	ldb, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ldb.Exec(`
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE handoffs (
	id TEXT PRIMARY KEY,
	task_id TEXT,
	agent_id TEXT NOT NULL,
	client TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	summary TEXT NOT NULL DEFAULT '',
	files_json TEXT NOT NULL DEFAULT '[]',
	branch TEXT,
	created_at INTEGER NOT NULL
);
INSERT INTO meta(key, value) VALUES ('workflow_mode', 'worktrees');
INSERT INTO handoffs(id, task_id, agent_id, client, kind, summary, files_json, branch, created_at) VALUES
	('ho-1', '', 'claude-old', 'claude-code', 'done', 'Finished auth refactor', '["src/shared.ts"]', 'main', 1700000001000),
	('ho-2', '', 'devin-old', 'devin-cli', 'note', 'Left test fixture notes', '[]', 'main', 1700000002000);
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := ldb.Close(); err != nil {
		t.Fatal(err)
	}
	beforeStat, err := os.Stat(legacyPath)
	if err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	eng, err := engine.New(st)
	if err != nil {
		t.Fatal(err)
	}

	ws := eng.GetAllStatus(repoDir)
	if len(ws.Repos) != 1 {
		t.Fatalf("expected 1 repo, got %d", len(ws.Repos))
	}
	if ws.Repos[0].WorkflowMode != "worktrees" {
		t.Fatalf("imported workflowMode = %q, want worktrees", ws.Repos[0].WorkflowMode)
	}
	if len(ws.Repos[0].Handoffs) != 2 {
		t.Fatalf("imported handoffs = %d, want 2", len(ws.Repos[0].Handoffs))
	}
	if ws.Repos[0].Handoffs[0].Details["client"] != "devin-cli" {
		t.Fatalf("expected preserved client metadata, got %+v", ws.Repos[0].Handoffs[0].Details)
	}

	// Re-hydrating a fresh engine must remain idempotent and never modify legacy DB.
	eng2, err := engine.New(st)
	if err != nil {
		t.Fatal(err)
	}
	ws2 := eng2.GetAllStatus(repoDir)
	if len(ws2.Repos[0].Handoffs) != 2 {
		t.Fatalf("idempotent handoffs = %d, want 2", len(ws2.Repos[0].Handoffs))
	}
	afterStat, err := os.Stat(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !afterStat.ModTime().Equal(beforeStat.ModTime()) || afterStat.Size() != beforeStat.Size() {
		t.Fatalf("legacy .coord/state.db was modified during read-only import")
	}
}

func TestCorruptSocketPayloadAndNonGitFailOpen(t *testing.T) {
	stateDir := shortSocketDir(t)
	sockPath := filepath.Join(stateDir, "kithd.sock")
	lockPath := filepath.Join(stateDir, "kithd.lock")
	dbPath := filepath.Join(stateDir, "state.db")

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Start(ctx, Options{SocketPath: sockPath, LockPath: lockPath, DBPath: dbPath})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		srv.Wait()
	})

	// Send garbage JSON and unknown method directly over raw Unix socket.
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("{not-json\n{\"method\":\"nope\"}\n"))
	buf := make([]byte, 1024)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(buf)
	_ = conn.Close()
	if err != nil || n == 0 {
		t.Fatalf("expected graceful error response on bad JSON, got n=%d err=%v", n, err)
	}

	// Daemon must still be alive and fail-open on non-Git directories.
	c := NewClient(sockPath)
	nonGitDir := t.TempDir()
	var resp engine.PreHookResponse
	if err := c.Call("hook.pre", engine.PreHookRequest{
		RepoDir: nonGitDir, Client: "claude", SessionID: "s1", PID: os.Getpid(),
		ToolName: "Edit", FilePath: filepath.Join(nonGitDir, "foo.txt"),
	}, &resp); err != nil {
		t.Fatalf("daemon unhealthy after bad JSON: %v", err)
	}
	if !resp.Allowed || resp.ExitCode != 0 {
		t.Fatalf("non-Git repo should fail-open cleanly, got %+v", resp)
	}
}

// A client can connect just as kithd stops. Left open, it would keep kithd from ever exiting.
func TestConnectionAcceptedWhileStoppingIsClosed(t *testing.T) {
	dir := shortSocketDir(t)
	srv, err := Start(context.Background(), Options{SocketPath: dir + "/k.sock", LockPath: dir + "/k.lock", DBPath: dir + "/k.db"})
	if err != nil {
		t.Fatal(err)
	}
	srv.Stop()
	srv.Wait()
	client, late := net.Pipe()
	defer client.Close()
	if srv.trackConn(late) {
		t.Fatal("it kept a connection after stopping")
	}
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection is still open: %v", err)
	}
}

func TestDaemonShutdownClosesOpenSubscribersAndIdleClients(t *testing.T) {
	stateDir := shortSocketDir(t)
	sockPath := filepath.Join(stateDir, "kithd.sock")
	lockPath := filepath.Join(stateDir, "kithd.lock")
	dbPath := filepath.Join(stateDir, "state.db")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv, err := Start(ctx, Options{SocketPath: sockPath, LockPath: lockPath, DBPath: dbPath})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}

	// Open one idle RPC socket and one live subscriber socket, leaving both open on client side.
	idleConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer idleConn.Close()

	subConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer subConn.Close()
	if _, err := subConn.Write([]byte("{\"method\":\"subscribe\"}\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	_ = subConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := subConn.Read(buf); err != nil || n == 0 {
		t.Fatalf("expected subscribe connected frame, got n=%d err=%v", n, err)
	}

	// Stop() + Wait() must complete promptly even with both client connections still open.
	done := make(chan struct{})
	go func() {
		srv.Stop()
		srv.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon Stop()+Wait() hung on open subscriber / idle client connections")
	}
}
