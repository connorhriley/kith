package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/connorhriley/kith/internal/fleet"
)

func formView() *fleetView {
	v := sampleView()
	v.form = taskForm{
		open: true, repo: "/s", focus: "prompt", places: map[string]bool{},
		repos:  []fleet.RepoDigest{{Name: "storefront", Root: "/s", Branch: "main"}, {Name: "kith", Root: "/k", Branch: "dev"}},
		agents: []fleet.RunnerInfo{{Name: "claude", Label: "Claude Code"}, {Name: "codex", Label: "Codex CLI"}},
		agent:  "claude",
	}
	v.form.take(fleet.Plan{
		Branch: "main", Runner: "codex", Check: "make test", Checks: []string{"make test", "go vet ./..."},
		Places: []fleet.Place{{Name: "src/auth", Glob: "src/auth/**", Changes: 9}, {Name: "src/billing", Glob: "src/billing/**", Who: "“Cart totals”"}, {Name: "docs", Glob: "docs/**", Changes: 1}},
	})
	return v
}

func TestFormFitsAndKeepsTheFocusInView(t *testing.T) {
	for _, size := range [][2]int{{140, 40}, {120, 30}, {80, 24}, {60, 16}} {
		v := formView()
		v.form.prompt.insert(strings.Repeat("Fix the redirect after a session expires. ", 20), true)
		v.form.plan.LeftOut = "It won't see the 2 files that have changed since your last commit."
		v.frame(size[0], size[1])
		for range v.form.stops {
			frame := v.frame(size[0], size[1])
			lines := strings.Split(frame, "\r\n")
			if len(lines) != size[1] {
				t.Fatalf("%v at %s: %d lines", size, v.form.focus, len(lines))
			}
			for _, l := range lines {
				if columns(l) > size[0] {
					t.Errorf("%v at %s: %d columns: %q", size, v.form.focus, columns(l), l)
				}
			}
			s := v.form.stops[v.form.at()]
			if row := lines[2+s.row+s.rows-1]; !strings.Contains(row, "▌") && !strings.Contains(row, ansiReverse) {
				t.Errorf("%v: %s is out of view: %q", size, v.form.focus, row)
			}
			if !strings.Contains(frame, "new branch from main") || !strings.Contains(frame, "esc") {
				t.Errorf("%v at %s: what happens next is missing", size, v.form.focus)
			}
			if os.Getenv("KITH_SHOW_FRAME") != "" {
				t.Log("\n" + strings.ReplaceAll(frame, "\r", ""))
			}
			v.form.next(1)
		}
		if v.form.focus != "prompt" {
			t.Errorf("tab should come back round, not stop at %s", v.form.focus)
		}
	}
}

func TestFormBuildsTheTask(t *testing.T) {
	v := formView()
	f := &v.form
	press := func(keys ...string) {
		for _, k := range keys {
			if f.keys([]byte(k)) {
				t.Fatalf("%q started the task", k)
			}
			v.frame(120, 30)
		}
	}
	v.frame(120, 30)
	if f.agent != "codex" || f.check != "make test" {
		t.Fatalf("it should start from what you used last: %s, %s", f.agent, f.check)
	}
	press("F", "ix", " it", "\n", "now")
	v.paste("line one\r\nline\ttwo\r")
	if got := f.prompt.String(); got != "Fix it\nnowline one\nline    two\n" {
		t.Errorf("prompt = %q", got)
	}
	press("\t", "\t", " ") // past the repository, to Claude
	if f.agent != "claude" {
		t.Errorf("agent = %s at %s", f.agent, f.focus)
	}
	press("\033[B", " ", "\033[C", " ", " ", "\033[B")
	if !f.places["src/auth/**"] || f.places["src/billing/**"] || f.focus != "place:docs/**" {
		t.Errorf("places = %v at %s", f.places, f.focus)
	}
	press("\033[B", "api.ts, lib/**", "\033[B", " ") // types paths, then lets go of the check
	req := f.request()
	if got := req["scopeGlobs"].([]string); !slices.Equal(got, []string{"src/auth/**", "api.ts", "lib/**"}) {
		t.Errorf("scopes = %v", got)
	}
	if req["verifyCmd"] != "" || req["noVerify"] != true {
		t.Errorf("no check was chosen, but it would run %v (noVerify %v)", req["verifyCmd"], req["noVerify"])
	}
	press(" ", "\033[B", "npm test")
	if req = f.request(); req["verifyCmd"] != "npm test" || f.check != "" || req["noVerify"] != false {
		t.Errorf("a typed command should replace the suggestion: %v, %q", req, f.check)
	}
	if !f.keys([]byte("\r")) {
		t.Error("Enter should start it")
	}
	press("\033")
	if f.open || f.prompt.String() == "" {
		t.Error("leaving should close the form and keep what you wrote")
	}
}

