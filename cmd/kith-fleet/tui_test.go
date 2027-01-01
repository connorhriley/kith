package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/fleet"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
)

func sampleView() *fleetView {
	now := time.Now().UnixMilli()
	v := &fleetView{}
	v.show(fleet.Snapshot{
		Headline: "One is waiting for you, one is ready to land, one is working.",
		Repos:    []fleet.RepoDigest{{Name: "storefront", Root: "/s", Branch: "main"}, {Name: "kith", Root: "/k", Branch: "feat/fleet"}},
		Attention: []fleet.Item{
			{ID: "a", Client: "claude", Title: "Fix the login redirect", Subtitle: "Should expired sessions go to /login or back to where they were?", State: moduleapi.StateNeedsInput, RepoName: "storefront", RepoRoot: "/s", Branch: "fix/login", PID: 4121, UpdatedAt: now, ReplyVia: fleet.ReplyPaste, Added: 22, Removed: 5, LastPrompt: "Users get bounced to a blank page after their session expires.", LastMessage: "I found it. **The redirect drops the return path** when the token is refreshed."},
			{ID: "b", Client: "codex", Title: "Fleet review", Subtitle: "Checks passed", State: moduleapi.StateReadyToMerge, RepoName: "kith", RepoRoot: "/k", RunID: "r1", RunStatus: fleet.RunReadyToMerge, UpdatedAt: now, ReplyVia: fleet.ReplyFollowUp},
			{ID: "c", Client: "claude", Title: "Cart totals 日本語", Subtitle: "Editing cart.ts", State: moduleapi.StateWorking, RepoName: "storefront", RepoRoot: "/s", UpdatedAt: now},
		},
	})
	v.diff = "diff --git a/src/session.ts b/src/session.ts\nindex 1..2 100644\n--- a/src/session.ts\n+++ b/src/session.ts\n@@ -40,3 +40,4 @@ fn\n if (!current) {\n-  throw redirect(\"/\");\n+  throw redirect(loginUrl(req));\n+  // again\n }\n"
	return v
}

func TestFrameFitsTheTerminal(t *testing.T) {
	for _, size := range [][2]int{{140, 40}, {96, 24}, {60, 20}} {
		for _, zoomed := range []bool{false, true} {
			v := sampleView()
			v.zoomed = zoomed
			frame := v.frame(size[0], size[1])
			lines := strings.Split(frame, "\r\n")
			if len(lines) != size[1] {
				t.Errorf("%v zoomed=%v: %d lines", size, zoomed, len(lines))
			}
			for i, l := range lines {
				if columns(l) > size[0] {
					t.Errorf("%v zoomed=%v: line %d is %d columns: %q", size, zoomed, i, columns(l), l)
				}
			}
			if os.Getenv("KITH_SHOW_FRAME") != "" {
				t.Log("\n" + strings.ReplaceAll(frame, "\r", ""))
			}
		}
	}
}

func TestAgentsStayGroupedByRepository(t *testing.T) {
	v := sampleView()
	var ids string
	for _, it := range v.snap.Attention {
		ids += it.ID
	}
	if ids != "acb" {
		t.Fatalf("order = %s, want acb", ids)
	}
	if got := nextWaiting(v.snap.Attention, 0); got != 2 {
		t.Errorf("next waiting = %d, want 2", got)
	}
	v.selected = 2
	v.show(fleet.Snapshot{Attention: v.snap.Attention[1:]})
	if v.item().ID != "b" {
		t.Errorf("selection moved to %s", v.item().ID)
	}
}

func TestDiffLinesNumberBothSides(t *testing.T) {
	lines, files := diffLines(sampleView().diff, 80)
	got := strings.Join(lines, "\n")
	if len(files) != 1 || files[0] != (fileChange{"src/session.ts", 2, 1}) {
		t.Errorf("files = %v", files)
	}
	for _, want := range []string{"src/session.ts", "+2", "−1", "39 unmodified lines", "   41 -   throw", "   41 +   throw", "   42 +", "   43"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "index 1..2") {
		t.Error("git headers should be dropped")
	}
}

func TestReplyEditing(t *testing.T) {
	v := sampleView()
	v.startReply()
	if !v.typing {
		t.Fatal("r should start a reply")
	}
	v.edit([]byte("Back to\rwhere they wäre"))
	if string(v.draft) != "Back to where they wäre" || !v.typing {
		t.Fatalf("a paste must not send: %q typing=%v", string(v.draft), v.typing)
	}
	v.edit([]byte{127})
	v.edit([]byte("\033[A"))
	if string(v.draft) != "Back to where they wär" {
		t.Errorf("draft = %q", string(v.draft))
	}
	if !v.edit([]byte{13}) {
		t.Error("Enter should send")
	}
	v.draft = nil
	v.typing = true
	if v.edit([]byte{13}) {
		t.Error("an empty reply must not send")
	}
}

