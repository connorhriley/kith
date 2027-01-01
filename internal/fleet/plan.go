package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/glob"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/worktree"
)

// Plan is what Fleet can tell you about a task before you start it.
type Plan struct {
	Branch string   `json:"branch"`
	Runner string   `json:"runner,omitempty"` // the agent you last used here
	Check  string   `json:"check,omitempty"`  // the verify command this repository already has
	Checks []string `json:"checks"`           // commands that look like its tests
	Places []Place  `json:"places"`           // the folders that change most
	Wait   string   `json:"wait,omitempty"`   // why it would not start at once

	SignedOut []SignIn `json:"signedOut,omitempty"` // installed agents that have to sign in first
	LeftOut   string   `json:"leftOut,omitempty"`   // says that uncommitted files won't be in the task's worktree
}

// leftOut warns that a task starts from the last commit, or is empty when that leaves nothing behind.
func leftOut(root string) string {
	out, err := gitOutput(root, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all")
	n := strings.Count(out, "\x00")
	switch {
	case err != nil || n == 0:
		return ""
	case n == 1:
		return "It won't see the file that has changed since your last commit."
	}
	return fmt.Sprintf("It won't see the %d files that have changed since your last commit.", n)
}

// Place is a folder a task can be limited to.
type Place struct {
	Name    string `json:"name"`
	Glob    string `json:"glob"`
	Changes int    `json:"changes"`       // recent commits that touched it
	Who     string `json:"who,omitempty"` // the agent or task that has files there now
}

const maxPlaces = 6

// PlanDispatch looks at the repository at dir and at who is working in it. Nothing is changed.
func (s *Service) PlanDispatch(dir string, scopes []string) (Plan, error) {
	layout, err := repo.Discover(dir)
	if err != nil {
		return Plan{}, fmt.Errorf("%s isn't a git repository, so a task has no branch to work on", filepath.Base(dir))
	}
	if layout, err = primaryCheckout(layout); err != nil {
		return Plan{}, err
	}
	scopes = usableGlobs(scopes)
	root := layout.CheckoutRoot
	p := Plan{Checks: findChecks(root), Places: busyFolders(root), SignedOut: s.missingSignIns(), LeftOut: leftOut(root)}
	if out, err := gitOutput(root, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		p.Branch = strings.TrimSpace(out)
	}
	prefs := s.store.GetRepoPrefs(layout.CommonGitDir)
	p.Runner, p.Check = prefs.DefaultRunner, prefs.DefaultVerifyCmd
	if hooks, digest, _ := worktree.ParseRepoHooks(root); hooks.Verify != "" && worktree.IsRepoHooksTrusted(root, digest) {
		p.Check = hooks.Verify
	}
	if p.Check != "" && !slices.Contains(p.Checks, p.Check) {
		p.Checks = slices.Insert(p.Checks, 0, p.Check)
	}
	p.Checks = p.Checks[:min(len(p.Checks), 3)]

	var locks []store.LockRecord
	var ws engine.WorkspaceStatus
	if err := s.client.Call("status.all", map[string]string{}, &ws); err == nil {
		for _, r := range ws.Repos {
			if r.CommonGitDir == layout.CommonGitDir {
				locks = r.Locks
			}
		}
	}
	var running []RunRecord
	busy := 0
	runs, _ := s.store.ListRuns(100)
	for _, r := range runs {
		if r.Status != RunRunning {
			continue
		}
		busy++
		if r.RepoCommonDir == layout.CommonGitDir {
			running = append(running, r)
		}
	}
	name := s.sessionNames()
	for i := range p.Places {
		p.Places[i].Who = whoIsIn(p.Places[i].Glob, running, locks, name)
	}
	s.mu.Lock()
	slots := s.maxConcurrent
	s.mu.Unlock()
	p.Wait = findScopeBlocker(RunRecord{ScopeGlobs: scopes}, running, locks, name)
	if p.Wait == "" && busy >= slots {
		p.Wait = fmt.Sprintf("Waiting for one of the %d running tasks to finish", busy)
	}
	return p, nil
}

// sessionNames returns a lookup from a Core session to what the user calls it.
func (s *Service) sessionNames() func(string) string {
	var titles map[string]string
	return func(id string) string {
		if titles == nil {
			titles = make(map[string]string)
			for _, it := range s.Snapshot("").Attention {
				if it.SessionID != "" && it.Title != "" {
					titles[it.SessionID] = firstLine(it.Title, 48)
				}
			}
		}
		if t := titles[id]; t != "" {
			return "“" + t + "”"
		}
		client, _, _ := strings.Cut(id, "-")
		return ClientName(client)
	}
}

func whoIsIn(pattern string, running []RunRecord, locks []store.LockRecord, name func(string) string) string {
	for _, r := range running {
		for _, g := range r.ScopeGlobs {
			if glob.Overlaps(pattern, g) {
				return "“" + firstLine(r.Title, 48) + "”"
			}
		}
	}
	for _, l := range locks {
		if glob.Overlaps(pattern, l.Pattern) {
			return name(l.OwnerSessionID)
		}
	}
	return ""
}

// usableGlobs reads scopes the way a started task would, and leaves out one that is still being typed.
func usableGlobs(scopes []string) []string {
	out := make([]string, 0, len(scopes))
	for _, g := range scopes {
		if g = strings.TrimSpace(g); g != "" && glob.Validate(g) == nil {
			out = append(out, glob.Normalize(g))
		}
	}
	return out
}

// busyFolders returns the folders, at most two deep, where the work is: recent commits count most, files
// that are gone don't count, and changes you have not committed yet count as the newest commit.
func busyFolders(root string) []Place {
	tracked, err := gitOutput(root, "ls-files", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return []Place{}
	}
	exists := make(map[string]bool)
	for f := range strings.SplitSeq(tracked, "\n") {
		exists[f] = true
	}
	edited, _ := gitOutput(root, "diff", "--name-only", "HEAD")
	untracked, _ := gitOutput(root, "ls-files", "--others", "--exclude-standard")
	log, _ := gitOutput(root, "log", "-n", "150", "--no-merges", "--name-only", "--pretty=format:%x00")

	places := make(map[string]*Place)
	score := make(map[string]float64)
	for age, change := range append([]string{edited + "\n" + untracked}, strings.Split(log, "\x00")...) {
		files := make(map[string]float64)
		for f := range strings.SplitSeq(change, "\n") {
			parts := strings.Split(f, "/")
			if len(parts) < 2 || !exists[f] || strings.HasPrefix(f, ".") {
				continue
			}
			dir := path.Join(parts[:min(len(parts)-1, 2)]...)
			// A name with glob characters would match something else.
			if !strings.ContainsAny(dir, "*?[]{}\\") {
				files[dir]++
			}
		}
		for dir, n := range files {
			if places[dir] == nil {
				places[dir] = &Place{Name: dir, Glob: dir + "/**"}
			}
			places[dir].Changes++
			score[dir] += math.Log2(1+n) / (1 + float64(age)/5) // A version bump is less than a day's work.
		}
	}
	out := make([]Place, 0, len(places))
	for _, p := range places {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b Place) int {
		return cmp.Or(cmp.Compare(score[b.Name], score[a.Name]), cmp.Compare(a.Name, b.Name))
	})
	return out[:min(len(out), maxPlaces)]
}

