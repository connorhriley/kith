package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHooksInsideKithRunUseTheRunSession(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	begin, err := eng.HandleBeginWork(BeginWorkRequest{RepoDir: repoDir, Client: "run", PID: os.Getpid(), Title: "Refresh"})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(repoDir, "src", "a.ts")
	pre := eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: begin.SessionID, PID: os.Getpid(), ToolName: "Edit", FilePath: file})
	if !pre.Allowed || pre.SessionID != begin.SessionID {
		t.Fatalf("hook joined %q, want run session %q", pre.SessionID, begin.SessionID)
	}
	if err := os.WriteFile(file, []byte("export const a = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng.HandlePostHook(PostHookRequest{RepoDir: repoDir, Client: "claude", SessionID: begin.SessionID, PID: os.Getpid(), ToolName: "Edit", FilePath: file})

	peer := PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "peer", PID: os.Getpid(), ToolName: "Edit", FilePath: file}
	if res := eng.HandlePreHook(peer); res.Allowed || !strings.Contains(res.Message, "Refresh") {
		t.Fatalf("peer should be refused with the task title, got %+v", res)
	}
	// A turn ending must not drop claims while the run's task is still open.
	eng.HandleStopHook(StopHookRequest{RepoDir: repoDir, Client: "claude", SessionID: begin.SessionID, PID: os.Getpid()})
	if res := eng.HandlePreHook(peer); res.Allowed {
		t.Fatal("stop hook released the claims of an unfinished run")
	}
	if res := eng.HandleCommit(CommitRequest{RepoDir: repoDir, SessionID: begin.SessionID, Message: "from run"}); !res.OK || len(res.CommittedFiles) != 1 {
		t.Fatalf("commit did not find the run's edits: %+v", res)
	}
	if _, err := eng.HandleFinishWork(FinishWorkRequest{RepoDir: repoDir, SessionID: begin.SessionID}); err != nil {
		t.Fatal(err)
	}
	if res := eng.HandlePreHook(peer); !res.Allowed {
		t.Fatalf("file still claimed after the run finished: %s", res.Message)
	}
}

func TestSlowGitDiffDoesNotStallOtherSessions(t *testing.T) {
	eng, _, repoDir := setupEngineAndRepo(t)
	hook := func(session, file string) PreHookResponse {
		return eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: session, PID: os.Getpid(), ToolName: "Edit", FilePath: filepath.Join(repoDir, "src", file)})
	}
	hook("one", "a.ts")
	hook("two", "b.ts")
	if err := os.WriteFile(filepath.Join(repoDir, "src", "a.ts"), []byte("export const a = 3;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit := exec.Command("git", "commit", "-qam", "move HEAD")
	commit.Dir = repoDir
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}

	// Put a git that hangs on `diff` first in PATH.
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := t.TempDir()
	started := filepath.Join(shim, "diff-started")
	script := "#!/bin/sh\nif [ \"$1\" = diff ]; then : > '" + started + "'; exec sleep 5; fi\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", shim+string(os.PathListSeparator)+path)

	slow := make(chan PreHookResponse, 1)
	go func() { slow <- hook("one", "a.ts") }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("git diff never started")
		}
	}
	// A Bash hook needs no Git process, so only the engine lock could hold it up.
	eng.HandlePreHook(PreHookRequest{RepoDir: repoDir, Client: "claude", SessionID: "new-session", PID: os.Getpid(), ToolName: "Bash", Command: "ls"})
	select {
	case <-slow:
		t.Fatal("another session had to wait for the slow diff to finish")
	default:
	}
	if res := <-slow; !res.Allowed || res.Message != "" {
		t.Fatalf("cut-off diff should allow the edit quietly, got %+v", res)
	}

	// The notice is kept for the next hook, not lost.
	t.Setenv("PATH", path)
	if res := hook("one", "a.ts"); !strings.Contains(res.Message, "HEAD moved") {
		t.Fatalf("HEAD notice was dropped after a timeout: %+v", res)
	}
}
