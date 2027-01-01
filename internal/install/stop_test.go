package install

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/fleet"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/version"
)

// Fleet keeps calling Core, so stopping Core alone brings it straight back.
func TestUninstallStopsFleetAndCore(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "kun-") // Unix socket paths must stay short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("KITH_HOME", home)
	t.Setenv("KITH_STATE_DIR", filepath.Join(home, "st"))
	for _, name := range []string{"KITH_SOCKET", "KITH_FLEET_SOCKET", "KITH_MODULES_DIR"} {
		t.Setenv(name, "")
	}
	core, err := daemon.Start(context.Background(), daemon.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := fleet.StartService(context.Background(), fleet.Options{Discover: func() []moduleapi.DiscoveredAgent { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan string, 2)
	go func() { svc.Wait(); gone <- "fleet" }()
	go func() { core.Wait(); gone <- "core" }()

	if rep := Uninstall(false); !rep.OK {
		t.Fatalf("uninstall failed: %+v", rep)
	}
	for _, want := range []string{"fleet", "core"} {
		select {
		case got := <-gone:
			if got != want {
				t.Errorf("%s stopped first, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s is still running", want)
		}
	}
	for _, sock := range []string{version.SocketPath(), version.FleetSocketPath()} {
		if _, err := os.Stat(sock); err == nil {
			t.Errorf("%s is still there", sock)
		}
	}
	if rep := Uninstall(false); !rep.OK {
		t.Errorf("uninstalling again, with nothing running: %+v", rep)
	}
}
