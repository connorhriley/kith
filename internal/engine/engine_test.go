package engine

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/gitops"
	"github.com/connorhriley/kith/internal/store"
)

func setupEngineAndRepo(t *testing.T) (*Engine, *store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	eng, err := New(st)
	if err != nil {
		t.Fatal(err)
	}

	repoDir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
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
	if err := os.MkdirAll(filepath.Join(repoDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "a.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "src", "b.ts"), []byte("export const b = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	return eng, st, repoDir
}

func TestHookLocksConflictsAndStopRelease(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	pid := os.Getpid()

	// Session 1 edits src/a.ts -> allowed and acquires lock.
	r1 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "sess-1", PID: pid,
		ToolName: "Edit", FilePath: filepath.Join(repoDir, "src/a.ts"),
	})
	if !r1.Allowed || r1.ExitCode != 0 {
		t.Fatalf("sess-1 pre edit denied: %+v", r1)
	}

	// Session 2 (even sharing the SAME PID, like Claude Desktop!) editing src/a.ts -> blocked!
	r2 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "sess-2", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if r2.Allowed || r2.ExitCode != 2 || !strings.Contains(r2.Message, "KITH LOCK GUARD") {
		t.Fatalf("expected sess-2 to be blocked on src/a.ts, got %+v", r2)
	}

	// Session 2 editing src/b.ts -> allowed!
	r2b := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "sess-2", PID: pid,
		ToolName: "Edit", FilePath: "src/b.ts",
	})
	if !r2b.Allowed {
		t.Fatalf("expected sess-2 to edit src/b.ts freely, got %+v", r2b)
	}

	// Session 1 stops its turn (no active task) -> ad-hoc lock released, session stays alive.
	eng.HandleStopHook(StopHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "sess-1", PID: pid})
	r2After := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "sess-2", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if !r2After.Allowed {
		t.Fatalf("expected sess-2 to acquire src/a.ts after sess-1 Stop, got %+v", r2After)
	}
}

func TestScopedSubagentIsolationAndInjectionSafety(t *testing.T) {
	// Ensure `s::x` unscoped never collides with session `s` + scope `x`.
	k1, eph1 := BuildSessionKey("claude", "s::x", "")
	k2, eph2 := BuildSessionKey("claude", "s", "x")
	if k1 == k2 {
		t.Fatalf("session key collision between unscoped %q and scoped %q", k1, k2)
	}
	if eph1 || !eph2 {
		t.Fatalf("ephemeral flags wrong: unscoped=%v scoped=%v", eph1, eph2)
	}

	eng, _, repoDir := setupEngineAndRepo(t)
	pid := os.Getpid()
	// Parent claims src/a.ts; scoped child is distinct and blocked on src/a.ts.
	pRes := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "parent-1", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if !pRes.Allowed {
		t.Fatalf("parent pre failed: %+v", pRes)
	}
	cRes := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "parent-1", Scope: "child-worker", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if cRes.Allowed || cRes.ExitCode != 2 {
		t.Fatalf("expected scoped child to conflict with parent lock, got %+v", cRes)
	}

	// Scoped child claims src/b.ts, then finishes via Stop -> retired immediately.
	cResB := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "parent-1", Scope: "child-worker", PID: pid,
		ToolName: "Edit", FilePath: "src/b.ts",
	})
	if !cResB.Allowed {
		t.Fatalf("child pre on b.ts failed: %+v", cResB)
	}
	eng.HandleStopHook(StopHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "parent-1", Scope: "child-worker", PID: pid,
	})
	ws, _ := eng.GetStatus(repoDir)
	if len(ws.Repos[0].Sessions) != 1 {
		t.Fatalf("expected ephemeral child to retire on Stop leaving only parent, got %d sessions", len(ws.Repos[0].Sessions))
	}
}

