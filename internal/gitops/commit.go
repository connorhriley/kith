package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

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

	// Normalize and deduplicate file paths safely within the repo.
	seen := make(map[string]bool, len(p.Files))
	files := make([]string, 0, len(p.Files))
	for _, raw := range p.Files {
		rel, err := repo.NormalizeRelPath(layout.CheckoutRoot, raw)
		if err != nil {
			return CommitResult{OK: false, Error: err.Error()}
		}
		if !seen[rel] {
			seen[rel] = true
			files = append(files, rel)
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
		args := append([]string{"add", "--"}, existing...)
		if out, err := runGit(layout.CheckoutRoot, env, nil, args...); err != nil {
			return CommitResult{OK: false, Error: fmt.Sprintf("git add failed: %s", strings.TrimSpace(out))}
		}
	}
	if len(deleted) > 0 {
		args := append([]string{"update-index", "--force-remove", "--"}, deleted...)
		if out, err := runGit(layout.CheckoutRoot, env, nil, args...); err != nil {
			return CommitResult{OK: false, Error: fmt.Sprintf("git update-index remove failed: %s", strings.TrimSpace(out))}
		}
	}

	// 3. Verify at least one file actually differs from HEAD.
	diffOut, err := runGit(layout.CheckoutRoot, env, nil, "diff-index", "--cached", "--name-only", headSHA, "--")
	if err != nil {
		return CommitResult{OK: false, Error: fmt.Sprintf("git diff-index failed: %s", strings.TrimSpace(diffOut))}
	}
	changed := nonEmptyLines(diffOut)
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
	resetArgs := append([]string{"reset", "-q", "HEAD", "--"}, changed...)
	_, _ = runGit(layout.CheckoutRoot, nil, nil, resetArgs...)

	return CommitResult{
		OK:             true,
		CommitSHA:      commitSHA,
		Branch:         branch,
		CommittedFiles: changed,
	}
}

// ChangedFilesBetween returns paths modified between oldSHA and newSHA (capped at limit).
func ChangedFilesBetween(repoRoot, oldSHA, newSHA string, limit int) []string {
	if oldSHA == "" || newSHA == "" || oldSHA == newSHA {
		return nil
	}
	out, err := runGit(repoRoot, nil, nil, "diff", "--name-only", oldSHA+".."+newSHA)
	if err != nil {
		return nil
	}
	lines := nonEmptyLines(out)
	if limit > 0 && len(lines) > limit {
		return lines[:limit]
	}
	return lines
}

var (
	destructiveGitResetRe    = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\breset\s+--hard\b`)
	destructiveGitCleanRe    = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\bclean\s+-[a-z]*f`)
	destructiveGitCheckoutRe = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\b(?:checkout|restore)\b[^;&|\n]*(?:\s--\s|\s\.\s*$|\s\.\s*[;&|])`)
	destructiveGitRebaseRe   = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\b(?:rebase|stash\s+(?:drop|clear)|branch\s+-D)\b`)
	destructiveGitCommitRe   = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\bcommit\b`)
	destructiveGitAddAllRe   = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\badd\s+(?:-A|--all|\.)(?:\s|$|[;&|])`)
)

// CheckSharedBashSafety catches destructive git commands that would clobber sibling agents
// in a shared checkout. Returns (safe, reason).
func CheckSharedBashSafety(command string, hasPeers bool, inIsolatedWorktree bool, sessionID string) (bool, string) {
	if inIsolatedWorktree || !hasPeers {
		return true, ""
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return true, ""
	}
	switch {
	case destructiveGitResetRe.MatchString(cmd):
		return false, "git reset --hard is blocked in a shared checkout while sibling sessions are active."
	case destructiveGitCleanRe.MatchString(cmd):
		return false, "git clean -f is blocked in a shared checkout while sibling sessions are active."
	case destructiveGitCheckoutRe.MatchString(cmd):
		return false, "Destructive git checkout/restore is blocked in a shared checkout while sibling sessions are active."
	case destructiveGitRebaseRe.MatchString(cmd):
		return false, "git rebase / branch -D / stash drop is blocked in a shared checkout while sibling sessions are active."
	case destructiveGitAddAllRe.MatchString(cmd):
		return false, fmt.Sprintf("Staging the entire shared tree is blocked while sibling sessions are active. Commit only your files with: kith commit --session %s -m \"<message>\"", sessionID)
	case destructiveGitCommitRe.MatchString(cmd) && !strings.Contains(cmd, "GIT_INDEX_FILE="):
		return false, fmt.Sprintf("Direct git commit on the shared index risks sweeping in sibling edits. Use: kith commit --session %s -m \"<message>\"", sessionID)
	}
	return true, ""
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
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}
