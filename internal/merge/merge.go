package merge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/gitops"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/worktree"
)

// Params configures a staged, verified integration of SourceBranch into the primary checkout.
type Params struct {
	PrimaryRoot   string
	SourceBranch  string
	TargetBranch  string
	VerifyCmd     string
	VerifyTimeout time.Duration
	SessionID     string
	// Strategy selects how SourceBranch lands on TargetBranch: "merge" (default --no-ff),
	// "squash" (single clean linear commit), or "rebase" (fast-forward rebased commits).
	Strategy string
	// CommitMessage overrides the squash/merge commit message when non-empty.
	CommitMessage string
	// DryRun runs the merge + dirty-overlap + verify checks in staging without promoting target ref.
	DryRun bool
	// PromoteLock, when set, is acquired ONLY during the short final ref/checkout promotion
	// step so long verification commands in the disposable worktree never stall concurrent commits.
	PromoteLock *sync.Mutex
}

// Result summarizes the verified integration outcome.
type Result struct {
	OK           bool     `json:"ok"`
	Status       string   `json:"status"` // merged | dry_run_ok | failed
	Strategy     string   `json:"strategy,omitempty"`
	SourceBranch string   `json:"sourceBranch"`
	TargetBranch string   `json:"targetBranch"`
	ResultCommit string   `json:"resultCommit,omitempty"`
	ChangedFiles []string `json:"changedFiles,omitempty"`
	CleanedUp    bool     `json:"cleanedUp,omitempty"`
	Diagnostics  string   `json:"diagnostics,omitempty"`
}