func TestHeadDriftOneShotNotice(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	pid := os.Getpid()
	// Session 1 touches src/a.ts at initial HEAD.
	eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s1", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	eng.HandleStopHook(StopHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "s1", PID: pid})

	// Another commit updates src/a.ts on HEAD.
	if err := os.WriteFile(filepath.Join(repoDir, "src/a.ts"), []byte("export const a = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cRes := gitops.CommitScopedFiles(gitops.CommitParams{
		RepoRoot: repoDir, Message: "peer change", Files: []string{"src/a.ts"},
	})
	if !cRes.OK {
		t.Fatalf("commit failed: %s", cRes.Error)
	}

	// Next PreToolUse by s1 gets the one-shot HEAD moved notice.
	r1 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s1", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if !strings.Contains(r1.Message, "HEAD moved") || !strings.Contains(r1.Message, "src/a.ts") {
		t.Fatalf("expected HEAD moved notice, got %q", r1.Message)
	}
	// Second PreToolUse on same HEAD does NOT repeat it.
	r2 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s1", PID: pid,
		ToolName: "Edit", FilePath: "src/a.ts",
	})
	if strings.Contains(r2.Message, "HEAD moved") {
		t.Fatalf("expected one-shot HEAD notice not to repeat, got %q", r2.Message)
	}
}

func Test15ConcurrentBuildersNoRaceOrDuplicateLockStorm(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	pid := os.Getpid()
	const builders = 15

	var wg sync.WaitGroup
	wg.Add(builders)
	for i := 0; i < builders; i++ {
		i := i
		go func() {
			defer wg.Done()
			file := fmt.Sprintf("src/worker_%d.ts", i)
			sess := fmt.Sprintf("builder-%d", i)
			for step := 0; step < 10; step++ {
				res := eng.HandlePreHook(PreHookRequest{
					RepoDir: repoDir, Client: "claude", SessionID: sess, PID: pid,
					ToolName: "Edit", FilePath: file,
				})
				if !res.Allowed {
					t.Errorf("builder %d unexpectedly denied on own file %s: %+v", i, file, res)
				}
				eng.HandlePostHook(PostHookRequest{
					RepoDir: repoDir, Client: "claude", SessionID: sess, PID: pid,
					ToolName: "Edit", FilePath: file,
				})
			}
		}()
	}
	wg.Wait()

	ws, err := eng.GetStatus(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws.Repos[0].Sessions) != builders {
		t.Fatalf("active sessions = %d, want %d", len(ws.Repos[0].Sessions), builders)
	}
	if len(ws.Repos[0].Locks) != builders {
		t.Fatalf("active locks = %d, want %d", len(ws.Repos[0].Locks), builders)
	}
	// Verify zero duplicate lock_acquired events: exactly 15 (1 per builder), not 150!
	events, err := eng.QueryEvents(repoDir, 0, "lock_acquired", 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != builders {
		t.Fatalf("lock_acquired events = %d, want %d (no redundant re-locking)", len(events), builders)
	}
}

func TestEnforcementModeAndForceReleaseLock(t *testing.T) {
	eng, st, repoDir := setupEngineAndRepo(t)
	pid := os.Getpid()
	fileA := filepath.Join(repoDir, "src", "a.ts")

	// Session 1 acquires lock on src/a.ts.
	r1 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s1", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if !r1.Allowed {
		t.Fatalf("expected s1 allowed, got %+v", r1)
	}

	// Default enforcement = block: Session 2 is blocked.
	r2 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s2", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if r2.Allowed || r2.ExitCode != 2 {
		t.Fatalf("expected s2 blocked under default enforcement, got %+v", r2)
	}

	// Switch global enforcement to warn: Session 2 is allowed with warning.
	if m, err := eng.SetEnforcementMode("warn"); err != nil || m != "warn" {
		t.Fatalf("SetEnforcementMode(warn) = %q, %v", m, err)
	}
	rWarn := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s2", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if !rWarn.Allowed || !strings.Contains(rWarn.Message, "KITH WARNING") {
		t.Fatalf("expected warn pass-through, got %+v", rWarn)
	}

	// Switch global enforcement to off: Session 2 passes through silently.
	if _, err := eng.SetEnforcementMode("off"); err != nil {
		t.Fatal(err)
	}
	rOff := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s2", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if !rOff.Allowed || rOff.Message != "" {
		t.Fatalf("expected silent off pass-through, got %+v", rOff)
	}

	// Reload fresh engine from same store: enforcement persists across restarts.
	eng2, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	if eng2.GetEnforcementMode() != "off" {
		t.Fatalf("rehydrated enforcement = %q, want off", eng2.GetEnforcementMode())
	}
	if _, err := eng.SetEnforcementMode("block"); err != nil {
		t.Fatal(err)
	}

	// Force-release single lock by ID without clearing Session 1.
	ws := eng.GetAllStatus(repoDir)
	if len(ws.Repos) != 1 || len(ws.Repos[0].Locks) != 1 {
		t.Fatalf("expected 1 repo with 1 lock, got %+v", ws)
	}
	if ws.Daemon == nil || ws.Daemon.PID <= 0 || ws.EnforcementMode != "block" {
		t.Fatalf("expected daemon info & enforcementMode in GetAllStatus, got %+v", ws)
	}
	lockID := ws.Repos[0].Locks[0].ID
	if !eng.ForceReleaseLock(repoDir, lockID) {
		t.Fatalf("ForceReleaseLock(%s) returned false", lockID)
	}
	r3 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "s2", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if !r3.Allowed {
		t.Fatalf("expected s2 allowed after force-unlock, got %+v", r3)
	}
}

