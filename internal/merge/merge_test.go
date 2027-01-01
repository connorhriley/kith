package merge

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initMergeRepo(t *testing.T) string {
	t.Helper()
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
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("base-a\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("base-b\n"), 0o644)
	run("add", ".")
	run("commit", "-m", "initial")

	// Create feature branch modifying a.txt only.
	run("checkout", "-b", "kith/feat-a")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("feat-a\n"), 0o644)
	run("add", "a.txt")
	run("commit", "-m", "feat a")
	run("checkout", "main")
	return dir
}

func TestIntegratePreservesUnrelatedLocalEditsAndHonorsVerify(t *testing.T) {
	dir := initMergeRepo(t)

	// Unrelated local edit on b.txt in primary checkout must NOT block integrating kith/feat-a (which changes a.txt).
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("local-wip-b\n"), 0o644)

	// Failing verification must abort cleanly without moving main or touching a.txt/b.txt.
	failRes := Integrate(Params{
		PrimaryRoot:  dir,
		SourceBranch: "kith/feat-a",
		VerifyCmd:    "exit 1",
	})
	if failRes.OK || failRes.Status != "failed" || !strings.Contains(failRes.Diagnostics, "verification failed") {
		t.Fatalf("expected verification failure, got %+v", failRes)
	}
	rawA, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(rawA) != "base-a\n" {
		t.Fatalf("failed verification mutated a.txt: %q", string(rawA))
	}

	// Passing verification promotes kith/feat-a into main while keeping local-wip-b intact!
	okRes := Integrate(Params{
		PrimaryRoot:  dir,
		SourceBranch: "kith/feat-a",
		VerifyCmd:    "test -f a.txt",
	})
	if !okRes.OK || okRes.Status != "merged" || okRes.ResultCommit == "" {
		t.Fatalf("expected clean verified merge, got %+v", okRes)
	}
	rawA, _ = os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(rawA) != "feat-a\n" {
		t.Fatalf("a.txt = %q, want feat-a", string(rawA))
	}
	rawB, _ := os.ReadFile(filepath.Join(dir, "b.txt"))
	if string(rawB) != "local-wip-b\n" {
		t.Fatalf("unrelated b.txt was clobbered: %q", string(rawB))
	}
}

func TestIntegrateBlocksOverlappingLocalDirtyFile(t *testing.T) {
	dir := initMergeRepo(t)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("local-conflict-a\n"), 0o644)

	res := Integrate(Params{
		PrimaryRoot:  dir,
		SourceBranch: "kith/feat-a",
	})
	if res.OK || !strings.Contains(res.Diagnostics, "overlapping integration files") {
		t.Fatalf("expected dirty overlap rejection, got %+v", res)
	}
}

func TestRunVerifyDoesNotHangOnDetachedBackgroundChild(t *testing.T) {
	dir := t.TempDir()
	// Background sleep inherits stdout/stderr; runVerify must return immediately when sh exits.
	out, err := runVerify(dir, "(sleep 30 &) ; echo verify-ok", 5*1e9)
	if err != nil {
		t.Fatalf("runVerify failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "verify-ok") {
		t.Fatalf("expected verify-ok in output, got %q", out)
	}
}
