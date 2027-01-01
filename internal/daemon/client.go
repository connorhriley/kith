package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/version"
)

// Client speaks newline-delimited JSON-RPC to the local kithd Unix socket.
type Client struct {
	sockPath string
}

// NewClient constructs a daemon client for sockPath (or version.SocketPath() if empty).
func NewClient(sockPath string) *Client {
	if sockPath == "" {
		sockPath = version.SocketPath()
	}
	return &Client{sockPath: sockPath}
}

const (
	// defaultTimeout bounds in-memory RPCs.
	defaultTimeout = 4 * time.Second
	// hookTimeout keeps hot-path editor hooks bounded so a stalled daemon fails open promptly.
	hookTimeout = 1500 * time.Millisecond
	// pingTimeout bounds liveness probes so EnsureRunning does not multiply stalls.
	pingTimeout = 750 * time.Millisecond
	// gitTimeout bounds RPCs that run Git, a full checkout, or SQLite compaction.
	gitTimeout = 2 * time.Minute
)

// remoteError is a failure reported by a daemon that did receive the request.
type remoteError struct{ msg string }

func (e *remoteError) Error() string { return e.msg }

// errUnanswered marks a request that was sent but whose outcome is unknown.
var errUnanswered = errors.New("no answer from kith daemon")

// timeoutFor returns how long a client waits for method before giving up.
func timeoutFor(method string) time.Duration {
	switch method {
	case "hook.pre", "hook.post", "hook.stop", "hook.event":
		return hookTimeout
	case "commit", "integrate", "work.begin", "work.finish", "worktree.create", "worktree.remove", "audit", "gc":
		return gitTimeout
	}
	return defaultTimeout
}

// repeatable reports whether sending method twice has the same effect as sending it once.
func repeatable(method string) bool {
	switch method {
	case "commit", "integrate", "work.begin", "work.finish", "worktree.create", "worktree.remove", "handoff.write", "gc":
		return false
	}
	return true
}

// Call executes one RPC against kithd, auto-starting kithd if it is not yet running.
func (c *Client) Call(method string, params any, out any) error {
	return c.CallTimeout(method, timeoutFor(method), params, out)
}

// CallTimeout is Call with an explicit deadline. The request is sent again only when the daemon
// was unreachable, was too old to know the method, or the method is safe to repeat.
func (c *Client) CallTimeout(method string, timeout time.Duration, params any, out any) error {
	err := c.callOnce(method, timeout, params, out)
	if err == nil {
		return nil
	}
	if remote, ok := errors.AsType[*remoteError](err); ok {
		if !strings.HasPrefix(remote.msg, "unknown method: ") {
			return err
		}
	} else if errors.Is(err, errUnanswered) {
		if !repeatable(method) {
			return fmt.Errorf("%s may still be running, check `kith events` before trying again: %w", method, err)
		}
		// If a live daemon accepted our connection on a hook call and then stalled past the deadline,
		// fail open immediately instead of stacking another timeout + respawn attempt.
		if strings.HasPrefix(method, "hook.") && errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
	}
	if err := c.EnsureRunning(); err != nil {
		return err
	}
	return c.callOnce(method, timeout, params, out)
}

// Ping checks whether kithd is currently reachable without auto-starting it.
func (c *Client) Ping() (*PingResult, error) {
	var res PingResult
	if err := c.callOnce("ping", pingTimeout, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Stop asks a running kithd to exit and waits until it has. It never starts one.
func (c *Client) Stop() error {
	var ignored map[string]any
	if err := c.callOnce("shutdown", defaultTimeout, nil, &ignored); err != nil {
		if _, pingErr := c.Ping(); pingErr != nil {
			return nil // There was nothing to stop, or it stopped before answering.
		}
		return err
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if _, err := c.Ping(); err != nil {
			return nil
		}
	}
	return errors.New("kith daemon is still running")
}

// EnsureRunning guarantees a compatible kithd instance is listening on c.sockPath.
// If an older binary is running, it asks it to gracefully stop and spawns the current binary.
func (c *Client) EnsureRunning() error {
	if ping, err := c.Ping(); err == nil {
		if ping.DaemonProtocol == version.DaemonProtocol && ping.Version == version.Version {
			return nil
		}
		// Binary was upgraded: ask old daemon to drain and exit, then launch fresh one.
		var ignored map[string]any
		_ = c.callOnce("shutdown", defaultTimeout, nil, &ignored)
		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if _, err := c.Ping(); err != nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	exe, err := coreExecutable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "daemon", "--socket", c.sockPath)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn kith daemon: %w", err)
	}
	_ = cmd.Process.Release()

	wait := 10 * time.Millisecond
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := c.Ping(); err == nil {
			return nil
		}
		time.Sleep(wait)
		if wait < 80*time.Millisecond {
			wait *= 2
		}
	}
	return errors.New("timed out waiting for kith daemon to start")
}

func (c *Client) callOnce(method string, timeout time.Duration, params any, out any) error {
	conn, err := net.DialTimeout("unix", c.sockPath, defaultTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	return exchange(conn, method, params, out)
}

// ErrDisconnected means kithd wasn't there or went away before answering.
var ErrDisconnected = errors.New("kith daemon went away")

// Hold sends a request that kithd answers only when something happens, however long that takes. It doesn't
// start kithd, and it stops when ctx ends.
func (c *Client) Hold(ctx context.Context, method string, params any, out any) error {
	conn, err := net.DialTimeout("unix", c.sockPath, defaultTimeout)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDisconnected, err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	if err := exchange(conn, method, params, out); errors.Is(err, errUnanswered) {
		return fmt.Errorf("%w: %w", ErrDisconnected, err)
	} else {
		return err
	}
}

func exchange(conn net.Conn, method string, params any, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	reqBytes, err := json.Marshal(Request{Method: method, Params: rawParams})
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')
	if _, err := conn.Write(reqBytes); err != nil {
		return fmt.Errorf("%w: %w", errUnanswered, err)
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return fmt.Errorf("%w: %w", errUnanswered, err)
		}
		return fmt.Errorf("%w: connection closed", errUnanswered)
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return err
	}
	if !resp.OK {
		return &remoteError{resp.Error}
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return err
		}
	}
	return nil
}
