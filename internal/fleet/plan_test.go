package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/connorhriley/kith/internal/engine"
)

func TestPlanKnowsTheRepoAndWhoIsInIt(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	for name, body := range map[string]string{
		"go.mod": "module x\n", "Makefile": "all:\n\ntest:\n\tgo test\n", "package.json": `{"scripts":{"lint":"eslint"}}`, "pnpm-lock.yaml": "",
		"src/auth/a.go": "a", "src/auth/b.go": "b", "docs/x.md": "x", "top.txt": "t",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-qm", "files")
	var claim engine.ClaimResponse
	if err := svc.client.Call("claim", engine.ClaimRequest{RepoDir: dir, SessionID: "cursor-1", Client: "cursor", PID: os.Getpid(), Patterns: []string{"src/auth/a.go"}}, &claim); err != nil || !claim.OK {
		t.Fatalf("%+v %v", claim, err)
	}

	p, err := svc.PlanDispatch(dir, []string{"docs/**"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Checks, "|"); got != "make test|go test ./...|pnpm lint" {
		t.Errorf("checks = %s", got)
	}
	who := map[string]string{}
	for _, place := range p.Places {
		who[place.Name] = place.Who
	}
	if _, ok := who["docs"]; !ok || who["docs"] != "" || who["src/auth"] == "" || strings.Contains(who["src/auth"], "cursor-1") {
		t.Errorf("places = %+v", p.Places)
	}
	if p.Wait != "" {
		t.Errorf("docs are free, but: %s", p.Wait)
	}
	if p, _ = svc.PlanDispatch(dir, []string{"src/**"}); !strings.Contains(p.Wait, "which has src/auth/a.go") {
		t.Errorf("wait = %q", p.Wait)
	}
}

func TestRunHistoryReadsLikeASession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	log := strings.Join([]string{
		"[kith-fleet] run=r1 runner=codex", "[kith-fleet] title=Fix it", "", "Reading additional input from stdin. Close stdin to start the turn.", "2027-01-01T11:04:16Z ERROR codex_core: noise",
		`{"type":"thread.started","thread_id":"t"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"On it.\n\nFirst the parser."}}`,
		`{"type":"item.completed","item":{"type":"command_execution","command":"/bin/zsh -lc 'go build'"}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"a.go"}},{"type":"text","text":"Done."}]}}`,
		`{"type":"turn.completed"}`,
		"[kith-fleet] verify (go test ./...):", "--- FAIL: TestX", "", "[kith-fleet] check failed",
		"", "[you] Try again", "with the other parser", "", `{"type":"item.completed","item":{"type":"agent_message","text":"Fixed."}}`,
		"[kith-fleet] verify (go test ./...):", "ok", "[kith-fleet] check passed",
	}, "\n")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range runHistory(RunRecord{Runner: "codex", Prompt: "Fix it", LogPath: path}) {
		got = append(got, e.Who+":"+e.Text+"["+strings.Join(e.Steps, ";")+"]")
	}
	want := []string{"you:Fix it[]", "agent:On it.\n\nFirst the parser.[]", "did:[Running go build;Editing a.go]", "agent:Done.[]", "failed:go test ./...[--- FAIL: TestX]",
		"you:Try again\nwith the other parser[]", "agent:Fixed.[]", "passed:go test ./...[ok]"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s", strings.Join(got, "\n"))
	}
}

func TestPlanAndRunAgreeOnTheBranch(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	gitRun(t, dir, "checkout", "-q", "-b", "develop")
	wt := filepath.Join(t.TempDir(), "side")
	gitRun(t, dir, "worktree", "add", "-q", "-b", "side", wt)
	for _, from := range []string{dir, wt} {
		p, err := svc.PlanDispatch(from, nil)
		if err != nil || p.Branch != "develop" {
			t.Fatalf("from %s: plan says %q, %v", from, p.Branch, err)
		}
		r := enqueue(t, svc, DispatchRequest{RepoDir: from, CustomCmd: "echo " + filepath.Base(from) + " > src/a.txt"})
		waitStatus(t, svc, r.ID, RunReadyToMerge)
		res, err := svc.LandRun(LandRequest{RunID: r.ID})
		if err != nil || res["targetBranch"] != "develop" {
			t.Fatalf("from %s: landed on %v, %v", from, res["targetBranch"], err)
		}
	}
}

func TestPlanSurvivesHalfTypedScopes(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, CustomCmd: "sleep 20", ScopeGlobs: []string{"src/**"}})
	waitRun(t, svc, r.ID, "started", started)
	for _, typed := range []string{"src/{a", "[", "{{{", "..", strings.Repeat("a/", 4000), "**/**/**/{a,b}{c,d}{e,f}{g,h}{i,j}{k,l}{m,n}{o,p}{q,r}"} {
		if _, err := svc.PlanDispatch(dir, []string{typed}); err != nil {
			t.Errorf("%.20q: %v", typed, err)
		}
	}
	if p, _ := svc.PlanDispatch(dir, []string{" ./src/a.txt "}); p.Wait == "" {
		t.Error("the scheduler would make this wait, but the plan says it starts now")
	}
}

func TestBusyFoldersFollowTheWork(t *testing.T) {
	_, _, dir := startSafetyFleet(t)
	put := func(name string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"old/a", "old/b", "old/c", "old/keep"} {
		put(f)
		gitRun(t, dir, "add", ".")
		gitRun(t, dir, "commit", "-qm", f)
	}
	gitRun(t, dir, "rm", "-q", "old/a", "old/b", "old/c")
	put("internal/x/new.go")
	got := busyFolders(dir)
	if len(got) == 0 || got[0].Name != "internal/x" {
		t.Errorf("uncommitted work should lead: %+v", got)
	}
	for _, p := range got {
		if p.Name == "old" && p.Changes != 1 {
			t.Errorf("deleted files still count: %+v", p)
		}
	}
}

func TestPlanOutsideGitSaysWhy(t *testing.T) {
	_, svc, _ := startSafetyFleet(t)
	if _, err := svc.PlanDispatch(t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "isn't a git repository") {
		t.Fatalf("got %v", err)
	}
}

// A task starts from the last commit. The warning has to match what its worktree really lacks.
func TestPlanSaysWhatATaskWontSee(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "clean")
	left := func() string {
		t.Helper()
		p, err := svc.PlanDispatch(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.LeftOut
	}
	if got := left(); got != "" {
		t.Errorf("nothing is uncommitted, but the plan says %q", got)
	}
	put := func(name string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("src/a.txt")
	if got := left(); !strings.Contains(got, "the file that has changed") {
		t.Errorf("one changed file: %q", got)
	}
	put("fresh/one.txt")
	put("fresh/two.txt")
	if got := left(); !strings.Contains(got, "the 3 files") {
		t.Errorf("an edit and two new files: %q", got)
	}
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, CustomCmd: "test ! -e fresh && echo done > src/b.txt"})
	waitStatus(t, svc, r.ID, RunReadyToMerge)
}
