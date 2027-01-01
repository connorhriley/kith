package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run that fails because its agent is signed out must say so once, and a retry must send the whole task.
func TestSignedOutRunCanBeTriedAgain(t *testing.T) {
	state := t.TempDir()
	t.Setenv("FAKE_STATE", state)
	t.Setenv("CLAUDE_CONFIG_DIR", state)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	fakeProgram(t, "claude", `if [ "$1 $2" = "auth status" ]; then
  [ -f "$FAKE_STATE/in" ] && { echo '{"loggedIn": true, "authMethod": "claude.ai"}'; exit 0; }
  echo '{"loggedIn": false, "authMethod": "none"}'; exit 1
fi
printf '%s\n' "$*" >> "$FAKE_STATE/calls"
echo '{"type":"system","subtype":"init","session_id":"dead-1"}'
if [ ! -f "$FAKE_STATE/in" ]; then
  echo '{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"Failed to authenticate: OAuth session expired and could not be refreshed"}]}}'
  echo '{"type":"result","is_error":true,"result":"Failed to authenticate: OAuth session expired and could not be refreshed"}'
  exit 1
fi
echo done > src/a.txt
`)
	_, svc, dir := startSafetyFleet(t)
	plan, err := svc.PlanDispatch(dir, nil)
	if err != nil || len(plan.SignedOut) == 0 || plan.SignedOut[0].Runner != "claude" || !strings.HasSuffix(plan.SignedOut[0].Command, "/claude' auth login") {
		t.Fatalf("plan = %+v, %v", plan.SignedOut, err)
	}
	r, err := svc.EnqueueRun(DispatchRequest{RepoDir: dir, Prompt: "audit the parser", Runner: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	failed := waitStatus(t, svc, r.ID, RunFailed)
	for _, it := range svc.Snapshot("").Attention {
		if it.RunID == r.ID && (!it.CanRetry || it.SignIn == nil || it.SignIn.Runner != "claude") {
			t.Errorf("row offers no way on: %+v", it)
		}
	}
	for _, e := range runHistory(*failed) {
		if e.Who != "you" {
			t.Errorf("the error shows a second time: %+v", e)
		}
	}
	if err := svc.RetryRun(r.ID); err == nil || !strings.Contains(err.Error(), "still signed out") {
		t.Fatalf("retry while signed out: %v", err)
	}

	if err := os.WriteFile(filepath.Join(state, "in"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.RetryRun(r.ID); err != nil {
		t.Fatal(err)
	}
	done := waitStatus(t, svc, r.ID, RunReadyToMerge)
	if done.WorktreePath != failed.WorktreePath || done.Branch != failed.Branch {
		t.Errorf("moved from %s to %s", failed.WorktreePath, done.WorktreePath)
	}
	raw, _ := os.ReadFile(filepath.Join(state, "calls"))
	if calls := string(raw); strings.Count(calls, "audit the parser") != 2 || strings.Contains(calls, "--resume") {
		t.Errorf("calls:\n%s", calls)
	}
	if err := svc.RetryRun(r.ID); err == nil {
		t.Error("retried a run that had finished")
	}
}

func TestUnclearSignInCountsAsSignedIn(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	for out, want := range map[string]bool{
		`{"loggedIn": false, "authMethod": "none"}`:   true,
		`{"loggedIn": true, "authMethod": "api_key"}`: false,
		`error: unknown command 'auth'`:               false,
		`{}`:                                          false,
	} {
		fakeProgram(t, "claude", "echo '"+strings.ReplaceAll(out, "'", "")+"'; exit 1\n")
		if got := runnerSignedOut("claude"); got != want {
			t.Errorf("%s: signed out = %v", out, got)
		}
	}
	fakeProgram(t, "claude", `echo '{"loggedIn": false, "authMethod": "none"}'`)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "x")
	if runnerSignedOut("claude") {
		t.Error("a gateway token works without signing in")
	}
}
