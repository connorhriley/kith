package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/worktree"
)

// PullRequest is what Fleet shows of a run's pull request.
type PullRequest struct {
	URL     string   `json:"url"`
	Number  string   `json:"number"`
	Checks  string   `json:"checks,omitempty"` // passing | failing | running, or empty when there are none
	Failing []string `json:"failing,omitempty"`
	Summary string   `json:"summary"`
	Behind  bool     `json:"behind,omitempty"` // the worktree has commits that were not pushed
}

const checkPREvery = 45 * time.Second

// pullRequests caches what GitHub last said, and which repositories can have a pull request at all.
type pullRequests struct {
	mu      sync.Mutex
	at      time.Time
	busy    bool
	seen    map[string]prState // by run
	old     map[string]string  // by run, the commit its latest push replaced
	remotes map[string]remoteSeen
}

type remoteSeen struct {
	name string
	at   time.Time
}

type prState struct {
	State string `json:"state"`
	Head  string `json:"headRefOid"`
	// A check run has a name, status and conclusion. A commit status has a context and a state.
	Checks []struct {
		Name       string `json:"name"`
		Context    string `json:"context"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		State      string `json:"state"`
	} `json:"statusCheckRollup"`
}

func (p prState) checks() (summary string, failing []string) {
	running := false
	for _, c := range p.Checks {
		switch strings.ToUpper(firstNonEmptyStr(c.Conclusion, c.State)) {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		case "", "PENDING", "EXPECTED":
			running = true
		default:
			failing = append(failing, firstNonEmptyStr(c.Name, c.Context))
		}
	}
	switch {
	case len(failing) > 0:
		return "failing", failing
	case running:
		return "running", nil
	case len(p.Checks) > 0:
		return "passing", nil
	}
	return "", nil
}

func describePR(url string, st prState) *PullRequest {
	pr := &PullRequest{URL: url, Number: path.Base(url)}
	pr.Checks, pr.Failing = st.checks()
	pr.Summary = "Pull request #" + pr.Number + " is open"
	switch pr.Checks {
	case "failing":
		pr.Summary = fmt.Sprintf("%s failed on pull request #%s", nameFiles(pr.Failing), pr.Number)
		if len(pr.Failing) > 2 {
			pr.Summary = fmt.Sprintf("%d checks failed on pull request #%s", len(pr.Failing), pr.Number)
		}
	case "running":
		pr.Summary = "Checks are running on pull request #" + pr.Number
	case "passing":
		pr.Summary = "Checks passed on pull request #" + pr.Number
	}
	return pr
}

func (s *Service) attachPullRequests(snap *Snapshot) {
	runs := make(map[string]RunRecord, len(snap.Runs))
	for _, r := range snap.Runs {
		runs[r.ID] = r
	}
	gh := resolveBinary("gh") != ""
	for i := range snap.Attention {
		it := &snap.Attention[i]
		rec, ok := runs[it.RunID]
		if it.RunID == "" || !ok {
			continue
		}
		if rec.PRURL == "" {
			it.CanOpenPR = gh && (rec.Status == RunReadyToMerge || rec.Status == RunNeedsReview) && rec.Branch != "" && s.remoteOf(rec.RepoRoot) != ""
			continue
		}
		s.prs.mu.Lock()
		st := s.prs.seen[rec.ID]
		s.prs.mu.Unlock()
		it.PR = describePR(rec.PRURL, st)
		if head, err := gitHead(rec.WorktreePath); err == nil {
			it.PR.Behind = head != rec.PRSHA
		}
		if rec.Status == RunReadyToMerge {
			it.Subtitle = it.PR.Summary
		}
	}
}

// remoteOf names the remote a pull request would go to: origin, or the only one there is.
func (s *Service) remoteOf(root string) string {
	s.prs.mu.Lock()
	defer s.prs.mu.Unlock()
	if r, ok := s.prs.remotes[root]; ok && time.Since(r.at) < time.Minute {
		return r.name
	}
	name := ""
	if out, err := worktreeGit(root, "remote"); err == nil {
		all := strings.Fields(out)
		for _, r := range all {
			if r == "origin" || len(all) == 1 {
				name = r
			}
		}
	}
	if s.prs.remotes == nil {
		s.prs.remotes = make(map[string]remoteSeen)
	}
	s.prs.remotes[root] = remoteSeen{name, time.Now()}
	return name
}

// OpenPullRequest pushes a finished run's branch and opens a pull request for it, or brings the one it has up
// to date. It never force-pushes.
func (s *Service) OpenPullRequest(runID string) (string, error) {
	rec, err := s.claimFinished(runID)
	if err != nil {
		return "", err
	}
	defer s.endLanding(rec.ID)
	gh := resolveBinary("gh")
	if gh == "" {
		return "", errors.New("the GitHub CLI isn't installed. Get it from cli.github.com, then run `gh auth login`")
	}
	remote := s.remoteOf(rec.RepoRoot)
	if remote == "" {
		return "", errors.New("this repository has no remote to push to")
	}
	if dirty, err := worktree.IsDirty(rec.WorktreePath); err != nil || dirty {
		return "", errors.New("its worktree has changes that aren't committed")
	}
	layout, err := repo.Discover(rec.RepoRoot)
	if err != nil {
		return "", err
	}
	_, target, ok := repo.ReadHead(layout)
	if !ok || target == "" {
		return "", errors.New("your checkout isn't on a branch, so there's nothing to open it against")
	}
	head, err := gitHead(rec.WorktreePath)
	if err != nil {
		return "", err
	}
	if rec.PRURL == "" {
		upstream := "refs/remotes/" + remote + "/" + target
		if _, err := worktreeGit(rec.RepoRoot, "rev-parse", "--quiet", "--verify", upstream); err != nil {
			return "", fmt.Errorf("%s isn't on %s yet, so there's nothing to open it against. Push %s first", target, remote, target)
		}
		// The branch also carries whatever you had committed but not pushed when it started.
		base, err := worktreeGit(rec.RepoRoot, "merge-base", "refs/heads/"+target, head)
		if err != nil {
			return "", err
		}
		if n, err := worktreeGit(rec.RepoRoot, "rev-list", "--count", upstream+".."+strings.TrimSpace(base)); err != nil {
			return "", err
		} else if n = strings.TrimSpace(n); n != "0" {
			return "", fmt.Errorf("%s has %s you haven't pushed, and they'd end up in this pull request too. Push %s first", target, plural(n, "commit"), target)
		}
	}

	if _, err := runFor(2*time.Minute, rec.WorktreePath, "git", "push", remote, "HEAD:refs/heads/"+rec.Branch); err != nil {
		return "", fmt.Errorf("couldn't push it: %w", err)
	}
	if rec.PRURL == "" {
		out, err := runFor(time.Minute, rec.WorktreePath, gh, "pr", "create", "--head", rec.Branch, "--base", target, "--title", strings.TrimSuffix(rec.Title, "…"), "--body", prBody(*rec))
		if err != nil { // One may exist already, from an earlier try or opened by hand.
			view, viewErr := runFor(time.Minute, rec.WorktreePath, gh, "pr", "view", rec.Branch, "--json", "url", "--jq", ".url")
			if viewErr != nil {
				return "", fmt.Errorf("pushed it, but couldn't open the pull request: %w", err)
			}
			out = view
		}
		for _, f := range strings.Fields(out) {
			if strings.HasPrefix(f, "https://") {
				rec.PRURL = f
			}
		}
		if rec.PRURL == "" {
			return "", errors.New("pushed it, but GitHub didn't say where the pull request is")
		}
	}
	replaced := rec.PRSHA
	rec.PRSHA = head
	if err := s.store.UpsertRun(*rec); err != nil {
		return "", err
	}
	s.prs.mu.Lock()
	if replaced != "" && replaced != head {
		if s.prs.old == nil {
			s.prs.old = make(map[string]string)
		}
		s.prs.old[rec.ID] = replaced
	}
	s.prs.at = time.Time{}
	delete(s.prs.seen, rec.ID) // What it said was about the last push.
	s.prs.mu.Unlock()
	s.triggerRefresh()
	return rec.PRURL, nil
}

func plural(n, what string) string {
	if n == "1" {
		return "one " + what
	}
	return n + " " + what + "s"
}

func prBody(rec RunRecord) string {
	body := strings.TrimSpace(rec.Prompt)
	if body == "" {
		body = rec.Title
	}
	if rec.VerifyCmd != "" && rec.Status == RunReadyToMerge {
		body += "\n\nPassed `" + rec.VerifyCmd + "`."
	}
	return body
}

// runFor runs a command that talks to the network and returns its output, or what it complained about.
func runFor(limit time.Duration, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", errors.New("it took too long")
	}
	if err != nil {
		return "", errors.New(firstNonEmptyStr(trimTail(said.String(), 300), err.Error()))
	}
	return string(out), nil
}

// checkPullRequests asks GitHub about open pull requests now and then, in the background.
func (s *Service) checkPullRequests(ctx context.Context) {
	p := &s.prs
	p.mu.Lock()
	if p.busy || time.Since(p.at) < checkPREvery {
		p.mu.Unlock()
		return
	}
	p.busy = true
	p.mu.Unlock()
	s.wg.Go(func() {
		defer func() {
			p.mu.Lock()
			p.busy, p.at = false, time.Now()
			p.mu.Unlock()
		}()
		gh := resolveBinary("gh")
		runs, _ := s.store.ListRuns(100)
		for _, r := range runs {
			if gh == "" || ctx.Err() != nil {
				return
			}
			if r.PRURL == "" || (r.Status != RunReadyToMerge && r.Status != RunNeedsReview) {
				continue
			}
			out, err := runFor(20*time.Second, r.RepoRoot, gh, "pr", "view", r.PRURL, "--json", "state,headRefOid,statusCheckRollup")
			var st prState
			if err != nil || json.Unmarshal([]byte(out), &st) != nil {
				continue
			}
			p.mu.Lock()
			if st.State == "OPEN" && st.Head != "" && st.Head == p.old[r.ID] {
				p.mu.Unlock() // For a few seconds after a push, GitHub still answers for the commit before it.
				continue
			}
			if p.seen == nil {
				p.seen = make(map[string]prState)
			}
			p.seen[r.ID] = st
			p.mu.Unlock()
			if st.State == "MERGED" || st.State == "CLOSED" {
				s.settlePullRequest(r.ID, st)
			}
			s.triggerRefresh()
		}
	})
}

// settlePullRequest closes a run whose pull request was merged, or makes it landable again if it was closed.
func (s *Service) settlePullRequest(runID string, st prState) {
	rec, err := s.claimFinished(runID)
	if err != nil {
		return
	}
	defer s.endLanding(rec.ID)
	number := path.Base(rec.PRURL)
	if st.State == "CLOSED" {
		rec.PRURL, rec.PRSHA = "", ""
		rec.StatusDetail = "Pull request #" + number + " was closed without merging"
		_ = s.store.UpsertRun(*rec)
		return
	}
	rec.Status, rec.StatusDetail = RunMerged, "Merged in pull request #"+number
	// Anything done here after the last push isn't in the pull request, so keep the worktree then.
	head, headErr := gitHead(rec.WorktreePath)
	dirty, err := worktree.IsDirty(rec.WorktreePath)
	ignoredWork, ignoredErr := worktree.IgnoredWork(rec.RepoRoot, rec.WorktreePath)
	if err == nil && !dirty && ignoredErr == nil && len(ignoredWork) == 0 && headErr == nil && head == st.Head {
		var ignored map[string]any
		_ = s.client.Call("worktree.remove", map[string]any{"repoDir": rec.RepoRoot, "path": rec.WorktreePath, "force": true}, &ignored)
	}
	_ = s.store.UpsertRun(*rec)
	s.triggerSchedule()
}
