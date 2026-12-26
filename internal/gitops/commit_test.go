package gitops

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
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
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt", "b.txt")
	run("commit", "-m", "initial")
	return dir
}

func TestCommitScopedFilesLeavesSiblingWorkUntouched(t *testing.T) {
	dir := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b1-sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := CommitScopedFiles(CommitParams{
		RepoRoot: dir,
		Message:  "update a only",
		Files:    []string{"a.txt"},
	})
	if !res.OK {
		t.Fatalf("CommitScopedFiles failed: %s", res.Error)
	}
	if len(res.CommittedFiles) != 1 || res.CommittedFiles[0] != "a.txt" {
		t.Fatalf("CommittedFiles = %v, want [a.txt]", res.CommittedFiles)
	}

	// Verify a.txt is clean in git status while b.txt remains modified in working tree.
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	status := strings.TrimSpace(string(out))
	if status != "M b.txt" {
		t.Fatalf("git status = %q, want %q", status, "M b.txt")
	}

	// Verify commit changed only a.txt.
	show, err := exec.Command("git", "-C", dir, "show", "--name-only", "--format=", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(show)) != "a.txt" {
		t.Fatalf("HEAD changed files = %q, want a.txt", strings.TrimSpace(string(show)))
	}
}

func TestCheckSharedBashSafety(t *testing.T) {
	if safe, _ := CheckSharedBashSafety("git reset --hard HEAD~1", true, false, "s1"); safe {
		t.Fatal("expected git reset --hard to be blocked with active peers")
	}
	if safe, _ := CheckSharedBashSafety("git reset --hard HEAD~1", false, false, "s1"); !safe {
		t.Fatal("expected solo session git reset --hard to be allowed")
	}
	if safe, _ := CheckSharedBashSafety("git reset --hard HEAD~1", true, true, "s1"); !safe {
		t.Fatal("expected isolated worktree git reset --hard to be allowed")
	}
	if safe, _ := CheckSharedBashSafety("git status && go test ./...", true, false, "s1"); !safe {
		t.Fatal("expected read-only / test command to be allowed")
	}
}
