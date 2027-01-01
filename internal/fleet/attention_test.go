package fleet

import (
	"testing"

	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestOneAgentInTwoReposIsOneRow(t *testing.T) {
	agent := moduleapi.DiscoveredAgent{Client: "claude", PID: 7, RepoRoot: "/r/app", SessionKey: "k", SessionName: "Fix login",
		ActivityState: moduleapi.StateWorking, ActivityDetail: "Run the tests", LastActivityAt: 100}
	rows := func() []Item {
		return []Item{
			{ID: "b", RepoName: "notes", RepoRoot: "/r/notes", State: moduleapi.StateIdle, LockedFiles: []string{"a.md"}},
			{ID: "a", RepoName: "app", RepoRoot: "/r/app", State: moduleapi.StateNeedsInput, StateDetail: "Allow rm?", LockedFiles: []string{"x.go"}},
		}
	}
	got := mergeAgentRows(agent, rows(), map[string]int64{"a": 50, "b": 80})
	if got.Title != "Fix login" || got.RepoName != "app" || len(got.Places) != 2 || got.State != moduleapi.StateWorking {
		t.Fatalf("merged row: %+v", got)
	}
	if len(got.LockedFiles) != 2 || got.LockedFiles[1] != "notes/a.md" {
		t.Fatalf("locks: %v", got.LockedFiles)
	}
	if got = mergeAgentRows(agent, rows(), map[string]int64{"a": 90, "b": 80}); got.State != moduleapi.StateNeedsInput || got.Subtitle != "Allow rm?" {
		t.Fatalf("a newer permission prompt was hidden: %+v", got)
	}
}

func TestHeadline(t *testing.T) {
	for want, c := range map[string]StateCounts{
		"No agents running.":                       {},
		"One is waiting for you, two are working.": {NeedsInput: 1, Working: 2, Idle: 1},
		"Three are finished.":                      {Idle: 3},
		"One is stuck, one is ready to land.":      {Blocked: 1, ReadyToMerge: 1},
		"One is working, one is in line.":          {Working: 1, Queued: 1, Idle: 2},
		"12 are working.":                          {Working: 12},
	} {
		if got := Headline(c); got != want {
			t.Errorf("%+v: %q, want %q", c, got, want)
		}
	}
}
