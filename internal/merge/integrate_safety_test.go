package merge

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

func hread(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// hrepo has main checked out and a feature branch that adds or edits name.
func hrepo(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	hgit(t, dir, "init", "-q", "-b", "main")
	hgit(t, dir, "config", "user.email", "test@example.com")
	hgit(t, dir, "config", "user.name", "Test")
	hwrite(t, dir, "base.txt", "base\n")
	hgit(t, dir, "add", ".")
	hgit(t, dir, "commit", "-qm", "base")
	hgit(t, dir, "checkout", "-qb", "feature")
	hwrite(t, dir, name, "from feature\n")
	hgit(t, dir, "add", ".")
	hgit(t, dir, "commit", "-qm", "feature")
	hgit(t, dir, "checkout", "-q", "main")
	return dir
}

func TestIntegrateKeepsUntrackedFileInUntrackedDirectory(t *testing.T) {
	dir := hrepo(t, "notes/plan.txt")
	hwrite(t, dir, "notes/plan.txt", "my unsaved work\n")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"})
	if got := hread(t, dir, "notes/plan.txt"); got != "my unsaved work\n" {
		t.Fatalf("untracked file overwritten: %q (ok=%v)", got, res.OK)
	}
	if res.OK {
		t.Fatal("integration should refuse to overwrite an untracked file")
	}
}

func TestIntegrateKeepsIgnoredFile(t *testing.T) {
	dir := hrepo(t, "local.cfg")
	hwrite(t, dir, ".git/info/exclude", "local.cfg\n")
	hwrite(t, dir, "local.cfg", "my secrets\n")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"})
	if got := hread(t, dir, "local.cfg"); got != "my secrets\n" {
		t.Fatalf("ignored file overwritten: %q (ok=%v)", got, res.OK)
	}
}

func TestIntegrateUpdatesNonASCIIPaths(t *testing.T) {
	dir := hrepo(t, "café.txt")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"})
	if !res.OK {
		t.Fatalf("integrate: %s", res.Diagnostics)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("checkout left out of step with HEAD: %q", st)
	}
}

func TestIntegrateIntoBranchThatIsNotCheckedOut(t *testing.T) {
	for _, moved := range []bool{false, true} {
		dir := hrepo(t, "new.txt")
		hgit(t, dir, "branch", "release")
		if moved {
			hwrite(t, dir, "main-only.txt", "x\n")
			hgit(t, dir, "add", ".")
			hgit(t, dir, "commit", "-qm", "main only")
		}
		res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature", TargetBranch: "release"})
		if st := hgit(t, dir, "status", "--porcelain"); st != "" {
			t.Errorf("moved=%v: main checkout dirtied: %q", moved, st)
		}
		if !res.OK {
			t.Errorf("moved=%v: integrate: %s", moved, res.Diagnostics)
			continue
		}
		if files := hgit(t, dir, "ls-tree", "--name-only", "release"); strings.Contains(files, "main-only") {
			t.Errorf("moved=%v: main's commits leaked into release: %q", moved, files)
		}
	}
}

func TestIntegrateWaitsForIndexLockOrLeavesBranchAlone(t *testing.T) {
	dir := hrepo(t, "new.txt")
	before := hgit(t, dir, "rev-parse", "main")
	lock := filepath.Join(dir, ".git", "index.lock")
	hwrite(t, dir, ".git/index.lock", "")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"})
	if res.OK || hgit(t, dir, "rev-parse", "main") != before {
		t.Fatalf("main moved while its checkout was locked: %+v", res)
	}
	time.AfterFunc(300*time.Millisecond, func() { _ = os.Remove(lock) })
	if res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"}); !res.OK {
		t.Fatalf("did not wait for the lock: %s", res.Diagnostics)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("checkout dirty: %q", st)
	}
}

func TestIntegrateRefusesIfBranchSwitchedDuringVerify(t *testing.T) {
	dir := hrepo(t, "new.txt")
	hgit(t, dir, "branch", "other")
	before := hgit(t, dir, "rev-parse", "main")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature", VerifyCmd: "git -C '" + dir + "' checkout -q other"})
	if res.OK || hgit(t, dir, "rev-parse", "main") != before {
		t.Fatalf("merged into a checkout that had left main: %+v", res)
	}
}

func TestIntegrateKeepsUnrelatedLocalWork(t *testing.T) {
	dir := hrepo(t, "dir/new.txt")
	hwrite(t, dir, "base.txt", "dirty\n")
	hwrite(t, dir, "staged.txt", "staged\n")
	hgit(t, dir, "add", "staged.txt")
	hwrite(t, dir, "loose.txt", "loose\n")
	before := hgit(t, dir, "status", "--porcelain")
	res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"})
	if !res.OK {
		t.Fatal(res.Diagnostics)
	}
	if after := hgit(t, dir, "status", "--porcelain"); after != before {
		t.Fatalf("local work changed:\n%s\nwas:\n%s", after, before)
	}
}

func TestIntegrateHandlesDeletesAndRenames(t *testing.T) {
	dir := hrepo(t, "new.txt")
	hgit(t, dir, "checkout", "-q", "feature")
	hgit(t, dir, "mv", "base.txt", "moved [1].txt")
	hgit(t, dir, "commit", "-qm", "move")
	hgit(t, dir, "checkout", "-q", "main")
	if res := Integrate(Params{PrimaryRoot: dir, SourceBranch: "feature"}); !res.OK {
		t.Fatal(res.Diagnostics)
	}
	if st := hgit(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("checkout dirty: %q", st)
	}
}
