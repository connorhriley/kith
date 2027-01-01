package fleet

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/connorhriley/kith/internal/merge"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/repo"
)

// Landing says what would happen if an agent's work landed now, in words.
type Landing struct {
	Target  string   `json:"target"`
	Clean   bool     `json:"clean,omitempty"`
	Summary string   `json:"summary"`
	Files   []string `json:"files,omitempty"`
	// Kind is "moved" when the target now conflicts with it, "local" when your own uncommitted changes are in
	// the way, and "ahead" when it would land now but someone else is changing the same lines.
	Kind string `json:"kind,omitempty"`
	// Fix is "update" when Kith can merge the target in and have the agent sort out the conflicts, "tell"
	// when the agent can be told (in the words of Tell), and empty when only you can do something about it.
	Fix  string `json:"fix,omitempty"`
	Tell string `json:"tell,omitempty"`
}

const (
	forecastEvery = 8 * time.Second
	forecastWait  = 1500 * time.Millisecond // for someone who looks once, such as `kith fleet ls`
)

// forecasts keeps the latest outlook of every repository. Looking happens in the background, so a snapshot
// doesn't wait for Git, except briefly when nobody has asked for a while and the last look is out of date.
type forecasts struct {
	merge.Forecaster
	mu    sync.Mutex
	repos map[string]*repoForecast // by the primary checkout
}

type repoForecast struct {
	at       time.Time
	asked    time.Time
	done     chan struct{} // closed when the look in progress ends
	took     time.Duration
	busy     bool
	key      string
	target   string
	outlooks map[string]merge.Outlook // by checkout
}

// attachLanding fills in Landing for everything that has changed files, from the last look.
func (s *Service) attachLanding(items []Item) {
	primaries := make(map[string]string)
	byRepo := make(map[string]map[string][]*Item) // primary checkout, then checkout
	for i := range items {
		it := &items[i]
		if it.CheckoutPath == "" || it.RunStatus == RunQueued || (it.RunID == "" && len(it.RecentFiles) == 0) {
			continue
		}
		layout, err := repo.Discover(it.CheckoutPath)
		if err != nil {
			continue
		}
		primary, ok := primaries[layout.CommonGitDir]
		if !ok {
			if p, err := primaryCheckout(layout); err == nil {
				primary = p.CheckoutRoot
			}
			primaries[layout.CommonGitDir] = primary
		}
		if primary == "" {
			continue
		}
		if byRepo[primary] == nil {
			byRepo[primary] = make(map[string][]*Item)
		}
		byRepo[primary][layout.CheckoutRoot] = append(byRepo[primary][layout.CheckoutRoot], it)
	}
	deadline := time.Now().Add(forecastWait)
	for primary, checkouts := range byRepo {
		if len(checkouts) == 1 && checkouts[primary] != nil {
			continue // Everyone shares the one checkout, and there Kith's claims keep them apart.
		}
		target, outlooks := s.outlooks(primary, checkouts, deadline)
		for checkout, mine := range checkouts {
			o, ok := outlooks[checkout]
			if !ok {
				continue
			}
			for _, it := range mine {
				it.Landing = describeLanding(it, target, o, checkouts, primary)
			}
		}
	}
}

func (s *Service) outlooks(primary string, checkouts map[string][]*Item, deadline time.Time) (string, map[string]merge.Outlook) {
	lines := make([]merge.Line, 0, len(checkouts))
	for c := range checkouts {
		lines = append(lines, merge.Line{ID: c, Checkout: c})
	}
	// Finished tasks are the ones about to land, so they come first if there are too many.
	ready := func(l merge.Line) int {
		if slices.ContainsFunc(checkouts[l.ID], func(it *Item) bool { return it.State == moduleapi.StateReadyToMerge }) {
			return 0
		}
		return 1
	}
	slices.SortFunc(lines, func(a, b merge.Line) int {
		if d := ready(a) - ready(b); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	var key strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&key, "%s %d\n", l.ID, ready(l))
	}

	f := &s.forecast
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.repos == nil {
		f.repos = make(map[string]*repoForecast)
	}
	r := f.repos[primary]
	if r == nil {
		r = &repoForecast{}
		f.repos[primary] = r
	}
	cold := time.Since(r.asked) > 3*forecastEvery
	r.asked = time.Now()
	if !r.busy && (time.Since(r.at) > max(forecastEvery, 15*r.took) || r.key != key.String()) {
		r.busy, r.key = true, key.String()
		done := make(chan struct{})
		r.done = done
		s.wg.Go(func() {
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			target, got, err := f.Look(ctx, primary, lines)
			f.mu.Lock()
			defer f.mu.Unlock()
			defer close(done)
			r.busy, r.at, r.took = false, time.Now(), time.Since(start) // A slow repository is looked at less often.
			if err != nil || ctx.Err() != nil {
				got = nil // Better to say nothing than something out of date.
			}
			r.target, r.outlooks = target, got
		})
	}
	if cold && r.busy {
		done := r.done
		f.mu.Unlock()
		select {
		case <-done:
		case <-time.After(time.Until(deadline)):
		}
		f.mu.Lock()
		if r.busy {
			return "", nil // What we have is from before, and may no longer be true.
		}
	}
	return r.target, r.outlooks
}

