package audit

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/connorhriley/kith/internal/store"
)

func TestAuditTracksConflictsAndDistinctCrossBranchOverlaps(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	_ = os.WriteFile(filepath.Join(dir, "base.go"), []byte("package base\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "shared.go"), []byte("package shared\n"), 0o644)
	run("add", ".")
	run("commit", "-m", "base")

	// Branch 1 & Branch 2 both touch shared.go, neither touches base.go.
	run("checkout", "-b", "b1")
	_ = os.WriteFile(filepath.Join(dir, "shared.go"), []byte("package shared // b1\n"), 0o644)
	run("add", "shared.go")
	run("commit", "-m", "b1 edit")

	run("checkout", "main")
	run("checkout", "-b", "b2")
	_ = os.WriteFile(filepath.Join(dir, "shared.go"), []byte("package shared // b2\n"), 0o644)
	run("add", "shared.go")
	run("commit", "-m", "b2 edit")
	run("checkout", "main")

	events := []store.EventRecord{
		{EventType: "lock_conflict", Payload: map[string]any{"filePath": "shared.go"}},
		{EventType: "lock_conflict", Payload: map[string]any{"filePath": "shared.go"}},
	}

	rep, err := Run(dir, events, 14)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ConflictEvents != 2 || len(rep.TopConflictFiles) != 1 || rep.TopConflictFiles[0].File != "shared.go" {
		t.Fatalf("unexpected conflict summary: %+v", rep)
	}
	if len(rep.CrossBranchFiles) != 1 || rep.CrossBranchFiles[0].File != "shared.go" {
		t.Fatalf("expected only shared.go in crossBranchFiles (never base.go), got %+v", rep.CrossBranchFiles)
	}
}