// findChecks lists test commands from the repository's own build files. They are only offered, never run.
func findChecks(root string) []string {
	checks := []string{}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	if raw, err := os.ReadFile(filepath.Join(root, "Makefile")); err == nil {
		for _, target := range []string{"test", "check"} {
			if strings.HasPrefix(string(raw), target+":") || strings.Contains(string(raw), "\n"+target+":") {
				checks = append(checks, "make "+target)
			}
		}
	}
	if has("go.mod") {
		checks = append(checks, "go test ./...")
	}
	if has("Cargo.toml") {
		checks = append(checks, "cargo test")
	}
	if raw, err := os.ReadFile(filepath.Join(root, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal(raw, &pkg)
		run := "npm run "
		switch {
		case has("pnpm-lock.yaml"):
			run = "pnpm "
		case has("yarn.lock"):
			run = "yarn "
		case has("bun.lock"), has("bun.lockb"):
			run = "bun run "
		}
		for _, script := range []string{"test", "check", "typecheck", "lint"} {
			if pkg.Scripts[script] != "" {
				checks = append(checks, run+script)
			}
		}
	}
	if has("pytest.ini") || has("conftest.py") || (has("pyproject.toml") && has("tests")) {
		checks = append(checks, "pytest")
	}
	return checks[:min(len(checks), 4)]
}

func gitOutput(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return string(out), err
}

func stringList(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// primaryCheckout is where tasks start from and land, whichever worktree they were asked for in.
func primaryCheckout(layout *repo.Layout) (*repo.Layout, error) {
	if !layout.IsLinkedWorktree {
		return layout, nil
	}
	trees, err := worktree.List(layout)
	if err != nil {
		return nil, err
	}
	for _, t := range trees {
		if t.IsPrimary {
			return repo.Discover(t.Path)
		}
	}
	return nil, errors.New("could not find the primary checkout for this worktree")
}
