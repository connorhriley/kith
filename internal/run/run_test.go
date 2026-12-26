package run

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
)

func TestRunMutexSerializesTwoConcurrentCommands(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "kith-m-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "d.sock")

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := daemon.Start(ctx, daemon.Options{
		SocketPath: sock,
		LockPath:   filepath.Join(sockDir, "d.lock"),
		DBPath:     filepath.Join(t.TempDir(), "state.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		srv.Wait()
	}()

	repoDir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, string(out))
	}

	// Two concurrent commands sharing mutex "build" must serialize (>180ms total for two 100ms sleeps).
	t0 := time.Now()
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		i := i
		go func() {
			defer wg.Done()
			var out, errBuf bytes.Buffer
			code := RunMutex(MutexOptions{
				RepoDir:    repoDir,
				SessionID:  "worker-" + string(rune('a'+i)),
				MutexName:  "build",
				Command:    []string{"sh", "-c", "sleep 0.12 && echo ok"},
				SocketPath: sock,
				Stdout:     &out,
				Stderr:     &errBuf,
			})
			if code != 0 {
				t.Errorf("worker %d exited %d: %s", i, code, errBuf.String())
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(t0)
	if elapsed < 200*time.Millisecond {
		t.Fatalf("expected serialized mutex execution >=200ms, got %s", elapsed)
	}
}
