package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestServerSingleInstancePushSubscribeAndPersistence(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "kith-d-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	opts := Options{
		SocketPath: filepath.Join(sockDir, "d.sock"),
		LockPath:   filepath.Join(sockDir, "d.lock"),
		DBPath:     filepath.Join(t.TempDir(), "state.db"),
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Start(ctx, opts)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Second Start on same lock must fail cleanly.
	if _, err := Start(ctx, opts); err == nil {
		t.Fatal("expected second daemon on same lock to fail")
	}

	// Subscribe over raw Unix socket and verify push event arrives when a claim is made.
	subConn, err := net.DialTimeout("unix", opts.SocketPath, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer subConn.Close()
	_, _ = subConn.Write([]byte(`{"method":"subscribe"}` + "\n"))
	subSc := bufio.NewScanner(subConn)
	if !subSc.Scan() {
		t.Fatal("expected initial connected event on subscribe")
	}

	repoDir := t.TempDir()
	initCmd := exec.Command("git", "init", "-b", "main")
	initCmd.Dir = repoDir
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, string(out))
	}

	client := NewClient(opts.SocketPath)
	var claimRes engine.ClaimResponse
	if err := client.Call("claim", engine.ClaimRequest{
		RepoDir:   repoDir,
		SessionID: "sub-tester",
		Client:    "cli",
		PID:       os.Getpid(),
		Patterns:  []string{"src/main.go"},
		Reason:    "push test",
	}, &claimRes); err != nil || !claimRes.OK {
		t.Fatalf("claim failed: err=%v res=%+v", err, claimRes)
	}

	_ = subConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if !subSc.Scan() {
		t.Fatalf("expected push update event on subscribe socket: %v", subSc.Err())
	}
	var pushed engine.UpdateEvent
	if err := json.Unmarshal(subSc.Bytes(), &pushed); err != nil {
		t.Fatal(err)
	}
	if pushed.Type != "lock_acquired" {
		t.Fatalf("pushed event type = %q, want lock_acquired", pushed.Type)
	}

	// Gracefully stop daemon and restart on the same DB -> claim must survive restart!
	cancel()
	srv.Wait()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	srv2, err := Start(ctx2, opts)
	if err != nil {
		t.Fatalf("restart Start failed: %v", err)
	}
	defer func() {
		cancel2()
		srv2.Wait()
	}()

	var ws engine.WorkspaceStatus
	if err := client.Call("status", map[string]string{"targetDir": repoDir}, &ws); err != nil {
		t.Fatalf("status after restart failed: %v", err)
	}
	if len(ws.Repos) != 1 || len(ws.Repos[0].Locks) != 1 || ws.Repos[0].Locks[0].Pattern != "src/main.go" {
		t.Fatalf("expected claim to survive daemon restart, got %+v", ws)
	}
}

func TestBlockingPromptNeverStrandsTheClient(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "kith-d-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := Start(ctx, Options{SocketPath: dir + "/d.sock", LockPath: dir + "/d.lock", DBPath: dir + "/d.db"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); srv.Wait() })
	dc := NewClient(dir + "/d.sock")
	ask := engine.SessionAsk{SessionKey: "t", Client: "codex", Tool: "Bash", Blocking: true}
	hold := func() chan *engine.AskAnswer {
		ch := make(chan *engine.AskAnswer, 1)
		go func() {
			var ans *engine.AskAnswer
			_ = dc.Hold(ctx, "hook.ask", ask, &ans)
			ch <- ans
		}()
		return ch
	}
	released := func(ch chan *engine.AskAnswer, when string) {
		t.Helper()
		select {
		case ans := <-ch:
			if ans != nil {
				t.Errorf("%s: decided %+v", when, ans)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: still waiting", when)
		}
	}
	asks := func() []engine.SessionAsk { return srv.engine.SessionLive().Asks }

	released(hold(), "no Fleet to answer in")
	if _, err := srv.engine.RegisterModule(moduleapi.ModuleRegistration{Name: "fleet"}); err != nil {
		t.Fatal(err)
	}
	ch := hold()
	for end := time.Now().Add(3 * time.Second); len(asks()) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	var ignored map[string]any
	if err := dc.Call("session.defer", ask, &ignored); err != nil {
		t.Fatal(err)
	}
	released(ch, "the user went to Codex")
	if got := asks(); len(got) != 1 || !got[0].Deferred {
		t.Fatalf("Fleet should still say it is asking: %+v", got)
	}
	srv.engine.SettleAsks("t", "")
	if got := asks(); len(got) != 0 {
		t.Errorf("still asking after the turn: %+v", got)
	}
}