// Integrate performs a non-destructive staged merge in a temporary detached worktree,
// checks for dirty overlaps on the target checkout, runs optional verification, and
// promotes the merged commit via compare-and-swap ref update without clobbering unrelated local edits.
func Integrate(p Params) Result {
	res := Result{
		SourceBranch: strings.TrimSpace(p.SourceBranch),
		TargetBranch: strings.TrimSpace(p.TargetBranch),
		Status:       "failed",
	}
	layout, err := repo.Discover(p.PrimaryRoot)
	if err != nil {
		res.Diagnostics = fmt.Sprintf("invalid repository: %v", err)
		return res
	}
	targetHead, headBranch, ok := repo.ReadHead(layout)
	if !ok || targetHead == "" {
		res.Diagnostics = "target checkout has no HEAD commit"
		return res
	}
	if res.TargetBranch == "" {
		res.TargetBranch = headBranch
	}
	if res.TargetBranch == "" {
		res.Diagnostics = "target checkout is on a detached HEAD; specify target branch"
		return res
	}
	if res.SourceBranch == "" {
		res.Diagnostics = "source branch is required"
		return res
	}

	// checkout is the worktree that has the target branch checked out, or "" when none does. Only
	// that worktree's files may change.
	checkout := layout.CheckoutRoot
	if res.TargetBranch != headBranch {
		sha, err := gitOut(layout.CheckoutRoot, "rev-parse", "--verify", "refs/heads/"+res.TargetBranch)
		if err != nil {
			res.Diagnostics = fmt.Sprintf("target branch %q not found", res.TargetBranch)
			return res
		}
		targetHead = strings.TrimSpace(sha)
		trees, err := worktree.List(layout)
		if err != nil {
			res.Diagnostics = fmt.Sprintf("could not list worktrees: %v", err)
			return res
		}
		checkout = ""
		for _, t := range trees {
			if t.Branch == res.TargetBranch {
				checkout = t.Path
				break
			}
		}
	}

	timeout := p.VerifyTimeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}

	// Main-mode self verification (source == target): run verification directly without merging.
	if res.SourceBranch == res.TargetBranch && checkout != "" {
		if strings.TrimSpace(p.VerifyCmd) != "" {
			if out, err := runVerify(checkout, p.VerifyCmd, timeout); err != nil {
				res.Diagnostics = fmt.Sprintf("verification failed (%s): %s", p.VerifyCmd, trimDiag(out))
				return res
			}
		}
		res.OK = true
		res.Status = "merged"
		res.ResultCommit = targetHead
		return res
	}

	// Resolve source branch commit.
	sourceSHA, err := gitOut(layout.CheckoutRoot, "rev-parse", "--verify", "refs/heads/"+res.SourceBranch)
	if err != nil {
		res.Diagnostics = fmt.Sprintf("source branch %q not found", res.SourceBranch)
		return res
	}
	sourceSHA = strings.TrimSpace(sourceSHA)

	// Stage merge in a disposable detached worktree so the primary checkout is never dirtied on failure.
	stageDir, err := os.MkdirTemp("", "kith-merge-*")
	if err != nil {
		res.Diagnostics = fmt.Sprintf("create staging dir: %v", err)
		return res
	}
	defer func() {
		_, _ = gitOut(layout.CheckoutRoot, "worktree", "remove", "--force", stageDir)
		_ = os.RemoveAll(stageDir)
	}()

	strategy := strings.ToLower(strings.TrimSpace(p.Strategy))
	if strategy == "" {
		strategy = "merge"
	}
	if strategy != "merge" && strategy != "squash" && strategy != "rebase" {
		res.Diagnostics = fmt.Sprintf("invalid integrate strategy %q (expected merge, squash, or rebase)", p.Strategy)
		return res
	}
	res.Strategy = strategy

	if out, err := gitOut(layout.CheckoutRoot, "worktree", "add", "--detach", stageDir, targetHead); err != nil {
		res.Diagnostics = fmt.Sprintf("create staging worktree failed: %s", trimDiag(out))
		return res
	}

	commitMsg := strings.TrimSpace(p.CommitMessage)
	switch strategy {
	case "squash":
		if commitMsg == "" {
			commitMsg = fmt.Sprintf("Squash '%s' into %s", res.SourceBranch, res.TargetBranch)
		}
		if out, err := gitOut(stageDir, "merge", "--squash", sourceSHA); err != nil {
			res.Diagnostics = fmt.Sprintf("squash conflict integrating %s into %s: %s", res.SourceBranch, res.TargetBranch, trimDiag(out))
			return res
		}
		if out, err := gitOut(stageDir, "commit", "--no-verify", "-m", commitMsg); err != nil {
			res.Diagnostics = fmt.Sprintf("squash commit failed (branch may have no diff vs %s): %s", res.TargetBranch, trimDiag(out))
			return res
		}
	case "rebase":
		// Checkout sourceSHA detached, rebase onto targetHead, then verify the linear result.
		if out, err := gitOut(stageDir, "checkout", "--detach", sourceSHA); err != nil {
			res.Diagnostics = fmt.Sprintf("checkout source for rebase failed: %s", trimDiag(out))
			return res
		}
		if out, err := gitOut(stageDir, "rebase", targetHead); err != nil {
			_, _ = gitOut(stageDir, "rebase", "--abort")
			res.Diagnostics = fmt.Sprintf("rebase conflict integrating %s onto %s: %s", res.SourceBranch, res.TargetBranch, trimDiag(out))
			return res
		}
	default:
		if commitMsg == "" {
			commitMsg = fmt.Sprintf("Merge branch '%s' into %s", res.SourceBranch, res.TargetBranch)
		}
		if out, err := gitOut(stageDir, "merge", "--no-ff", "--no-verify", "-m", commitMsg, sourceSHA); err != nil {
			res.Diagnostics = fmt.Sprintf("merge conflict integrating %s into %s: %s", res.SourceBranch, res.TargetBranch, trimDiag(out))
			return res
		}
	}

	mergedSHA, err := gitOut(stageDir, "rev-parse", "HEAD")
	if err != nil {
		res.Diagnostics = "could not read merged HEAD"
		return res
	}
	mergedSHA = strings.TrimSpace(mergedSHA)

	changedOut, err := gitOut(stageDir, "diff", "--name-only", "-z", "--no-renames", targetHead+".."+mergedSHA)
	if err != nil {
		res.Diagnostics = fmt.Sprintf("could not compute changed files: %v", err)
		return res
	}
	changed := gitops.SplitNul(changedOut)
	res.ChangedFiles = changed

	// Refuse ONLY if the target checkout has local work in the files this merge touches.
	if why := localWorkInTheWay(checkout, targetHead, mergedSHA, changed); why != "" {
		res.Diagnostics = why
		return res
	}

	// Run optional verification command inside the merged staging tree.
	if strings.TrimSpace(p.VerifyCmd) != "" {
		if out, err := runVerify(stageDir, p.VerifyCmd, timeout); err != nil {
			res.Diagnostics = fmt.Sprintf("verification failed (%s): %s", p.VerifyCmd, trimDiag(out))
			return res
		}
	}

	if p.DryRun {
		res.OK = true
		res.Status = "dry_run_ok"
		res.ResultCommit = mergedSHA
		return res
	}

	// Serialize only the brief promotion critical section against concurrent scoped commits.
	if p.PromoteLock != nil {
		p.PromoteLock.Lock()
		defer p.PromoteLock.Unlock()
	}

	// Look again: files or the checked-out branch may have changed while verification ran.
	if why := localWorkInTheWay(checkout, targetHead, mergedSHA, changed); why != "" {
		res.Diagnostics = why + " (changed during verification; retry integration)"
		return res
	}
	if checkout != "" {
		now, err := gitOut(checkout, "symbolic-ref", "--short", "-q", "HEAD")
		if err != nil || strings.TrimSpace(now) != res.TargetBranch {
			res.Diagnostics = fmt.Sprintf("checkout %s left branch %s during verification; retry integration", checkout, res.TargetBranch)
			return res
		}
	}

	// Compare-and-swap promote refs/heads/<targetBranch> from targetHead -> mergedSHA.
	ref := "refs/heads/" + res.TargetBranch
	if out, err := gitOut(layout.CheckoutRoot, "update-ref", "-m", "kith integrate "+res.SourceBranch, ref, mergedSHA, targetHead); err != nil {
		res.Diagnostics = fmt.Sprintf("target branch moved during verification (retry): %s", trimDiag(out))
		return res
	}

	// Bring the checkout along the way a fast-forward does. Git refuses, before touching any file,
	// if that would overwrite local work, and leaves unrelated staged and dirty files alone.
	if checkout != "" {
		if out, err := updateCheckout(checkout, targetHead, mergedSHA, false); err != nil {
			if back, undoErr := gitOut(layout.CheckoutRoot, "update-ref", "-m", "kith integrate rollback", ref, targetHead, mergedSHA); undoErr != nil {
				res.Diagnostics = fmt.Sprintf("%s moved to %s but its checkout could not be updated (%s) and the move could not be undone (%s)", res.TargetBranch, mergedSHA, trimDiag(out), trimDiag(back))
				return res
			}
			res.Diagnostics = fmt.Sprintf("could not update the %s checkout, so nothing was merged: %s", res.TargetBranch, trimDiag(out))
			return res
		}
	}

	res.OK = true
	res.Status = "merged"
	res.ResultCommit = mergedSHA
	return res
}