func TestFormTakesClicks(t *testing.T) {
	v := formView()
	v.frame(120, 30)
	for _, s := range slices.Clone(v.form.stops) {
		if s.id == "place:src/billing/**" {
			v.form.click(s.x+2, s.row)
		}
	}
	if !v.form.places["src/billing/**"] || v.form.focus != "place:src/billing/**" {
		t.Errorf("places = %v at %s", v.form.places, v.form.focus)
	}
	v.form.chooseRepo(1)
	if v.form.repo != "/k" || len(v.form.places) != 0 || v.form.check != "" || !v.form.stale {
		t.Errorf("another repository should start clean: %+v", v.form)
	}
}

func TestFormSaysWhyItCantStart(t *testing.T) {
	v := formView()
	f := &v.form
	if got := f.notYet(); got != "Say what needs doing first." {
		t.Errorf("notYet = %q", got)
	}
	f.prompt.insert("Fix it", true)
	if got := f.notYet(); got != "" {
		t.Errorf("it can start, but says %q", got)
	}
	f.plan.SignedOut = []fleet.SignIn{{Runner: "codex", Command: "codex login"}}
	if got := f.notYet(); !strings.Contains(got, "Codex is signed out. Run codex login") {
		t.Errorf("notYet = %q", got)
	}
	f.plan.SignedOut, f.plan.Wait = nil, "Waiting for “Cart totals”, which has src/"
	if got, _ := f.outlook(); got != "It'll wait for “Cart totals”, which has src/. Then it starts by itself." || f.notYet() != "" {
		t.Errorf("outlook = %q", got)
	}
}

func TestPastedTextNeverActsAsKeys(t *testing.T) {
	v := sampleView()
	v.paste("xxl")
	if v.armed != "" || v.banner != "" || v.typing || v.form.open {
		t.Error("a paste with nothing to write in should do nothing")
	}
	v.startReply()
	v.paste("one\r\ntwo")
	if string(v.draft) != "one two" {
		t.Errorf("draft = %q", string(v.draft))
	}
}

func TestTextBoxEditing(t *testing.T) {
	b := &textBox{}
	b.insert("one two\nthree", true)
	b.draw(20, 5, true, "")
	for _, step := range []struct{ in, want string }{
		{"\x17", "one two\n|"}, {"\x7f\x7f", "one tw|"}, {"\x01", "|one tw"}, {"\x04", "|ne tw"}, {"é", "é|ne tw"}, {"\x05", "éne tw|"}, {"\x15", "|"},
	} {
		b.typed([]byte(step.in), true)
		if got := string(b.text[:b.at]) + "|" + string(b.text[b.at:]); got != step.want {
			t.Errorf("after %q: %q, want %q", step.in, got, step.want)
		}
	}
	b.insert("aaaa bbbb cccc", true)
	b.draw(11, 5, true, "")
	if !b.line(-1) || b.at != 4 || b.line(-1) || !b.line(1) || b.at != 14 {
		t.Errorf("at = %d, lines %v", b.at, b.spans(10))
	}
}
