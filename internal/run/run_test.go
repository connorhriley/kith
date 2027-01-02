package run

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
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
	for i := range 2 {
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

func TestRunMutexStopsRenewingAfterMaxHold(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "kith-mh-")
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

	var outBuf, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- RunMutex(MutexOptions{
			RepoDir:       repoDir,
			SessionID:     "hung-worker",
			MutexName:     "tests",
			Command:       []string{"sh", "-c", "sleep 1.6"},
			LeaseTTL:      1 * time.Second,
			MaxHold:       150 * time.Millisecond,
			renewInterval: 80 * time.Millisecond,
			SocketPath:    sock,
			Stdout:        &outBuf,
			Stderr:        &errBuf,
		})
	}()

	dc := daemon.NewClient(sock)
	acquired := false
	deadline := time.Now().Add(2200 * time.Millisecond)
	time.Sleep(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		var res engine.ResourceResponse
		if err := dc.Call("resource", engine.ResourceRequest{
			RepoDir:    repoDir,
			SessionID:  "peer-worker",
			Action:     "acquire_mutex",
			Name:       "tests",
			Exclusive:  true,
			TTLSeconds: 5,
		}, &res); err == nil && res.OK && res.Acquired {
			acquired = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Peer must acquire after TTL lapses even while hung-worker is still running.
	select {
	case code := <-done:
		t.Fatalf("expected peer to acquire before hung-worker exited (exit=%d stderr=%s)", code, errBuf.String())
	default:
	}
	if !acquired {
		t.Fatalf("peer did not acquire mutex after max-hold + TTL; stderr=%s", errBuf.String())
	}

	code := <-done
	if code != 0 {
		t.Fatalf("hung-worker exited %d; stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "max hold limit") {
		t.Fatalf("expected max-hold warning on stderr, got %q", errBuf.String())
	}
}

func TestRunMutexGivesTheCommandTheRealStderr(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "kith-se-")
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
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	// The sleep outlives the command. Through a pipe, RunMutex would wait for it.
	start := time.Now()
	code := RunMutex(MutexOptions{
		RepoDir:    repoDir,
		SessionID:  "worker",
		MutexName:  "tests",
		Command:    []string{"sh", "-c", "sleep 8 & echo done >&2"},
		SocketPath: sock,
		Stdout:     out,
		Stderr:     out,
	})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("waited %s for a background process, so stderr went through a pipe", elapsed)
	}
}
