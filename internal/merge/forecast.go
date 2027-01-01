package merge

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/connorhriley/kith/internal/gitops"
	"github.com/connorhriley/kith/internal/repo"
)

// A Line is one checkout that someone is working in.
type Line struct {
	ID       string
	Checkout string
}

// Clash names another line whose changes would conflict with this one's.
type Clash struct {
	With  string
	Files []string
}

// Outlook says what would happen if a line landed now.
type Outlook struct {
	Conflicts []string // files that conflict with the target branch
	Local     []string // files it changes that have uncommitted changes in the target's checkout
	Clashes   []Clash  // other lines it would conflict with
}

const (
	maxForecastLines = 12
	maxNewFiles      = 200
	maxNewFileBytes  = 1 << 20
)

// Forecaster tries merges without touching any checkout, branch or index. Git 2.38 or newer is needed.
type Forecaster struct {
	mu    sync.Mutex
	tried map[string]attempt // by the two commits merged
}

type attempt struct {
	conflicts []string
	changed   []string // what the merge would change on the first commit
}

type forecastLine struct {
	Line
	commit  string
	changed []string
}

// Look forecasts every line that has changes, including ones not committed yet. The target is the branch
// checked out in root, which is where Integrate lands by default. A line is missing from the result when it
// has no changes or Git couldn't say.
func (f *Forecaster) Look(ctx context.Context, root string, lines []Line) (target string, out map[string]Outlook, err error) {
	layout, err := repo.Discover(root)
	if err != nil {
		return "", nil, err
	}
	head, target, ok := repo.ReadHead(layout)
	if !ok || target == "" {
		return "", nil, errors.New("the main checkout is not on a branch")
	}
	// Trial merges create objects. Keep them out of the repository.
	scratch, err := os.MkdirTemp("", "kith-forecast-*")
	if err != nil {
		return target, nil, err
	}
	defer os.RemoveAll(scratch)
	g := forecastGit{ctx: ctx, env: append(os.Environ(),
		"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1",
		"GIT_OBJECT_DIRECTORY="+scratch,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(layout.CommonGitDir, "objects"),
		// The same content must give the same commit, so a trial merge is done once.
		"GIT_AUTHOR_NAME=kith", "GIT_AUTHOR_EMAIL=kith", "GIT_COMMITTER_NAME=kith", "GIT_COMMITTER_EMAIL=kith",
		"GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000",
	)}

	var work []forecastLine
	for _, l := range lines[:min(len(lines), maxForecastLines)] {
		commit, err := g.snapshot(l.Checkout, scratch)
		if err != nil {
			continue
		}
		base, err := g.run(root, nil, "merge-base", head, commit)
		if err != nil {
			continue
		}
		changed, err := g.names(root, strings.TrimSpace(base), commit)
		if err != nil || len(changed) == 0 {
			continue
		}
		work = append(work, forecastLine{l, commit, changed})
	}

	out = make(map[string]Outlook, len(work))
	dirty, dirtyErr := dirtyPaths(root)
	for _, l := range work {
		if l.Checkout == layout.CheckoutRoot {
			out[l.ID] = Outlook{}
			continue
		}
		try, err := f.try(g, root, head, l.commit)
		if err != nil {
			continue
		}
		o := Outlook{Conflicts: try.conflicts}
		if len(o.Conflicts) == 0 && dirtyErr == nil {
			for _, name := range try.changed {
				if dirty[name] || ignoredInTheWay(g, root, head, name) {
					o.Local = append(o.Local, name)
				}
			}
		}
		out[l.ID] = o
	}
	for i, a := range work {
		for _, b := range work[i+1:] {
			if !slices.ContainsFunc(a.changed, func(n string) bool { return slices.Contains(b.changed, n) }) {
				continue
			}
			oa, okA := out[a.ID]
			ob, okB := out[b.ID]
			try, err := f.try(g, root, a.commit, b.commit)
			if err != nil || len(try.conflicts) == 0 || !okA || !okB {
				continue
			}
			oa.Clashes = append(oa.Clashes, Clash{b.ID, try.conflicts})
			ob.Clashes = append(ob.Clashes, Clash{a.ID, try.conflicts})
			out[a.ID], out[b.ID] = oa, ob
		}
	}
	return target, out, nil
}

