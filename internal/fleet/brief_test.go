package fleet

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/store"
)

// An agent told that its own files are locked by someone else refuses to do the task.
func TestPromptDoesNotCallItsOwnLockAPeers(t *testing.T) {
	rec := RunRecord{Prompt: "Fix it", SessionID: "claude-me", ScopeGlobs: []string{"export/**"}}
	mine := store.LockRecord{OwnerSessionID: "claude-me", Pattern: "export/**"}
	theirs := store.LockRecord{OwnerSessionID: "codex-other", Pattern: "web/**"}

	alone := buildDispatchedPrompt(rec, engine.RepoStatus{Locks: []store.LockRecord{mine}})
	if strings.Contains(alone, "do not edit") || !strings.Contains(alone, "Reserved for you, so edit these freely and nothing outside them: export/**") {
		t.Errorf("its own lock reads as someone else's:\n%s", alone)
	}
	both := buildDispatchedPrompt(rec, engine.RepoStatus{Locks: []store.LockRecord{mine, theirs}})
	if !strings.Contains(both, "Locked by other agents (do not edit): web/**\n") {
		t.Errorf("another agent's lock is missing:\n%s", both)
	}
	rec.ScopeGlobs = nil
	if got := buildDispatchedPrompt(rec, engine.RepoStatus{Locks: []store.LockRecord{{OwnerSessionID: "claude-me", Pattern: "**"}}}); got != "Fix it" {
		t.Errorf("a task with the whole repo needs no briefing, got:\n%s", got)
	}
}

// The agent may run the check Fleet will run anyway, and nothing wider.
func TestClaudeMayRunItsOwnCheck(t *testing.T) {
	fakeProgram(t, "claude", "exit 0")
	allowed := func(check string) []string {
		argv, _, err := BuildRunnerCommand("claude", RunSpec{FullPrompt: "x", VerifyCmd: check})
		if err != nil {
			t.Fatal(err)
		}
		at := slices.Index(argv, "--allowedTools")
		return argv[at+1 : slices.Index(argv, "--permission-mode")]
	}
	if got := allowed("go test ./..."); !slices.Equal(got, []string{"mcp__kith__kith_brief", "Bash(go test ./...)"}) {
		t.Errorf("allowed %q", got)
	}
	for _, wide := range []string{"", "make *", "make test:*", "a), Bash(b"} {
		if got := allowed(wide); len(got) != 1 {
			t.Errorf("%q allowed %q", wide, got)
		}
	}
}

func TestShortenedTextEndsOnAWholeWord(t *testing.T) {
	for in, want := range map[string]string{
		"A report whose name contains a comma or a quote breaks the CSV: the columns shift": "A report whose name contains a comma or a quote breaks the…",
		"Short":                 "Short",
		strings.Repeat("x", 70): strings.Repeat("x", 61) + "…",
	} {
		if got := firstLine(in, 64); got != want {
			t.Errorf("firstLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// The check runs after the agent has stopped, so only Fleet can tell it what went wrong.
func TestAgentIsToldAboutTheCheck(t *testing.T) {
	rec := RunRecord{Prompt: "Add JSON", Runner: "claude", VerifyCmd: "sh check.sh", LogPath: filepath.Join(t.TempDir(), "log")}
	if got := buildDispatchedPrompt(rec, engine.RepoStatus{}); !strings.Contains(got, "Kith checks your work with: sh check.sh") {
		t.Errorf("the prompt doesn't name the check:\n%s", got)
	}
	log := func(end string) {
		said := `{"type":"assistant","message":{"content":[{"type":"text","text":"Done"}]}}`
		if err := os.WriteFile(rec.LogPath, []byte(said+"\n\n"+checkStart+"sh check.sh):\nok  pkg\nno ExampleJSON\n"+end+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log(checkFailed)
	if got := failedCheck(rec); !strings.Contains(got, "`sh check.sh`, and it failed:\n\nok  pkg\nno ExampleJSON") {
		t.Errorf("failedCheck = %q", got)
	}
	log(checkPassed)
	if got := failedCheck(rec); got != "" {
		t.Errorf("a passed check was reported as %q", got)
	}
}

func TestLandedCommitCarriesTheWholeRequest(t *testing.T) {
	prompt := "Add a Currency field to Report, right after Name, and a currency column to the CSV."
	rec := RunRecord{Title: shortTitle(prompt, 64), Prompt: prompt}
	if rec.Title != "Add a Currency field to Report, right after Name…" {
		t.Errorf("title = %q", rec.Title)
	}
	want := "Add a Currency field to Report, right after Name\n\nAdd a Currency field to Report, right after Name, and a currency column\nto the CSV."
	if got := commitMessage(rec); got != want {
		t.Errorf("message = %q", got)
	}
	for _, r := range []RunRecord{{Title: "Fix login", Prompt: "Fix login"}, {Title: "My own title…", Prompt: "Something else"}} {
		if got := commitMessage(r); got != r.Title {
			t.Errorf("message = %q, want the title %q", got, r.Title)
		}
	}
}

func TestSettlingAConflictReadsAsWhatYouAsked(t *testing.T) {
	rec := RunRecord{Prompt: "Add JSON", FollowUp: "main has moved on since you started, and it conflicts", CatchUp: true}
	if got := rec.asked(); got != "Sort out the conflict with main" {
		t.Errorf("asked = %q", got)
	}
	rec.CatchUp = false
	rec.FollowUp = ""
	if got := rec.asked(); got != "Add JSON" {
		t.Errorf("asked = %q", got)
	}
}

// Before a task has its own worktree, the repository's checkout holds your work and not the task's.
func TestStartingTaskIsOneRowWithoutYourChanges(t *testing.T) {
	ws := &engine.WorkspaceStatus{Repos: []engine.RepoStatus{{CheckoutRoot: "/r", Sessions: []store.SessionRecord{{ID: "claude-new", Client: "claude", PID: os.Getpid()}}}}}
	snap := DeriveSnapshot(ws, []RunRecord{{ID: "r1", Runner: "claude", Title: "Tidy up", RepoRoot: "/r", Status: RunRunning}}, nil, engine.SessionLive{})
	if len(snap.Attention) != 1 || snap.Attention[0].RunID != "r1" {
		t.Fatalf("rows = %+v", snap.Attention)
	}
	if got := snap.Attention[0].CheckoutPath; got != "" {
		t.Errorf("its changes would be read from %s", got)
	}
}