func TestAgentTextCannotControlTheTerminal(t *testing.T) {
	v := sampleView()
	v.snap.Attention[0].LastMessage = "hi \033]52;c;ZXZpbA==\a\033[2Jthere"
	v.snap.Attention[0].Title = "\033[31mred"
	v.log = "\033[2J"
	v.diff = "diff --git a/x b/x\n@@ -1 +1 @@\n+\033[2Jx\n"
	frame := v.frame(140, 40)
	if strings.Contains(frame, "\033]") || strings.Contains(frame, "\033[2J") || strings.Contains(frame, "\033[31mred") {
		t.Errorf("escape codes from an agent reached the terminal: %q", frame)
	}
}

func TestWrapKeepsLongWordsInside(t *testing.T) {
	for _, l := range wrap("  one "+strings.Repeat("x", 50)+" two\n\nthree", 20) {
		if columns(l) > 20 {
			t.Errorf("%q is too wide", l)
		}
	}
}

func TestPromptShowsItsChoicesAndKeys(t *testing.T) {
	v := sampleView()
	it := &v.snap.Attention[0]
	v.selected = 0
	it.Ask = &fleet.Ask{ID: "q", Kind: "question", Questions: []fleet.AskQuestion{
		{Question: "Home or back?", Options: []fleet.AskOption{{Label: "Home"}, {Label: "Back", Description: "Where they were"}}},
		{Question: "Tests too?", Options: []fleet.AskOption{{Label: "Yes"}, {Label: "No"}}},
	}}
	if s := strings.Join(v.askLines(it, 80), "\n"); !strings.Contains(s, "Home or back?") || !strings.Contains(s, "Where they were") || strings.Contains(s, "Tests too?") {
		t.Fatalf("one question at a time:\n%s", s)
	}
	if !v.answerKey(it, '2') || v.picks["Home or back?"] != "Back" {
		t.Fatalf("picks = %v", v.picks)
	}
	if s := strings.Join(v.askLines(it, 80), "\n"); !strings.Contains(s, "Tests too?") {
		t.Fatalf("should move on:\n%s", s)
	}
	if v.answerKey(it, '7') || v.answerKey(it, 'j') {
		t.Error("other keys keep their meaning")
	}
	it.Ask = &fleet.Ask{ID: "p", Kind: "permission", Title: "Run this command?", Detail: "rm -rf build"}
	if s := strings.Join(v.askLines(it, 80), "\n"); !strings.Contains(s, "rm -rf build") || strings.Contains(s, "Always") {
		t.Fatalf("permission:\n%s", s)
	}
	if v.answerKey(it, 'A') {
		t.Error("there is no rule to save")
	}
}

func TestAskingDispatchForHelpStartsNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KITH_STATE_DIR", dir)
	for _, args := range [][]string{{"dispatch", "help"}, {"dispatch"}} {
		if code := run(args); code != 0 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("started something: %v", left)
	}
}

func TestStoppedFleetDoesNotSayNothingIsRunning(t *testing.T) {
	v := &fleetView{offline: true}
	if f := v.frame(100, 24); !strings.Contains(f, "Fleet isn't running") || !strings.Contains(f, "kith install") || strings.Contains(f, "No agents running") {
		t.Errorf("frame = %q", f)
	}
}

// taskView is a finished task after a second turn, as a real one left it.
func taskView() *fleetView {
	v := &fleetView{}
	v.show(fleet.Snapshot{Headline: "One is ready to land.", Attention: []fleet.Item{{
		ID: "r1", RunID: "r1", Client: "claude", Title: "Add a JSON function in export/json.go that writes the reports…", RepoName: "reports", RepoRoot: "/r",
		State: moduleapi.StateReadyToMerge, RunStatus: fleet.RunReadyToMerge, Subtitle: "Passed make test", Added: 2, Removed: 1, ReplyVia: fleet.ReplyFollowUp, PID: 99320,
		Landing: &fleet.Landing{Target: "main", Clean: true, Summary: "Lands cleanly on main"},
	}}})
	v.diff = sampleView().diff
	v.history = []proc.HistoryEntry{
		{Who: "you", Text: "Add a JSON function"}, {Who: "agent", Text: "First answer"}, {Who: "failed", Text: "make test", Steps: []string{"no ExampleJSON"}},
		{Who: "you", Text: "fix it"}, {Who: "agent", Text: "Added `ExampleJSON`"}, {Who: "passed", Text: "make test"},
	}
	return v
}

func inOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		at := strings.Index(text, p)
		if at < 0 {
			t.Fatalf("missing %q, or out of order, in\n%s", p, text)
		}
		text = text[at+len(p):]
	}
}

func TestDetailStartsWithWhereItStands(t *testing.T) {
	got := strings.Join(taskView().detail(90), "\n")
	inOrder(t, got, "Ready to land", "Passed make test", "Lands cleanly on main", "Changed 1 file", "src/session.ts", "fix it", "ExampleJSON", "throw redirect", "How it got here", "First answer", "no ExampleJSON")
	if strings.Contains(got, "`") || strings.Contains(got, "pid") {
		t.Errorf("backticks or a stale pid:\n%s", got)
	}
}

