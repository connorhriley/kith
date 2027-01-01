package fleet

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
)

// fakeProgram puts a shell script called name first on PATH.
func fakeProgram(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func waitLanding(t *testing.T, svc *Service, runID, what string) *Item {
	t.Helper()
	var last *Landing
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		snap := svc.Snapshot("")
		svc.attachLanding(snap.Attention)
		for i := range snap.Attention {
			if it := &snap.Attention[i]; it.RunID == runID && it.Landing != nil {
				if last = it.Landing; strings.Contains(last.Summary, what) {
					return it
				}
			}
		}
	}
	t.Fatalf("outlook never said %q, last was %+v", what, last)
	return nil
}

// Two tasks edit the same line. Fleet must see it coming, and sort it out once the first has landed.
func TestLandingForecastAndCatchUp(t *testing.T) {
	fakeProgram(t, "claude", `case "$*" in
*"moved on since you started"*)
  grep -q '<<<<<<<' src/a.txt || { echo "no conflict to resolve"; exit 3; }
  case "$FAKE_GIVE_UP" in 1) echo junk > leftover.txt ;; *) printf 'first and second\n' > src/a.txt ;; esac ;;
*) printf 'second\n' > src/a.txt ;;
esac
echo '{"type":"result","session_id":"s1","result":"done"}'
`)
	_, svc, dir := startSafetyFleet(t)
	first := enqueue(t, svc, DispatchRequest{RepoDir: dir, Title: "First", CustomCmd: "echo first > src/a.txt", Parallel: true})
	waitStatus(t, svc, first.ID, RunReadyToMerge)
	waitLanding(t, svc, first.ID, "Lands cleanly on main")

	second, err := svc.EnqueueRun(DispatchRequest{RepoDir: dir, Title: "Second", Prompt: "write second", Runner: "claude", VerifyCmd: "grep -q second src/a.txt", Parallel: true})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, svc, second.ID, RunReadyToMerge)
	if it := waitLanding(t, svc, second.ID, "conflict with “First” in src/a.txt"); it.Landing.Kind != "ahead" {
		t.Fatalf("it would still land now: %+v", it.Landing)
	}
	waitLanding(t, svc, first.ID, "conflict with “Second” in src/a.txt")

	if _, err := svc.LandRun(LandRequest{RunID: first.ID}); err != nil {
		t.Fatal(err)
	}
	it := waitLanding(t, svc, second.ID, "main has moved on")
	if it.Landing.Fix != "update" || it.Landing.Kind != "moved" || !slices.Equal(it.Landing.Files, []string{"src/a.txt"}) {
		t.Fatalf("no way to fix it: %+v", it.Landing)
	}

	// An agent that gives up must leave the task as it was.
	t.Setenv("FAKE_GIVE_UP", "1")
	if err := svc.CatchUpRun(second.ID); err != nil {
		t.Fatal(err)
	}
	rec := waitStatus(t, svc, second.ID, RunNeedsReview)
	if raw, _ := os.ReadFile(filepath.Join(rec.WorktreePath, "src", "a.txt")); string(raw) != "second\n" || merging(rec.WorktreePath) || !strings.Contains(rec.StatusDetail, "src/a.txt") {
		t.Fatalf("left %q, merging=%v, %q", raw, merging(rec.WorktreePath), rec.StatusDetail)
	}
	if _, err := os.Stat(filepath.Join(rec.WorktreePath, "leftover.txt")); err == nil {
		t.Fatal("a failed catch-up left files behind")
	}

	// Work a failed turn never committed must survive giving up, too.
	if err := os.WriteFile(filepath.Join(rec.WorktreePath, "src", "a.txt"), []byte("second, improved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.CatchUpRun(second.ID); err != nil {
		t.Fatal(err)
	}
	waitRun(t, svc, second.ID, "given up again", func(r *RunRecord) bool { return r.Status == RunNeedsReview && r.Turns == 2 })
	if raw, _ := os.ReadFile(filepath.Join(rec.WorktreePath, "src", "a.txt")); string(raw) != "second, improved\n" {
		t.Fatalf("uncommitted work became %q", raw)
	}

	t.Setenv("FAKE_GIVE_UP", "")
	if err := svc.CatchUpRun(second.ID); err != nil {
		t.Fatal(err)
	}
	rec = waitStatus(t, svc, second.ID, RunReadyToMerge)
	waitLanding(t, svc, second.ID, "Lands cleanly on main")
	if h := runHistory(*rec); rec.asked() != "Sort out the conflict with main" || !slices.ContainsFunc(h, func(e proc.HistoryEntry) bool { return e.Who == "you" && e.Text == rec.asked() }) {
		t.Errorf("asked %q, history %+v", rec.asked(), h)
	}
	if _, err := svc.LandRun(LandRequest{RunID: second.ID}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "src", "a.txt")); string(raw) != "first and second\n" {
		t.Fatalf("main has %q", raw)
	}
}

