package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/version"
)

// Client speaks newline-delimited JSON-RPC to the local kithd Unix socket.
type Client struct {
	sockPath string
	timeout  time.Duration
}

// NewClient constructs a daemon client for sockPath (or version.SocketPath() if empty).
func NewClient(sockPath string) *Client {
	if sockPath == "" {
		sockPath = version.SocketPath()
	}
	return &Client{sockPath: sockPath, timeout: 4 * time.Second}
}

// Call executes one RPC against kithd, auto-starting kithd if it is not yet running.
func (c *Client) Call(method string, params any, out any) error {
	if err := c.callOnce(method, params, out); err == nil {
		return nil
	}
	if err := c.EnsureRunning(); err != nil {
		return err
	}
	return c.callOnce(method, params, out)
}

// Ping checks whether kithd is currently reachable without auto-starting it.
func (c *Client) Ping() (*PingResult, error) {
	var res PingResult
	if err := c.callOnce("ping", nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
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
		_ = c.callOnce("shutdown", nil, &ignored)
		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if _, err := c.Ping(); err != nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve kith executable: %w", err)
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

func (c *Client) callOnce(method string, params any, out any) error {
	conn, err := net.DialTimeout("unix", c.sockPath, c.timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(c.timeout))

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
		return err
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return err
		}
		return errors.New("daemon closed connection")
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return err
		}
	}
	return nil
}
