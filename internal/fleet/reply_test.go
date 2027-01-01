package fleet

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/hook"
	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestFollowUpContinuesInSameWorktree(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"abc-1\"}'\nprintf '%s\\n' \"$*\" >> src/calls.txt\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	_, svc, repoDir := startSafetyFleet(t)
	r, err := svc.EnqueueRun(DispatchRequest{RepoDir: repoDir, Prompt: "first ask", Runner: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	first := waitStatus(t, svc, r.ID, RunReadyToMerge)
	if err := svc.FollowUpRun(r.ID, "now rename it"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err == nil {
		t.Fatal("landed while a follow-up was queued")
	}
	second := waitRun(t, svc, r.ID, "ready again", func(r *RunRecord) bool { return r.Turns == 1 && r.Status == RunReadyToMerge })
	if second.WorktreePath != first.WorktreePath || second.Branch != first.Branch {
		t.Fatalf("moved: %+v then %+v", first, second)
	}
	calls, _ := os.ReadFile(filepath.Join(second.WorktreePath, "src", "calls.txt"))
	if !strings.Contains(string(calls), "first ask") || !strings.Contains(string(calls), "now rename it") || !strings.Contains(string(calls), "--resume abc-1") {
		t.Fatalf("calls:\n%s", calls)
	}
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "src", "calls.txt")); err != nil {
		t.Fatal("both turns should have landed")
	}
}

// The outcome shows a moment before the worker is done with the run. Acting right then has to work.
func TestActingTheMomentATaskFinishes(t *testing.T) {
	fakeProgram(t, "claude", "echo '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"abc-1\"}'\necho x >> src/a.txt\n")
	_, svc, repoDir := startSafetyFleet(t)
	r, err := svc.EnqueueRun(DispatchRequest{RepoDir: repoDir, Prompt: "first ask", Runner: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, svc, r.ID, RunReadyToMerge)
	svc.letGo(r.ID)
	hold := func() {
		done := make(chan struct{})
		svc.mu.Lock()
		svc.activeCancels[r.ID], svc.activeDone[r.ID] = func() {}, done
		svc.mu.Unlock()
		time.AfterFunc(200*time.Millisecond, func() {
			svc.mu.Lock()
			delete(svc.activeCancels, r.ID)
			delete(svc.activeDone, r.ID)
			svc.mu.Unlock()
			close(done)
		})
	}
	hold()
	if err := svc.FollowUpRun(r.ID, "now rename it"); err != nil {
		t.Fatalf("reply: %v", err)
	}
	svc.triggerSchedule()
	waitRun(t, svc, r.ID, "ready again", func(r *RunRecord) bool { return r.Turns == 1 && r.Status == RunReadyToMerge })
	svc.letGo(r.ID)
	hold()
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err != nil {
		t.Fatalf("land: %v", err)
	}
}

func TestReplyReachesAgentOnce(t *testing.T) {
	core, svc, repoDir := startSafetyFleet(t)
	run := func(phase, extra string) string {
		var out bytes.Buffer
		hook.Run(hook.Options{Phase: phase, Client: "claude", RepoDir: repoDir, SocketPath: svc.coreSock, Stdout: &out,
			Stdin: strings.NewReader(`{"session_id":"s-1","tool_name":"Edit","tool_input":{"file_path":"` + repoDir + `/src/a.txt"}` + extra + `}`)})
		return out.String()
	}
	send := func(text string) {
		t.Helper()
		if err := core.Engine().SetSessionMessage("s-1", text); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KITH_AGENT_ID", "")
	send("use tabs")
	if out := run("post", `,"agent_id":"sub-9"`); strings.Contains(out, "use tabs") {
		t.Fatal("a subagent took the message")
	}
	if out := run("post", ""); !strings.Contains(out, "use tabs") || !strings.Contains(out, "additionalContext") {
		t.Fatalf("not delivered: %q", out)
	}
	if out := run("post", "") + run("stop", ""); strings.Contains(out, "use tabs") {
		t.Fatal("delivered twice")
	}
	send("one more thing")
	if out := run("stop", ""); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "one more thing") {
		t.Fatalf("stop should carry on: %q", out)
	}
	send("never mind")
	send("")
	if out := run("post", ""); strings.Contains(out, "never mind") {
		t.Fatal("withdrawn message was delivered")
	}
	if left := core.Engine().SessionMessages(); len(left) != 0 {
		t.Fatalf("left %+v", left)
	}
}

func TestReplyRoute(t *testing.T) {
	for _, c := range []struct {
		it   Item
		want string
	}{
		{Item{Client: "claude", Wired: true, SessionKey: "s", State: moduleapi.StateWorking}, ReplyNextStep},
		{Item{Client: "claude", Wired: true, SessionKey: "s", State: moduleapi.StateNeedsInput}, ReplyPaste},
		{Item{Client: "claude", SessionKey: "s", State: moduleapi.StateWorking}, ReplyPaste},
		{Item{Client: "codex", Wired: true, State: moduleapi.StateWorking}, ReplyPaste},
		{Item{Client: "codex", RunID: "r", RunStatus: RunReadyToMerge, Branch: "b", State: moduleapi.StateReadyToMerge}, ReplyFollowUp},
		{Item{Client: "claude", RunID: "r", RunStatus: RunRunning, Branch: "b", State: moduleapi.StateWorking}, ""},
		{Item{Client: "claude", Wired: true, SessionKey: "s", State: moduleapi.StateIdle, canWake: true}, ReplyWake},
		{Item{Client: "claude", SessionKey: "s", State: moduleapi.StateNeedsInput, Ask: &Ask{}}, ReplyAnswer},
	} {
		if c.it.setReplyRoute(); c.it.ReplyVia != c.want {
			t.Errorf("%+v: got %q, want %q", c.it, c.it.ReplyVia, c.want)
		}
	}
}
