package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/repo"
)

// CommitParams configures a safe shared-checkout scoped commit.
type CommitParams struct {
	RepoRoot string
	Message  string
	Files    []string
}

// CommitResult reports the outcome of a scoped commit.
type CommitResult struct {
	OK             bool     `json:"ok"`
	CommitSHA      string   `json:"commitSha,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	CommittedFiles []string `json:"committedFiles,omitempty"`
	Error          string   `json:"error,omitempty"`
	Warning        string   `json:"warning,omitempty"`
}

// CommitScopedFiles commits ONLY the specified files using an isolated temporary
// GIT_INDEX_FILE + git commit-tree + compare-and-swap git update-ref, then resyncs
// only those committed paths in the shared .git/index so sibling work is untouched.
func CommitScopedFiles(p CommitParams) CommitResult {
	if strings.TrimSpace(p.Message) == "" {
		return CommitResult{OK: false, Error: "commit message is required"}
	}
	if len(p.Files) == 0 {
		return CommitResult{OK: false, Error: "no files to commit"}
	}
	layout, err := repo.Discover(p.RepoRoot)
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("not a git repository: %v", err)}
	}
	headSHA, branch, hasHead := repo.ReadHead(layout)
	if !hasHead || headSHA == "" {
		return CommitResult{OK: false, Error: "cannot scoped-commit on an unborn branch (no HEAD commit yet)"}
	}
	if branch == "" {
		return CommitResult{OK: false, Error: "cannot scoped-commit on detached HEAD"}
	}

	// A single-parent commit here would silently drop the branch being merged.
	if _, err := os.Stat(filepath.Join(layout.GitDir, "MERGE_HEAD")); err == nil {
		return CommitResult{OK: false, Error: "a merge is in progress in this checkout; finish it with git commit or cancel it with git merge --abort first"}
	}

	// Normalize and deduplicate file paths safely within the repo.
	seen := make(map[string]bool, len(p.Files))
	files := make([]string, 0, len(p.Files))
	for _, raw := range p.Files {
		rels, err := repo.CommitPaths(layout.CheckoutRoot, raw)
		if err != nil {
			return CommitResult{OK: false, Error: err.Error()}
		}
		for _, rel := range rels {
			if !seen[rel] {
				seen[rel] = true
				files = append(files, rel)
			}
		}
	}

	tmpDir, err := os.MkdirTemp("", "kith-commit-*")
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("create temp index dir: %v", err)}
	}
	defer os.RemoveAll(tmpDir)
	tmpIndex := filepath.Join(tmpDir, "index")
	env := append(os.Environ(), "GIT_INDEX_FILE="+tmpIndex)

	// 1. Seed temporary index from HEAD.
	if out, err := runGit(layout.CheckoutRoot, env, nil, "read-tree", headSHA); err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("git read-tree failed: %s", strings.TrimSpace(out))}
	}

	// 2. Stage only the requested files (handle additions, edits, and deletions).
	var existing, deleted []string
	for _, f := range files {
		abs := filepath.Join(layout.CheckoutRoot, filepath.FromSlash(f))
		if _, err := os.Lstat(abs); err == nil {
			existing = append(existing, f)
		} else if errors.Is(err, os.ErrNotExist) {
			deleted = append(deleted, f)
		} else {
			return CommitResult{OK: false, Error: fmt.Sprintf("stat %s: %v", f, err)}
		}
	}
	if len(existing) > 0 {
		args := append([]string{"--literal-pathspecs", "add", "--"}, existing...)
		if out, err := runGit(layout.CheckoutRoot, env, nil, args...); err != nil {
			return CommitResult{OK: false, Error: fmt.Sprintf("git add failed: %s", strings.TrimSpace(out))}
		}
	}
	if len(deleted) > 0 {
		args := append([]string{"--literal-pathspecs", "rm", "-r", "-q", "-f", "--cached", "--ignore-unmatch", "--"}, deleted...)
		if out, err := runGit(layout.CheckoutRoot, env, nil, args...); err != nil {
			return CommitResult{OK: false, Error: fmt.Sprintf("git rm failed: %s", strings.TrimSpace(out))}
		}
	}

	// 3. Verify at least one file actually differs from HEAD.
	diffOut, err := runGit(layout.CheckoutRoot, env, nil, "diff-index", "--cached", "--name-only", "-z", headSHA, "--")
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("git diff-index failed: %s", strings.TrimSpace(diffOut))}
	}
	changed := SplitNul(diffOut)
	if len(changed) == 0 {
		return CommitResult{OK: false, Error: "none of the specified files have changes relative to HEAD"}
	}

	// 4. Write tree + commit object.
	treeSHA, err := runGit(layout.CheckoutRoot, env, nil, "write-tree")
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("git write-tree failed: %s", strings.TrimSpace(treeSHA))}
	}
	treeSHA = strings.TrimSpace(treeSHA)

	commitSHA, err := runGit(layout.CheckoutRoot, nil, []byte(p.Message+"\n"), "commit-tree", treeSHA, "-p", headSHA)
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("git commit-tree failed: %s", strings.TrimSpace(commitSHA))}
	}
	commitSHA = strings.TrimSpace(commitSHA)

	// 5. Compare-and-swap branch ref update so concurrent commits cannot be overwritten.
	refName := "refs/heads/" + branch
	if out, err := runGit(layout.CheckoutRoot, nil, nil, "update-ref", "-m", "kith commit", refName, commitSHA, headSHA); err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("HEAD moved during commit (retry): %s", strings.TrimSpace(out))}
	}

	// 6. Resync only the committed files in the shared .git/index so git status stays clean for them
	// without disturbing unrelated staged work from sibling sessions.
	// A stale index would show these files as staged reversals, and the next plain git commit would undo them.
	warning := ""
	resetArgs := append([]string{"--literal-pathspecs", "reset", "-q", "HEAD", "--"}, changed...)
	if out, err := RetryIndexLock(func() (string, error) {
		return runGit(layout.CheckoutRoot, nil, nil, resetArgs...)
	}); err != nil {
		warning = fmt.Sprintf("committed, but the Git index could not be updated (%s). Run `git reset -q` before using git commit, or it will undo this commit", strings.TrimSpace(out))
	}

	return CommitResult{
		OK:             true,
		CommitSHA:      commitSHA,
		Branch:         branch,
		CommittedFiles: changed,
		Warning:        warning,
	}
}

// ChangedFilesBetween returns paths modified between oldSHA and newSHA (capped at limit).
func ChangedFilesBetween(repoRoot, oldSHA, newSHA string, limit int) []string {
	if oldSHA == "" || newSHA == "" || oldSHA == newSHA {
		return nil
	}
	files, _ := ChangedFilesBetweenContext(context.Background(), repoRoot, oldSHA, newSHA, limit)
	return files
}

// ChangedFilesBetweenContext is ChangedFilesBetween bounded by ctx. The error wraps ctx.Err()
// when Git was cut off, so callers can tell "nothing changed" from "ran out of time".
func ChangedFilesBetweenContext(ctx context.Context, repoRoot, oldSHA, newSHA string, limit int) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "--name-only", "-z", oldSHA+".."+newSHA)
	cmd.Dir = repoRoot
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	lines := SplitNul(string(out))
	if limit > 0 && len(lines) > limit {
		lines = lines[:limit]
	}
	return lines, nil
}

func runGit(dir string, env []string, stdin []byte, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	// Git prints warnings on stderr even when it succeeds; mixed into stdout they corrupt SHAs and paths.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stderr.String() + stdout.String(), err
	}
	return stdout.String(), nil
}

// indexLockWait bounds how long Kith waits for another Git process to let go of the index.
var indexLockWait = 3 * time.Second

// RetryIndexLock runs a Git step again while another process holds the index lock.
func RetryIndexLock(run func() (string, error)) (string, error) {
	deadline := time.Now().Add(indexLockWait)
	for {
		out, err := run()
		if err == nil || !strings.Contains(out, "index.lock") || time.Now().After(deadline) {
			return out, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// SplitNul splits the output of a Git command run with -z.
func SplitNul(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
