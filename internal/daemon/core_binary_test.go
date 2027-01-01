package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveCoreBinaryNeverReturnsSidecar(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KITH_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("PATH", dir)
	sidecar := filepath.Join(dir, "kith-fleet")
	t.Setenv("KITH_BINARY", sidecar)
	if err := os.WriteFile(sidecar, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCoreBinary(sidecar); err == nil {
		t.Fatalf("expected an error with no kith binary, got %q", got)
	}
	core := filepath.Join(dir, "kith")
	if err := os.WriteFile(core, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCoreBinary(sidecar); err != nil || got != core {
		t.Fatalf("got %q, %v; want %q", got, err, core)
	}
	if got, _ := resolveCoreBinary("/x/kith-darwin-arm64"); got != "/x/kith-darwin-arm64" {
		t.Fatalf("core release binary should start itself, got %q", got)
	}
}