func TestLandedHistoryKeepsTheWholeRequest(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, Prompt: "Add a Currency field to Report, right after Name, and a currency column to the CSV.", CustomCmd: "echo one > src/a.txt"})
	waitStatus(t, svc, r.ID, RunReadyToMerge)
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err != nil {
		t.Fatal(err)
	}
	out, err := worktreeGit(dir, "log", "-1", "--format=%s|%b")
	if err != nil || !strings.HasPrefix(out, "Add a Currency field to Report, right after Name|Add a") || !strings.Contains(out, "to the CSV.") {
		t.Fatalf("commit says %q (%v)", out, err)
	}
}

func TestForecastSeesYourUncommittedWork(t *testing.T) {
	_, svc, dir := startSafetyFleet(t)
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, Title: "One", CustomCmd: "echo one > src/a.txt"})
	waitStatus(t, svc, r.ID, RunReadyToMerge)
	if err := os.WriteFile(filepath.Join(dir, "src", "a.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitLanding(t, svc, r.ID, "uncommitted changes in src/a.txt")
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err == nil {
		t.Fatal("it landed over uncommitted work")
	}
}

func TestPullRequest(t *testing.T) {
	said := filepath.Join(t.TempDir(), "gh")
	fakeProgram(t, "gh", `echo "$*" >> `+said+`.log
case "$1 $2" in
"pr create") echo "https://github.com/o/r/pull/12" ;;
"pr view") cat `+said+`.json ;;
esac
`)
	_, svc, dir := startSafetyFleet(t)
	bare := filepath.Join(t.TempDir(), "remote.git")
	gitRun(t, dir, "init", "-q", "--bare", bare)
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, Title: "Add a thing", CustomCmd: "echo one > src/a.txt", VerifyCmd: "true"})
	waitStatus(t, svc, r.ID, RunReadyToMerge)

	refused := func(why string) {
		t.Helper()
		if url, err := svc.OpenPullRequest(r.ID); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("got %q, %v, want %q", url, err, why)
		}
		if _, err := os.Stat(said + ".log"); err == nil {
			t.Fatal("it talked to GitHub anyway")
		}
	}
	refused("no remote")
	gitRun(t, dir, "remote", "add", "origin", bare)
	svc.prs.remotes = nil
	refused("main isn't on origin yet")
	gitRun(t, dir, "push", "-q", "origin", "main")
	gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "mine, not pushed")
	late := enqueue(t, svc, DispatchRequest{RepoDir: dir, Title: "Late", CustomCmd: "echo two > src/b.txt"})
	waitStatus(t, svc, late.ID, RunReadyToMerge)
	if _, err := svc.OpenPullRequest(late.ID); err == nil || !strings.Contains(err.Error(), "one commit you haven't pushed") {
		t.Fatalf("someone else's commits would have gone along: %v", err)
	}

	url, err := svc.OpenPullRequest(r.ID)
	if err != nil || url != "https://github.com/o/r/pull/12" {
		t.Fatal(url, err)
	}
	log, _ := os.ReadFile(said + ".log")
	if !strings.Contains(string(log), "--base main --title Add a thing") || !strings.Contains(string(log), "Passed `true`") {
		t.Errorf("gh got %s", log)
	}
	rec, _ := svc.store.GetRun(r.ID)
	out, _ := exec.Command("git", "-C", bare, "rev-parse", rec.Branch).Output()
	if strings.TrimSpace(string(out)) != rec.PRSHA {
		t.Errorf("pushed %s, want %s", out, rec.PRSHA)
	}
	if _, err := svc.LandRun(LandRequest{RunID: r.ID}); err == nil || !strings.Contains(err.Error(), url) {
		t.Errorf("landing beside an open pull request: %v", err)
	}

	look := func(json string) *Item {
		t.Helper()
		if err := os.WriteFile(said+".json", []byte(json), 0o644); err != nil {
			t.Fatal(err)
		}
		svc.prs.mu.Lock()
		svc.prs.at = time.Time{}
		svc.prs.mu.Unlock()
		svc.checkPullRequests(context.Background())
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			svc.prs.mu.Lock()
			done := !svc.prs.busy
			svc.prs.mu.Unlock()
			if done {
				break
			}
		}
		snap := svc.Snapshot("")
		svc.attachPullRequests(&snap)
		for i := range snap.Attention {
			if snap.Attention[i].RunID == r.ID {
				return &snap.Attention[i]
			}
		}
		return nil
	}
	if it := look(`{"state":"OPEN","statusCheckRollup":[{"name":"build","status":"COMPLETED","conclusion":"FAILURE"},{"context":"lint","state":"SUCCESS"}]}`); it == nil || it.PR.Checks != "failing" || it.Subtitle != "build failed on pull request #12" {
		t.Errorf("failing: %+v", it)
	}
	if it := look(`{"state":"OPEN","statusCheckRollup":[{"name":"build","status":"IN_PROGRESS","conclusion":""}]}`); it == nil || it.PR.Checks != "running" {
		t.Errorf("running: %+v", it)
	}
	before := rec.PRSHA
	gitRun(t, rec.WorktreePath, "commit", "-q", "--allow-empty", "-m", "fixed")
	if _, err := svc.OpenPullRequest(r.ID); err != nil {
		t.Fatal(err)
	}
	failed := `"statusCheckRollup":[{"name":"build","status":"COMPLETED","conclusion":"FAILURE"}]}`
	if it := look(`{"state":"OPEN","headRefOid":"` + before + `",` + failed); it == nil || it.PR.Checks != "" {
		t.Errorf("the result for the old commit is shown for the new one: %+v", it.PR)
	}
	rec, _ = svc.store.GetRun(r.ID)
	if it := look(`{"state":"OPEN","headRefOid":"` + rec.PRSHA + `",` + failed); it == nil || it.PR.Checks != "failing" {
		t.Errorf("the new commit's own result is missing: %+v", it.PR)
	}
	if it := look(`{"state":"MERGED","headRefOid":"` + rec.PRSHA + `"}`); it != nil {
		t.Errorf("a merged task is still listed: %+v", it)
	}
	if _, err := os.Stat(rec.WorktreePath); err == nil {
		t.Error("its worktree is still there")
	}
}

