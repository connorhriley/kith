package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/connorhriley/kith/internal/repo"
)

func initRepoForWorktree(t *testing.T) *repo.Layout {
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
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "app.go")
	run("commit", "-m", "init")
	layout, err := repo.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}

func TestCreateEnvCarryoverRefuseDirtyAndRemove(t *testing.T) {
	t.Setenv("KITH_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	layout := initRepoForWorktree(t)

	// Regular .env.local should be carried over; symlink .env should be skipped.
	if err := os.WriteFile(filepath.Join(layout.CheckoutRoot, ".env.local"), []byte("API=ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("nope\n"), 0o600)
	_ = os.Symlink(secret, filepath.Join(layout.CheckoutRoot, ".env"))

	created, err := Create(layout, "agent-wt-1", "")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.Branch != "kith/agent-wt-1" {
		t.Fatalf("branch = %q, want kith/agent-wt-1", created.Branch)
	}
	if _, err := os.Stat(filepath.Join(created.Path, ".env.local")); err != nil {
		t.Fatalf("expected .env.local carryover: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(created.Path, ".env")); err == nil {
		t.Fatal("expected symlink .env NOT to be copied")
	}

	// Dirty worktree refuses non-forced removal.
	if err := os.WriteFile(filepath.Join(created.Path, "dirty.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Remove(layout, created.Path, created.Branch, false); err == nil {
		t.Fatal("expected dirty worktree removal without --force to fail")
	}
	_ = os.Remove(filepath.Join(created.Path, "dirty.txt"))
	_ = os.Remove(filepath.Join(created.Path, ".env.local"))

	// Clean worktree removes cleanly along with merged kith/* branch.
	if err := Remove(layout, created.Path, created.Branch, false); err != nil {
		t.Fatalf("clean Remove failed: %v", err)
	}
	entries, err := List(layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected only primary checkout after remove, got %d", len(entries))
	}
}

func TestWorktreeRejectsGitOptionInjection(t *testing.T) {
	t.Setenv("KITH_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	layout := initRepoForWorktree(t)

	for _, badRef := range []string{"--orphan", "--lock", "--detach", "-f", "--no-checkout"} {
		if _, err := Create(layout, "sess-bad", badRef); err == nil {
			t.Fatalf("expected Create to reject baseRef %q", badRef)
		}
	}
	for _, badPath := range []string{"--force", "-f", ""} {
		if err := Remove(layout, badPath, "", false); err == nil {
			t.Fatalf("expected Remove to reject wtPath %q", badPath)
		}
	}
}

func TestRemoveKeepsIgnoredWork(t *testing.T) {
	t.Setenv("KITH_STATE_DIR", t.TempDir())
	layout := initRepoForWorktree(t)
	put := func(root, rel, text string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(layout.CheckoutRoot, ".git/info/exclude", ".env\nnode_modules/\ncaches/\n*.sqlite\n*.log\n")
	put(layout.CheckoutRoot, ".env", "KEY=1\n")
	put(layout.CheckoutRoot, "caches/big", "x")
	put(layout.CheckoutRoot, ".worktreeinclude", "# caches\ncaches/\n")
	created, err := Create(layout, "ignored-work", "")
	if err != nil {
		t.Fatal(err)
	}
	put(created.Path, "node_modules/a/index.js", "x")
	put(created.Path, "debug.log", "x")
	if work, err := IgnoredWork(layout.CheckoutRoot, created.Path); err != nil || len(work) != 0 {
		t.Fatalf("carried and rebuilt files count as work: %q %v", work, err)
	}

	put(created.Path, ".env", "KEY=changed here\n")
	put(created.Path, "notes.sqlite", "data")
	err = Remove(layout, created.Path, created.Branch, false)
	if err == nil || !strings.Contains(err.Error(), ".env") || !strings.Contains(err.Error(), "notes.sqlite") {
		t.Fatalf("ignored work was not protected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(created.Path, "notes.sqlite")); err != nil {
		t.Fatal(err)
	}
	put(created.Path, ".env", "KEY=1\n")
	_ = os.Remove(filepath.Join(created.Path, "notes.sqlite"))
	if err := Remove(layout, created.Path, created.Branch, false); err != nil {
		t.Fatalf("a worktree with nothing to lose was kept: %v", err)
	}
}
