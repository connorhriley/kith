package daemon

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDaemon answers ping normally and hands every other request to handle, counting them.
func fakeDaemon(t *testing.T, handle func(Request) Response) (*Client, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "kith-c-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var calls atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
					var req Request
					_ = json.Unmarshal(sc.Bytes(), &req)
					if req.Method == "ping" {
						_ = json.NewEncoder(conn).Encode((&Server{}).dispatch(req))
						continue
					}
					calls.Add(1)
					_ = json.NewEncoder(conn).Encode(handle(req))
				}
			}()
		}
	}()
	return NewClient(sock), &calls
}

func TestCallDoesNotRepeatRequestsTheDaemonRejected(t *testing.T) {
	c, calls := fakeDaemon(t, func(Request) Response { return Response{OK: false, Error: "nope"} })
	err := c.Call("commit", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("expected daemon error, got %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("rejected request sent %d times, want 1", n)
	}
}

func TestCallDoesNotRepeatTimedOutMutation(t *testing.T) {
	c, calls := fakeDaemon(t, func(Request) Response {
		time.Sleep(400 * time.Millisecond)
		return Response{OK: true}
	})
	if err := c.CallTimeout("integrate", 100*time.Millisecond, nil, nil); err == nil {
		t.Fatal("expected a timeout error")
	}
	time.Sleep(500 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("timed-out integrate sent %d times, want 1", n)
	}
	if err := c.CallTimeout("status", 100*time.Millisecond, nil, nil); err == nil {
		t.Fatal("expected a timeout error")
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("read-only status should be retried once; total calls %d, want 3", n)
	}
}

func TestSlowMethodsOutliveTheDefaultDeadline(t *testing.T) {
	for _, m := range []string{"commit", "integrate", "work.finish", "worktree.create"} {
		if got := timeoutFor(m); got < 30*time.Second {
			t.Errorf("%s deadline %s is too short for real Git work", m, got)
		}
	}
	if got := timeoutFor("hook.pre"); got != hookTimeout || got > defaultTimeout {
		t.Errorf("hook.pre deadline = %s, want %s (<= %s)", got, hookTimeout, defaultTimeout)
	}
}
