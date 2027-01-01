package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/connorhriley/kith/internal/version"
)

// coreExecutable returns the `kith` binary to start kithd with. Sidecars such as kith-fleet also use
// this client, and their own `daemon` subcommand starts the sidecar, so they must never spawn themselves.
func coreExecutable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve kith executable: %w", err)
	}
	return resolveCoreBinary(self)
}

func resolveCoreBinary(self string) (string, error) {
	base := filepath.Base(self)
	if strings.HasSuffix(base, ".test") {
		return "", errors.New("kith daemon is not running (not auto-started from a test binary)")
	}
	if !strings.HasPrefix(base, "kith-fleet") {
		return self, nil
	}
	candidates := []string{strings.TrimSpace(os.Getenv("KITH_BINARY")), filepath.Join(filepath.Dir(self), "kith")}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(real), "kith"))
	}
	candidates = append(candidates, filepath.Join(version.StateDir(), "bin", "kith"))
	if p, err := exec.LookPath("kith"); err == nil {
		candidates = append(candidates, p)
	}
	for _, c := range candidates {
		if c == "" || strings.HasPrefix(filepath.Base(c), "kith-fleet") {
			continue
		}
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return c, nil
		}
	}
	return "", errors.New("kith daemon is not running and the kith binary was not found; run `kith status` to start it")
}
