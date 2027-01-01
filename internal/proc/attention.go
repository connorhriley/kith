package proc

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
)

// Attention is where the user seems to be, as far as an agent waiting for them can tell.
type Attention int

const (
	Away    Attention = iota // not looking at the agent
	AtFleet                  // the agent's terminal is in front, but so may be Fleet's view in another tab
	AtAgent                  // looking at the agent's own window, or there is no way to know
)

// WhereIsUser compares the frontmost app with the one host runs in.
func WhereIsUser(host moduleapi.HostContext) Attention {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return whereIsUser(host, frontApp(ctx), func() bool { return fleetViewOpen(listProcesses(ctx)) })
}

func whereIsUser(host moduleapi.HostContext, front string, fleetOpen func() bool) Attention {
	switch {
	case front != "" && host.AppBundleID != "" && front != host.AppBundleID:
		return Away
	case host.TTY != "" && fleetOpen():
		return AtFleet
	}
	return AtAgent
}

// fleetViewOpen finds `kith fleet` running in a terminal.
func fleetViewOpen(rows []processRow) bool {
	for _, r := range rows {
		if filepath.Base(r.path) == "kith-fleet" && r.tty != "" && !strings.HasPrefix(r.tty, "?") {
			return true
		}
	}
	return false
}

// frontApp returns the bundle ID of the frontmost macOS app, or "" when unknown. It needs no permission.
func frontApp(ctx context.Context) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	front, err := exec.CommandContext(ctx, "/usr/bin/lsappinfo", "front").Output()
	if err != nil {
		return ""
	}
	out, err := exec.CommandContext(ctx, "/usr/bin/lsappinfo", "info", "-only", "bundleID", strings.TrimSpace(string(front))).Output()
	if err != nil {
		return ""
	}
	_, id, _ := strings.Cut(string(out), "=") // "CFBundleIdentifier"="com.apple.Terminal"
	return strings.Trim(strings.TrimSpace(id), `"`)
}