func TestConflictBroadcastsAndGitStatusCacheDeduplicates(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	fileA := filepath.Join(repoDir, "src", "cache_test.ts")
	if err := os.WriteFile(fileA, []byte("export const x = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	pid := os.Getpid()
	r1 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "claude", SessionID: "owner", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if !r1.Allowed {
		t.Fatalf("expected owner allowed, got %+v", r1)
	}
	// Drain lock_acquired event.
	select {
	case <-sub:
	case <-time.After(time.Second):
		t.Fatal("expected lock_acquired broadcast")
	}

	r2 := eng.HandlePreHook(PreHookRequest{
		RepoDir: repoDir, Client: "cursor", SessionID: "peer", PID: pid, ToolName: "Edit", FilePath: fileA,
	})
	if r2.Allowed {
		t.Fatalf("expected peer blocked, got %+v", r2)
	}
	select {
	case ev := <-sub:
		if ev.Type != "lock_conflict" {
			t.Fatalf("expected lock_conflict event, got %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("expected immediate lock_conflict broadcast to UI subscribers")
	}

	// Cold GetAllStatus populates dirty files; warm call within TTL serves from cache in milliseconds.
	ws1 := eng.GetAllStatus(repoDir)
	if len(ws1.Repos) != 1 || ws1.Repos[0].DirtyCount < 1 {
		t.Fatalf("expected dirty file in cold GetAllStatus, got %+v", ws1.Repos)
	}
	t0 := time.Now()
	ws2 := eng.GetAllStatus(repoDir)
	if elapsed := time.Since(t0); elapsed > 100*time.Millisecond {
		t.Fatalf("cached GetAllStatus took %v, expected <100ms", elapsed)
	}
	if len(ws2.Repos) != 1 || ws2.Repos[0].DirtyCount != ws1.Repos[0].DirtyCount {
		t.Fatalf("cached GetAllStatus dirty count mismatch: %d vs %d", ws2.Repos[0].DirtyCount, ws1.Repos[0].DirtyCount)
	}
}

func TestTCPPortFreeDetectsIPv6AndWildcardListeners(t *testing.T) {
	cases := []struct {
		name    string
		network string
		addr    string
		ipv6    bool
	}{
		{name: "ipv4 loopback", network: "tcp4", addr: "127.0.0.1:0"},
		{name: "ipv4 wildcard", network: "tcp4", addr: "0.0.0.0:0"},
		{name: "ipv6 loopback", network: "tcp6", addr: "[::1]:0", ipv6: true},
		{name: "ipv6 wildcard", network: "tcp6", addr: "[::]:0", ipv6: true},
	}

	eng, _, repoDir := setupEngineAndRepo(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen(tc.network, tc.addr)
			if err != nil {
				if tc.ipv6 {
					t.Skipf("IPv6 listener %s unavailable: %v", tc.addr, err)
				}
				t.Fatalf("listen %s %s: %v", tc.network, tc.addr, err)
			}
			port := ln.Addr().(*net.TCPAddr).Port
			if isTCPPortFree(port) {
				_ = ln.Close()
				t.Fatalf("isTCPPortFree(%d) = true while %s listener is active", port, tc.addr)
			}
			res, err := eng.HandleResource(ResourceRequest{
				RepoDir:   repoDir,
				Action:    "acquire_port",
				Name:      "svc-" + tc.name,
				SessionID: "sess-port",
				BasePort:  port,
			})
			if err != nil || !res.OK || !res.Acquired {
				_ = ln.Close()
				t.Fatalf("acquire_port failed: res=%+v err=%v", res, err)
			}
			if res.Port == port {
				_ = ln.Close()
				t.Fatalf("acquire_port handed out occupied port %d (%s)", port, tc.addr)
			}
			_ = ln.Close()
		})
	}
}