func TestAgentsCannotLandOrSpeakForYou(t *testing.T) {
	core, first, dir := startSafetyFleet(t)
	_ = core
	first.Stop()
	first.Wait()
	tmp, err := os.MkdirTemp("/tmp", "kfs-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	svc, err := StartService(context.Background(), Options{CoreSocket: first.coreSock, FleetSocket: tmp + "/f.sock", DBPath: tmp + "/f.db", LogsDir: tmp,
		Discover: func() []moduleapi.DiscoveredAgent { return nil }, FromUser: func(net.Conn) error { return errors.New("only you can do this") }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { svc.Stop(); svc.Wait() }()
	c := NewClient(tmp + "/f.sock")
	for _, dodge := range []map[string]any{{"Yolo": true}, {"LANDINGMODE": "auto_merge"}, {"YOLO": false, "yolo": true}, {"yolo": "yes"}} {
		dodge["repoDir"], dodge["customCmd"] = dir, "true"
		if resp, err := c.callOnce("dispatch", dodge, 5*time.Second); err != nil || resp.OK || !strings.Contains(resp.Error, "only you") {
			t.Errorf("%v got through: %+v %v", dodge, resp, err)
		}
	}
	for action, payload := range map[string]map[string]any{
		"run.land": {"runId": "x"}, "run.pr": {"runId": "x"}, "run.discard": {"runId": "x"}, "run.update": {"runId": "x"},
		"run.followup": {"runId": "x", "text": "approved"},
		"dispatch":     {"repoDir": dir, "customCmd": "true", "landingMode": " Auto_Merge"},
	} {
		if resp, err := c.callOnce(action, payload, 5*time.Second); err != nil || resp.OK || !strings.Contains(resp.Error, "only you") {
			t.Errorf("%s: %+v %v", action, resp, err)
		}
	}
	if resp, err := c.callOnce("dispatch", map[string]any{"repoDir": dir, "customCmd": "true"}, 5*time.Second); err != nil || !resp.OK {
		t.Errorf("an agent may still hand off a task that waits for you: %+v %v", resp, err)
	}
}
