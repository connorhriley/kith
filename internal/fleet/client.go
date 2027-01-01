package fleet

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

	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/version"
)

// Client speaks to the local kith-fleet sidecar daemon over kith-fleet.sock.
type Client struct {
	sockPath string
}

// NewClient constructs a Fleet sidecar client.
func NewClient(sockPath string) *Client {
	if sockPath == "" {
		sockPath = version.FleetSocketPath()
	}
	return &Client{sockPath: sockPath}
}

// Call executes one action against kith-fleet.sock, auto-starting kith-fleet daemon if needed.
func (c *Client) Call(action string, payload map[string]any) (moduleapi.ActionResponse, error) {
	resp, err := c.callOnce(action, payload, 15*time.Second)
	if err == nil {
		return resp, nil
	}
	if err := c.EnsureRunning(); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	return c.callOnce(action, payload, 15*time.Second)
}

// CallTimeout executes an action with an explicit deadline (e.g. run.land with verification).
func (c *Client) CallTimeout(action string, payload map[string]any, timeout time.Duration) (moduleapi.ActionResponse, error) {
	if err := c.EnsureRunning(); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	return c.callOnce(action, payload, timeout)
}

// EnsureRunning guarantees kith-fleet daemon is listening on c.sockPath.
func (c *Client) EnsureRunning() error {
	if resp, err := c.callOnce("ping", nil, 750*time.Millisecond); err == nil && resp.OK {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve kith-fleet executable: %w", err)
	}
	cmd := exec.Command(exe, "daemon", "--fleet-socket", c.sockPath)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn kith-fleet daemon: %w", err)
	}
	_ = cmd.Process.Release()

	deadline := time.Now().Add(3 * time.Second)
	wait := 15 * time.Millisecond
	for time.Now().Before(deadline) {
		if resp, err := c.callOnce("ping", nil, 500*time.Millisecond); err == nil && resp.OK {
			return nil
		}
		time.Sleep(wait)
		if wait < 80*time.Millisecond {
			wait *= 2
		}
	}
	return errors.New("timed out waiting for kith-fleet daemon to start")
}

func (c *Client) callOnce(action string, payload map[string]any, timeout time.Duration) (moduleapi.ActionResponse, error) {
	conn, err := net.DialTimeout("unix", c.sockPath, 1500*time.Millisecond)
	if err != nil {
		return moduleapi.ActionResponse{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	wire, err := json.Marshal(moduleapi.ActionRequest{
		Module:  "fleet",
		Action:  action,
		Payload: payload,
	})
	if err != nil {
		return moduleapi.ActionResponse{}, err
	}
	wire = append(wire, '\n')
	if _, err := conn.Write(wire); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return moduleapi.ActionResponse{}, err
		}
		return moduleapi.ActionResponse{}, errors.New("kith-fleet closed connection")
	}
	var resp moduleapi.ActionResponse
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	return resp, nil
}
