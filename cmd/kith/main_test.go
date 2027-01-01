package main

import (
	"slices"
	"testing"
)

func TestGlobalFlagsStayOutOfTheCommand(t *testing.T) {
	got := withGlobalFlags([]string{"--session", "a", "--", "echo", "hi"}, []string{"--repo", "/r"})
	if want := []string{"--session", "a", "--repo", "/r", "--", "echo", "hi"}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := withGlobalFlags([]string{"clear", "x"}, []string{"--repo", "/r"}); !slices.Equal(got, []string{"clear", "x", "--repo", "/r"}) {
		t.Fatalf("got %q", got)
	}
}

func TestHelpSucceeds(t *testing.T) {
	for _, args := range [][]string{{"status", "--help"}, {"commit", "-h"}, {"handoff", "--help"}, {"--repo", "/nowhere", "gc", "--help"}} {
		if code := run(args); code != 0 {
			t.Errorf("kith %q exited %d", args, code)
		}
	}
	if code := run([]string{"status", "--no-such-flag"}); code != 2 {
		t.Errorf("a wrong flag exited %d", code)
	}
	if asksForHelp([]string{"--", "ls", "--help"}) {
		t.Error("--help after -- belongs to the other command")
	}
}