// ignoredInTheWay reports a file the merge would add where root already has one that Git doesn't track.
// Integrate refuses to overwrite those, and `git status` hides them when they are ignored.
func ignoredInTheWay(g forecastGit, root, head, name string) bool {
	if fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err != nil || fi.IsDir() {
		return false
	}
	_, err := g.run(root, nil, "cat-file", "-e", head+":"+name)
	return err != nil && g.ctx.Err() == nil
}

func (f *Forecaster) try(g forecastGit, root, ours, theirs string) (attempt, error) {
	key := ours + " " + theirs
	f.mu.Lock()
	got, ok := f.tried[key]
	f.mu.Unlock()
	if ok {
		return got, nil
	}
	out, err := g.run(root, nil, "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", ours, theirs)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return attempt{}, err // Only 1 means a conflict. Anything else is Git unable to answer.
		}
	}
	tree, files, _ := strings.Cut(out, "\x00")
	var try attempt
	if err != nil {
		try.conflicts = slices.Compact(slices.Sorted(slices.Values(gitops.SplitNul(files))))
		if len(try.conflicts) == 0 {
			return attempt{}, errors.New("conflict without files")
		}
	} else if try.changed, err = g.names(root, ours, tree); err != nil {
		return attempt{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tried == nil || len(f.tried) > 2000 {
		f.tried = make(map[string]attempt)
	}
	f.tried[key] = try
	return try, nil
}

type forecastGit struct {
	ctx context.Context
	env []string
}

func (g forecastGit) run(dir string, env []string, args ...string) (string, error) {
	return g.pipe(dir, env, "", args...)
}

func (g forecastGit) pipe(dir string, env []string, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(g.ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir, cmd.Env = dir, append(slices.Clone(g.env), env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func (g forecastGit) names(dir, from, to string) ([]string, error) {
	out, err := g.run(dir, nil, "diff", "--name-only", "-z", "--no-renames", from, to)
	return gitops.SplitNul(out), err
}

// snapshot returns a commit holding checkout's files as they are now. It works on a copy of the index.
func (g forecastGit) snapshot(checkout, scratch string) (string, error) {
	layout, err := repo.Discover(checkout)
	if err != nil {
		return "", err
	}
	for _, busy := range []string{"MERGE_HEAD", "rebase-merge", "rebase-apply", "CHERRY_PICK_HEAD"} {
		if _, err := os.Stat(filepath.Join(layout.GitDir, busy)); err == nil {
			return "", errors.New("a merge or rebase is under way")
		}
	}
	index, err := os.CreateTemp(scratch, "index-*")
	if err != nil {
		return "", err
	}
	_ = index.Close()
	raw, err := os.ReadFile(filepath.Join(layout.GitDir, "index"))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(index.Name(), raw, 0o600); err != nil {
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + index.Name()}
	if _, err := g.run(checkout, env, "add", "-u"); err != nil {
		return "", err
	}
	if list, err := g.run(checkout, env, "ls-files", "-z", "--others", "--exclude-standard"); err == nil {
		var add []string
		for _, name := range gitops.SplitNul(list) {
			if fi, err := os.Lstat(filepath.Join(checkout, filepath.FromSlash(name))); err == nil && fi.Mode().IsRegular() && fi.Size() <= maxNewFileBytes {
				add = append(add, name)
			}
		}
		if len(add) > 0 && len(add) <= maxNewFiles {
			_, _ = g.pipe(checkout, env, strings.Join(add, "\x00")+"\x00", "update-index", "--add", "-z", "--stdin")
		}
	}
	tree, err := g.run(checkout, env, "write-tree")
	if err != nil {
		return "", err
	}
	head, err := g.run(checkout, nil, "rev-parse", "HEAD", "HEAD^{tree}")
	if err != nil {
		return "", err
	}
	sha, headTree, _ := strings.Cut(strings.TrimSpace(head), "\n")
	if tree = strings.TrimSpace(tree); tree == headTree {
		return sha, nil
	}
	commit, err := g.run(checkout, nil, "commit-tree", tree, "-p", sha, "-m", "work in progress")
	return cmp.Or(strings.TrimSpace(commit), sha), err
}