func describeLanding(it *Item, target string, o merge.Outlook, checkouts map[string][]*Item, primary string) *Landing {
	l := &Landing{Target: target}
	canTell := it.ReplyVia != "" && it.ReplyVia != ReplyAnswer
	switch {
	case len(o.Conflicts) > 0:
		l.Kind, l.Files = "moved", o.Conflicts
		l.Summary = fmt.Sprintf("%s has moved on, and this now conflicts with it in %s", target, nameFiles(o.Conflicts))
		if it.ReplyVia == ReplyFollowUp {
			l.Fix = "update"
		} else if canTell {
			l.Fix = "tell"
			l.Tell = fmt.Sprintf("%s has changed since you started, and your work now conflicts with it in %s. Merge %s into your branch and resolve that, keeping what both sides were trying to do.", target, strings.Join(o.Conflicts, ", "), target)
		}
	case len(o.Local) > 0 && it.RunID != "":
		l.Kind, l.Files = "local", o.Local
		l.Summary = fmt.Sprintf("Can't land yet: your own checkout has uncommitted changes in %s", nameFiles(o.Local))
	case len(o.Clashes) > 0:
		c := o.Clashes[0]
		others := checkouts[c.With]
		if len(others) == 0 {
			return nil
		}
		touched := func(who *Item) bool {
			return who.RunID != "" || slices.ContainsFunc(c.Files, func(f string) bool { return slices.Contains(who.RecentFiles, f) })
		}
		if !touched(it) {
			return nil // The edit in this checkout is another agent's, or yours.
		}
		at := slices.IndexFunc(others, touched)
		if at < 0 && c.With == primary {
			l.Kind, l.Files = "ahead", c.Files
			l.Summary = fmt.Sprintf("On course to conflict with changes in your own checkout, in %s", nameFiles(c.Files))
			return l
		}
		other := others[max(at, 0)]
		l.Kind, l.Files = "ahead", c.Files
		l.Summary = fmt.Sprintf("On course to conflict with “%s” in %s", firstLine(other.Title, 48), nameFiles(c.Files))
		if more := len(o.Clashes) - 1; more == 1 {
			l.Summary += ", and with one other"
		} else if more > 1 {
			l.Summary += fmt.Sprintf(", and with %d others", more)
		}
		if canTell {
			l.Fix = "tell"
			l.Tell = fmt.Sprintf("Another agent is changing %s too, for “%s”, and your two versions will conflict. Its copy is in %s. Read what it did there, and shape your changes so both fit.", strings.Join(c.Files, ", "), firstLine(other.Title, 80), other.CheckoutPath)
		}
	case it.State == moduleapi.StateReadyToMerge:
		l.Clean = true
		l.Summary = "Lands cleanly on " + target
	default:
		return nil
	}
	return l
}

// nameFiles lists files the way you would say them: "a.go", "a.go and b.go", "a.go and 3 more files".
func nameFiles(files []string) string {
	switch len(files) {
	case 0:
		return "its files"
	case 1:
		return files[0]
	case 2:
		return files[0] + " and " + files[1]
	}
	return fmt.Sprintf("%s and %d more files", files[0], len(files)-1)
}

// CatchUpRun merges the target branch into a finished run's worktree and has its agent resolve the conflicts.
func (s *Service) CatchUpRun(runID string) error {
	rec, err := s.store.GetRun(strings.TrimSpace(runID))
	if err != nil {
		return fmt.Errorf("run %q not found", runID)
	}
	layout, err := repo.Discover(rec.RepoRoot)
	if err != nil {
		return err
	}
	_, target, ok := repo.ReadHead(layout)
	if !ok || target == "" {
		return errors.New("your checkout isn't on a branch, so there is nothing to bring this up to date with")
	}
	return s.followUp(rec.ID, fmt.Sprintf("%s has moved on since you started, and it conflicts with your work. Kith has started merging it into this worktree. "+
		"Resolve every conflict marker, keeping what both sides were trying to do. Leave the merge itself and the commit to Kith.", target), true)
}

func worktreeGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = errors.New(trimTail(string(exit.Stderr), 400))
		}
	}
	return string(out), err
}

func merging(dir string) bool {
	_, err := worktreeGit(dir, "rev-parse", "--quiet", "--verify", "MERGE_HEAD")
	return err == nil
}

// startMerge begins merging the target branch into a run's worktree and returns the files left in conflict.
func startMerge(rec RunRecord) ([]string, error) {
	head, err := gitHead(rec.RepoRoot)
	if err != nil {
		return nil, err
	}
	_, mergeErr := worktreeGit(rec.WorktreePath, "merge", "--no-commit", "--no-ff", head)
	if mergeErr != nil && !merging(rec.WorktreePath) {
		return nil, mergeErr
	}
	out, err := worktreeGit(rec.WorktreePath, "diff", "--name-only", "-z", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

// unresolved returns the files that still hold conflict markers.
func unresolved(dir string, files []string) []string {
	var left []string
	for _, name := range files {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			continue // Deleting the file is a way to resolve it.
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "<<<<<<< ") || strings.HasPrefix(l, ">>>>>>> ") {
				left = append(left, name)
				break
			}
		}
		_ = f.Close()
	}
	return left
}

func finishMerge(dir string) error {
	if !merging(dir) {
		return nil
	}
	if _, err := worktreeGit(dir, "add", "-A"); err != nil {
		return err
	}
	_, err := worktreeGit(dir, "commit", "--no-verify", "--no-edit")
	return err
}

// abandonMerge puts a worktree back to its last commit when a catch-up didn't work out.
func abandonMerge(rec *RunRecord) {
	if !rec.CatchUp {
		return
	}
	rec.FollowUp, rec.CatchUp = rec.asked(), false
	if rec.WorktreePath != "" && merging(rec.WorktreePath) {
		_, _ = worktreeGit(rec.WorktreePath, "add", "-A") // so files it created go as well
		_, _ = worktreeGit(rec.WorktreePath, "reset", "--hard")
	}
}
