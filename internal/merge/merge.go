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
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/repo"
)

// Params configures a staged, verified integration of SourceBranch into the primary checkout.
type Params struct {
	PrimaryRoot  string
	SourceBranch string
	TargetBranch string
	VerifyCmd    string
	VerifyTimeout time.Duration
	SessionID    string
}

// Result summarizes the verified integration outcome.
type Result struct {
	OK           bool     `json:"ok"`
	Status       string   `json:"status"` // merged | failed
	SourceBranch string   `json:"sourceBranch"`
	TargetBranch string   `json:"targetBranch"`
	ResultCommit string   `json:"resultCommit,omitempty"`
	ChangedFiles []string `json:"changedFiles,omitempty"`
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

	timeout := p.VerifyTimeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}

	// Main-mode self verification (source == target): run verification directly without merging.
	if res.SourceBranch == res.TargetBranch {
		if strings.TrimSpace(p.VerifyCmd) != "" {
			if out, err := runVerify(layout.CheckoutRoot, p.VerifyCmd, timeout); err != nil {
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

	if out, err := gitOut(layout.CheckoutRoot, "worktree", "add", "--detach", stageDir, targetHead); err != nil {
		res.Diagnostics = fmt.Sprintf("create staging worktree failed: %s", trimDiag(out))
		return res
	}

	mergeMsg := fmt.Sprintf("Merge branch '%s' into %s", res.SourceBranch, res.TargetBranch)
	if out, err := gitOut(stageDir, "merge", "--no-ff", "-m", mergeMsg, sourceSHA); err != nil {
		res.Diagnostics = fmt.Sprintf("merge conflict integrating %s into %s: %s", res.SourceBranch, res.TargetBranch, trimDiag(out))
		return res
	}

	mergedSHA, err := gitOut(stageDir, "rev-parse", "HEAD")
	if err != nil {
		res.Diagnostics = "could not read merged HEAD"
		return res
	}
	mergedSHA = strings.TrimSpace(mergedSHA)

	changedOut, err := gitOut(stageDir, "diff", "--name-only", targetHead+".."+mergedSHA)
	if err != nil {
		res.Diagnostics = fmt.Sprintf("could not compute changed files: %v", err)
		return res
	}
	changed := nonEmptyLines(changedOut)
	res.ChangedFiles = changed

	// Refuse ONLY if primary checkout has local dirty changes overlapping the files this merge touches.
	dirtySet := dirtyPaths(layout.CheckoutRoot)
	var overlap []string
	for _, f := range changed {
		if dirtySet[f] {
			overlap = append(overlap, f)
		}
	}
	if len(overlap) > 0 {
		res.Diagnostics = fmt.Sprintf("target checkout has local changes overlapping integration files: %s", strings.Join(overlap, ", "))
		return res
	}

	// Run optional verification command inside the merged staging tree.
	if strings.TrimSpace(p.VerifyCmd) != "" {
		if out, err := runVerify(stageDir, p.VerifyCmd, timeout); err != nil {
			res.Diagnostics = fmt.Sprintf("verification failed (%s): %s", p.VerifyCmd, trimDiag(out))
			return res
		}
	}

	// Re-check dirty overlaps right before promoting in case a local edit happened during verification.
	dirtyAfter := dirtyPaths(layout.CheckoutRoot)
	for _, f := range changed {
		if dirtyAfter[f] {
			res.Diagnostics = fmt.Sprintf("target checkout file %q changed during verification; retry integration", f)
			return res
		}
	}

	// Compare-and-swap promote refs/heads/<targetBranch> from targetHead -> mergedSHA.
	ref := "refs/heads/" + res.TargetBranch
	if out, err := gitOut(layout.CheckoutRoot, "update-ref", "-m", "kith integrate "+res.SourceBranch, ref, mergedSHA, targetHead); err != nil {
		res.Diagnostics = fmt.Sprintf("target branch moved during verification (retry): %s", trimDiag(out))
		return res
	}

	// Update ONLY the integrated files in the primary checkout index and working tree,
	// preserving any unrelated dirty or untracked work in the primary checkout.
	if len(changed) > 0 {
		var presentInHead, deletedInHead []string
		for _, f := range changed {
			if _, err := gitOut(layout.CheckoutRoot, "cat-file", "-e", mergedSHA+":"+f); err == nil {
				presentInHead = append(presentInHead, f)
			} else {
				deletedInHead = append(deletedInHead, f)
			}
		}
		if len(presentInHead) > 0 {
			args := append([]string{"checkout", mergedSHA, "--"}, presentInHead...)
			_, _ = gitOut(layout.CheckoutRoot, args...)
		}
		if len(deletedInHead) > 0 {
			rmArgs := append([]string{"rm", "-q", "-f", "--ignore-unmatch", "--"}, deletedInHead...)
			_, _ = gitOut(layout.CheckoutRoot, rmArgs...)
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

	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Start(); err != nil {
		return err.Error(), err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return buf.String(), err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			time.Sleep(250 * time.Millisecond)
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return buf.String() + "\n(timed out)", errors.New("verification timed out")
	}
}

func dirtyPaths(repoRoot string) map[string]bool {
	out, err := gitOut(repoRoot, "status", "--porcelain=v1", "-z")
	if err != nil {
		return nil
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
	return dirty
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func trimDiag(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		return s[:397] + "..."
	}
	return s
}
