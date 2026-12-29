package gitops

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hgit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func hwrite(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hrepo(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	hgit(t, dir, "init", "-q", "-b", "main")
	hgit(t, dir, "config", "user.email", "test@example.com")
	hgit(t, dir, "config", "user.name", "Test")
	for _, f := range append(files, "base.txt") {
		hwrite(t, dir, f, "base\n")
	}
	hgit(t, dir, "add", ".")
	hgit(t, dir, "commit", "-qm", "base")
	return dir
}

func TestCommitNonASCIIPathLeavesIndexClean(t *testing.T) {
	dir := hrepo(t, "café.txt")
	hwrite(t, dir, "café.txt", "edit\n")
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"café.txt"}})
	if !res.OK {
		t.Fatal(res.Error)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("index out of step: %q", st)
	}
	if res.CommittedFiles[0] != "café.txt" {
		t.Fatalf("committed files: %q", res.CommittedFiles)
	}
}

func TestCommitBracketPathDoesNotSweepInOtherFiles(t *testing.T) {
	dir := hrepo(t, "app/[id]/page.tsx", "app/i/page.tsx")
	hwrite(t, dir, "app/[id]/page.tsx", "mine\n")
	hwrite(t, dir, "app/i/page.tsx", "theirs\n")
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"app/[id]/page.tsx"}})
	if !res.OK {
		t.Fatal(res.Error)
	}
	if len(res.CommittedFiles) != 1 {
		t.Fatalf("swept in another file: %q", res.CommittedFiles)
	}
}

func TestCommitRefusesDuringMerge(t *testing.T) {
	dir := hrepo(t)
	hgit(t, dir, "checkout", "-qb", "side")
	hwrite(t, dir, "side.txt", "s\n")
	hgit(t, dir, "add", ".")
	hgit(t, dir, "commit", "-qm", "side")
	hgit(t, dir, "checkout", "-q", "main")
	hgit(t, dir, "merge", "--no-ff", "--no-commit", "side")
	hwrite(t, dir, "base.txt", "edit\n")
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"base.txt"}})
	if res.OK {
		t.Fatal("committed in the middle of a merge")
	}
}

func TestCommitSymlinkItself(t *testing.T) {
	dir := hrepo(t, "target.txt")
	if err := os.Symlink("target.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"link"}})
	if !res.OK || res.CommittedFiles[0] != "link" {
		t.Fatalf("%+v", res)
	}
}

func TestCommitWaitsForBusyIndex(t *testing.T) {
	dir := hrepo(t)
	hwrite(t, dir, "base.txt", "edit\n")
	hwrite(t, dir, ".git/index.lock", "")
	time.AfterFunc(300*time.Millisecond, func() { _ = os.Remove(filepath.Join(dir, ".git", "index.lock")) })
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"base.txt"}})
	if !res.OK || res.Warning != "" {
		t.Fatalf("%+v", res)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("index out of step: %q", st)
	}
}

func TestCommitWarnsWhenIndexStaysLocked(t *testing.T) {
	defer func(d time.Duration) { indexLockWait = d }(indexLockWait)
	indexLockWait = 100 * time.Millisecond
	dir := hrepo(t)
	hwrite(t, dir, "base.txt", "edit\n")
	hwrite(t, dir, ".git/index.lock", "")
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"base.txt"}})
	if !res.OK || res.Warning == "" {
		t.Fatalf("stale index not reported: %+v", res)
	}
}

func TestCommitDeletedFileAndDirectory(t *testing.T) {
	dir := hrepo(t, "gone.txt", "old/a.txt", "old/b.txt")
	_ = os.Remove(filepath.Join(dir, "gone.txt"))
	_ = os.RemoveAll(filepath.Join(dir, "old"))
	res := CommitScopedFiles(CommitParams{RepoRoot: dir, Message: "m", Files: []string{"gone.txt", "old"}})
	if !res.OK || len(res.CommittedFiles) != 3 {
		t.Fatalf("%+v", res)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("index out of step: %q", st)
	}
}
