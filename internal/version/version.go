package version

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	Version        = "0.6.0"
	DaemonProtocol = 1
)

// HomeDir resolves the effective user home directory, honoring KITH_HOME for isolated tests.
func HomeDir() string {
	if h := strings.TrimSpace(os.Getenv("KITH_HOME")); h != "" {
		return cleanPhysical(h)
	}
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" {
		return cleanPhysical(h)
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return os.TempDir()
	}
	return cleanPhysical(h)
}

// StateDir resolves the machine-local Kith state directory (never inside cloud-synced repos).
func StateDir() string {
	if d := strings.TrimSpace(os.Getenv("KITH_STATE_DIR")); d != "" {
		return cleanPhysical(d)
	}
	return filepath.Join(HomeDir(), ".local", "share", "kith")
}

// SocketPath returns the Unix domain socket path for kithd.
// On macOS, Unix socket paths are limited to 104 bytes; callers in long temp dirs can override via KITH_SOCKET.
func SocketPath() string {
	if s := strings.TrimSpace(os.Getenv("KITH_SOCKET")); s != "" {
		return s
	}
	return filepath.Join(StateDir(), "kithd.sock")
}

// DaemonLockPath returns the single-instance flock path for kithd.
func DaemonLockPath() string {
	return filepath.Join(StateDir(), "kithd.lock")
}

// DBPath returns the single durable SQLite database path owned by kithd.
func DBPath() string {
	return filepath.Join(StateDir(), "state.db")
}

// ModulesDir returns the directory holding opt-in/sidecar Kith module binaries (e.g. kith-fleet).
func ModulesDir() string {
	if d := strings.TrimSpace(os.Getenv("KITH_MODULES_DIR")); d != "" {
		return cleanPhysical(d)
	}
	return filepath.Join(StateDir(), "modules")
}

// FleetSocketPath returns the Unix socket path for the kith-fleet sidecar daemon.
func FleetSocketPath() string {
	if s := strings.TrimSpace(os.Getenv("KITH_FLEET_SOCKET")); s != "" {
		return s
	}
	return filepath.Join(StateDir(), "kith-fleet.sock")
}

// FleetDBPath returns the dedicated SQLite database path owned by kith-fleet.
func FleetDBPath() string {
	return filepath.Join(ModulesDir(), "fleet.db")
}

// FleetLogsDir returns the log directory for dispatched agent runs.
func FleetLogsDir() string {
	return filepath.Join(ModulesDir(), "fleet-logs")
}

func cleanPhysical(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}