func TestLongTurnStillSaysWhatYouAsked(t *testing.T) {
	v := &fleetView{}
	v.show(fleet.Snapshot{Attention: []fleet.Item{{ID: "a", Client: "claude", Title: "Overview", State: moduleapi.StateWorking, RepoName: "r", LastPrompt: "Skip it", Host: moduleapi.HostContext{AppName: "Claude"}}}})
	v.history = []proc.HistoryEntry{{Who: "did", At: 1, Steps: []string{"one", "two", "three", "four", "five"}}}
	got := strings.Join(v.detail(80), "\n")
	inOrder(t, got, "You", "Skip it", "Did 5 steps", "one")
	if strings.Contains(got, "r  Claude") {
		t.Errorf("says Claude twice:\n%s", got)
	}
}

func TestMessageLeavesTheKeysAndGoesWhenItStopsBeingTrue(t *testing.T) {
	v := taskView()
	it := v.item()
	it.RunStatus, it.State = fleet.RunRunning, moduleapi.StateWorking
	v.say(ansiYellow, cantLand(it))
	if f := v.frame(120, 30); !strings.Contains(f, "Claude is still on it") || !strings.Contains(f, "all keys") || !strings.Contains(f, "stop") {
		t.Errorf("a message must not hide the keys:\n%s", f)
	}
	v.show(fleet.Snapshot{Attention: []fleet.Item{*it}})
	if v.banner == "" {
		t.Error("nothing changed, so the message should stay")
	}
	v.show(taskView().snap)
	if v.banner != "" {
		t.Errorf("it's ready now, but this still says %q", v.banner)
	}
}

func TestSecondPressOnlyCountsWhileItsMessageShows(t *testing.T) {
	v := taskView()
	v.confirm("x", "r1", "Press x again")
	if v.armed != "xr1" {
		t.Fatalf("armed = %q", v.armed)
	}
	v.bannerAt = time.Now().Add(-2 * messageFor)
	v.show(v.snap)
	if v.armed != "" || v.banner != "" {
		t.Errorf("armed = %q with message %q", v.armed, v.banner)
	}
}

func TestConflictsShowInTheListWithAWayOut(t *testing.T) {
	for _, c := range []struct {
		landing      fleet.Landing
		list, detail string
		lands        bool
	}{
		{fleet.Landing{Target: "main", Kind: "ahead", Fix: "tell", Tell: "Read it", Summary: "On course to conflict"}, "Heading for a conflict", "Tell Claude about it", true},
		{fleet.Landing{Target: "main", Kind: "moved", Fix: "update", Summary: "main has moved on"}, "Conflicts with main", "Have Claude fix it", false},
		{fleet.Landing{Target: "main", Kind: "local", Summary: "Can't land yet"}, "Your own changes are in the way", "Can't land yet", false},
	} {
		v := taskView()
		v.item().Landing = &c.landing
		if got := strings.Join(v.list(60, 10), "\n"); !strings.Contains(got, c.list) || strings.Contains(got, "Ready to land") != c.lands {
			t.Errorf("%s list:\n%s", c.landing.Kind, got)
		}
		if got := strings.Join(v.detail(90), "\n"); !strings.Contains(got, c.detail) {
			t.Errorf("%s detail:\n%s", c.landing.Kind, got)
		}
		if canLand(v.item()) != c.lands || strings.Contains(v.footer(160), "land"+ansiReset) != c.lands {
			t.Errorf("%s: land offered wrongly: %s", c.landing.Kind, v.footer(160))
		}
	}
}

func TestInputReadsKeysWheelAndClicks(t *testing.T) {
	for in, want := range map[string]input{
		"l": {key: 'l'}, "xx": {key: 'x'}, "\033": {key: 27}, "\033[A": {key: 'k', seq: "up"}, "\033OB": {key: 'j', seq: "down"}, "\033[Z": {seq: "backtab"}, "\033[3~": {seq: "delete"}, "\033[6~": {key: 'J'},
		"\033[<65;90;10M": {wheel: 3}, "\033[<64;90;10M": {wheel: -3}, "\033[<0;12;5M": {click: true, x: 12, y: 5}, "\033[<0;12;5m": {}, "\033[1;5C": {seq: "right"}, "\033[": {},
	} {
		if got, rest := nextInput([]byte(in)); got != want || len(rest) != 0 {
			t.Errorf("%q = %+v, rest %q", in, got, rest)
		}
	}
	if _, rest := nextInput([]byte("\033[B\033[B")); string(rest) != "\033[B" {
		t.Errorf("rest = %q", rest)
	}
}

func TestLongReplyIsShownWhole(t *testing.T) {
	v := taskView()
	v.startReply()
	v.draft = []rune("start " + strings.Repeat("word ", 60) + "end")
	f := v.frame(100, 30)
	if n := len(strings.Split(f, "\r\n")); n != 30 || !strings.Contains(f, "start") || !strings.Contains(f, "end") {
		t.Errorf("%d lines:\n%s", n, f)
	}
	v.typing, v.help = false, true
	if f := v.frame(100, 40); !strings.Contains(f, "Hand off a new one") || len(strings.Split(f, "\r\n")) != 40 {
		t.Errorf("help:\n%s", f)
	}
}