func runVerify(dir, command string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Write stdout/stderr to an unlinked temp file rather than a Go pipe buffer:
	// if a verify command spawns a detached background daemon that inherits FDs,
	// cmd.Wait() returns as soon as the shell exits instead of hanging until timeout.
	outFile, err := os.CreateTemp("", "kith-verify-*.log")
	if err != nil {
		return err.Error(), err
	}
	outPath := outFile.Name()
	defer func() {
		_ = outFile.Close()
		_ = os.Remove(outPath)
	}()

	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = outFile
	cmd.Stderr = outFile

	if err := cmd.Start(); err != nil {
		return err.Error(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	readOut := func() string {
		raw, _ := os.ReadFile(outPath)
		return string(raw)
	}

	select {
	case err := <-done:
		// Terminate any stray grandchildren left in the verify process group.
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return readOut(), err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			time.Sleep(250 * time.Millisecond)
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return readOut() + "\n(timed out)", errors.New("verification timed out")
	}
}

// localWorkInTheWay explains why moving checkout to the merged commit would lose local work, or
// returns "" when it is safe. When Git can't say, it is not safe.
func localWorkInTheWay(checkout, from, to string, changed []string) string {
	if checkout == "" || len(changed) == 0 {
		return ""
	}
	dirty, err := dirtyPaths(checkout)
	if err != nil {
		return fmt.Sprintf("could not check the target checkout for local changes: %v", err)
	}
	added, err := gitOut(checkout, "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", from+".."+to)
	if err != nil {
		return fmt.Sprintf("could not list files added by the merge: %s", trimDiag(added))
	}
	// Status hides ignored files such as .env, and Git would overwrite them without asking.
	for _, f := range gitops.SplitNul(added) {
		if fi, err := os.Lstat(filepath.Join(checkout, filepath.FromSlash(f))); err == nil && !fi.IsDir() {
			dirty[f] = true
		}
	}
	var overlap []string
	for _, f := range changed {
		if dirty[f] {
			overlap = append(overlap, f)
		}
	}
	if len(overlap) > 0 {
		return fmt.Sprintf("target checkout has local changes overlapping integration files: %s", strings.Join(overlap, ", "))
	}
	if out, err := updateCheckout(checkout, from, to, true); err != nil {
		return fmt.Sprintf("target checkout cannot take this merge: %s", trimDiag(out))
	}
	return ""
}

// updateCheckout moves the index and files of a checkout between two commits.
func updateCheckout(checkout, from, to string, dryRun bool) (string, error) {
	args := []string{"read-tree", "-m", "-u"}
	if dryRun {
		args = append(args, "-n")
	}
	args = append(args, from, to)
	return gitops.RetryIndexLock(func() (string, error) {
		// Refresh first, or files whose timestamps alone changed look modified.
		_, _ = gitOut(checkout, "update-index", "-q", "--refresh")
		return gitOut(checkout, args...)
	})
}

func dirtyPaths(repoRoot string) (map[string]bool, error) {
	out, err := gitOut(repoRoot, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("git status: %s", trimDiag(out))
	}
	dirty := make(map[string]bool)
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if len(rec) < 4 {
			continue
		}
		status := rec[:2]
		file := filepath.ToSlash(rec[3:])
		dirty[file] = true
		if strings.ContainsAny(status, "RC") && i+1 < len(parts) {
			i++
			dirty[filepath.ToSlash(parts[i])] = true
		}
	}
	return dirty, nil
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
	)
	// Keep warnings on stderr out of values read from stdout.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stderr.String() + stdout.String(), err
	}
	return stdout.String(), nil
}

func trimDiag(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:397] + "..."
	}
	return s
}
