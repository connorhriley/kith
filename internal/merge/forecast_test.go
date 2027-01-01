package merge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestForecastAgreesWithIntegrate(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(dir, "repo")
	git := func(at string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = at
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	put := func(at, name, text string) {
		t.Helper()
		_ = os.MkdirAll(filepath.Dir(filepath.Join(at, name)), 0o755)
		if err := os.WriteFile(filepath.Join(at, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Mkdir(root, 0o755)
	git(root, "init", "-qb", "main")
	git(root, "config", "user.name", "T")
	git(root, "config", "user.email", "t@example.com")
	put(root, ".gitignore", "*.env\n")
	for _, f := range []string{"a", "b", "c", "d with space"} {
		put(root, f, "base\n")
	}
	git(root, "add", ".")
	git(root, "commit", "-qm", "base")
	tree := func(name string, files map[string]string, commit bool) Line {
		at := filepath.Join(dir, name)
		git(root, "worktree", "add", "-qb", name, at)
		for f, text := range files {
			put(at, f, text)
		}
		if commit {
			git(at, "add", "-fA")
			git(at, "commit", "-qm", name)
		}
		return Line{ID: name, Checkout: at}
	}
	lines := []Line{
		tree("clean", map[string]string{"b": "clean\n"}, true),
		tree("stale", map[string]string{"a": "stale\n"}, true),
		tree("local", map[string]string{"c": "local\n"}, true),
		tree("ignored", map[string]string{"x.env": "mine\n"}, true),
		tree("unsaved", map[string]string{"b": "unsaved\n"}, false),
		tree("new1", map[string]string{"new": "one\n"}, false),
		tree("new2", map[string]string{"new": "two\n", "d with space": "two\n"}, true),
		tree("idle", nil, false),
	}
	put(root, "a", "moved on\n")
	git(root, "commit", "-qam", "main moves")
	put(root, "c", "not committed\n")
	put(root, "x.env", "secret\n")
	before := git(root, "count-objects", "-v") + git(root, "status", "--porcelain") + git(lines[4].Checkout, "status", "--porcelain")

	var f Forecaster
	target, got, err := f.Look(context.Background(), root, lines)
	if err != nil || target != "main" {
		t.Fatal(target, err)
	}
	for id, want := range map[string]Outlook{
		"clean":   {Clashes: []Clash{{"unsaved", []string{"b"}}}},
		"stale":   {Conflicts: []string{"a"}},
		"local":   {Local: []string{"c"}},
		"ignored": {Local: []string{"x.env"}},
		"unsaved": {Clashes: []Clash{{"clean", []string{"b"}}}},
		"new1":    {Clashes: []Clash{{"new2", []string{"new"}}}},
		"new2":    {Clashes: []Clash{{"new1", []string{"new"}}}},
	} {
		o, ok := got[id]
		if !ok || !slices.Equal(o.Conflicts, want.Conflicts) || !slices.Equal(o.Local, want.Local) || len(o.Clashes) != len(want.Clashes) ||
			(len(want.Clashes) > 0 && (o.Clashes[0].With != want.Clashes[0].With || !slices.Equal(o.Clashes[0].Files, want.Clashes[0].Files))) {
			t.Errorf("%s: got %+v, want %+v", id, o, want)
		}
	}
	if _, ok := got["idle"]; ok {
		t.Error("a checkout without changes has nothing to forecast")
	}
	if after := git(root, "count-objects", "-v") + git(root, "status", "--porcelain") + git(lines[4].Checkout, "status", "--porcelain"); after != before {
		t.Errorf("looking changed the repository:\n%s\n%s", before, after)
	}
	// Landing for real must go the way the forecast said.
	for _, id := range []string{"stale", "local", "ignored", "clean"} {
		o := got[id]
		res := Integrate(Params{PrimaryRoot: root, SourceBranch: id, Strategy: "squash", DryRun: true})
		if want := len(o.Conflicts)+len(o.Local) == 0; res.OK != want {
			t.Errorf("%s: forecast %+v, but landing gave ok=%v: %s", id, o, res.OK, res.Diagnostics)
		}
	}
}
