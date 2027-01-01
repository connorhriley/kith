package fleet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLivePullRequest takes one pull request on GitHub from a failing check to merged. It needs a signed-in gh
// and a private throwaway repository called kith-pr-test, whose workflow runs check.sh on pull requests:
//
//	KITH_LIVE_PR_REPO=you/kith-pr-test go test ./internal/fleet -run TestLivePullRequest -v
func TestLivePullRequest(t *testing.T) {
	name := os.Getenv("KITH_LIVE_PR_REPO")
	if name == "" {
		t.Skip("set KITH_LIVE_PR_REPO to run this against GitHub")
	}
	if !strings.HasSuffix(name, "/kith-pr-test") {
		t.Fatalf("%s isn't a throwaway repository called kith-pr-test", name)
	}
	gh := func(args ...string) string {
		t.Helper()
		out, err := runFor(time.Minute, t.TempDir(), resolveBinary("gh"), args...)
		if err != nil {
			t.Fatalf("gh %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	if got := gh("repo", "view", name, "--json", "visibility", "--jq", ".visibility"); got != "PRIVATE" {
		t.Fatalf("%s is %s, not private", name, got)
	}

	_, svc, _ := startSafetyFleet(t)
	dir := filepath.Join(t.TempDir(), "kith-pr-test")
	gh("repo", "clone", name, dir)
	gitRun(t, dir, "config", "user.name", "Test")
	gitRun(t, dir, "config", "user.email", "test@example.com")

	request := "Greet people by the name passed to greet.sh at " + time.Now().Format("15:04:05") + ", and say \"there\" when no name is given, so it never prints an empty greeting."
	r := enqueue(t, svc, DispatchRequest{RepoDir: dir, Prompt: request, CustomCmd: "echo 'echo \"Goodbye, ${1:-there}\"' > greet.sh", VerifyCmd: "sh greet.sh Sam"})
	rec := waitStatus(t, svc, r.ID, RunReadyToMerge)

	// See what a person would: the row in the list, as GitHub's answers come in.
	row := func() *Item {
		snap := svc.Snapshot("")
		svc.attachPullRequests(&snap)
		for i := range snap.Attention {
			if snap.Attention[i].RunID == r.ID {
				return &snap.Attention[i]
			}
		}
		return nil
	}
	said := ""
	wait := func(what string, ok func(*Item) bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); time.Sleep(3 * time.Second) {
			svc.prs.mu.Lock()
			if !svc.prs.busy {
				svc.prs.at = time.Time{}
			}
			svc.prs.mu.Unlock()
			svc.checkPullRequests(context.Background())
			it := row()
			now := "(gone from the list)"
			if it != nil {
				now = it.Subtitle
			}
			if now != said {
				said = now
				t.Log("Fleet says: " + now)
			}
			if ok(it) {
				return
			}
		}
		t.Fatalf("never got to: %s", what)
	}

	if it := row(); it == nil || !it.CanOpenPR {
		t.Fatalf("it doesn't offer a pull request: %+v", it)
	}
	url, err := svc.OpenPullRequest(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("opened " + url)
	t.Cleanup(func() {
		if t.Failed() {
			_, _ = runFor(time.Minute, dir, resolveBinary("gh"), "pr", "close", url, "--delete-branch")
		}
	})
	t.Log(gh("pr", "view", url, "--json", "title,body,baseRefName,headRefName", "--jq", "[.title, .body, .baseRefName, .headRefName] | join(\"\\n\")"))
	if title := gh("pr", "view", url, "--json", "title", "--jq", ".title"); strings.Contains(title, "…") || !strings.HasPrefix(request, title) {
		t.Errorf("title = %q", title)
	}
	wait("a failing check", func(it *Item) bool { return it != nil && it.PR != nil && it.PR.Checks == "failing" })

	if err := os.WriteFile(filepath.Join(rec.WorktreePath, "greet.sh"), []byte("#!/bin/sh\necho \"Hello, ${1:-there}\" # "+r.ID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := commitAll(rec.WorktreePath, "Say hello"); err != nil {
		t.Fatal(err)
	}
	if it := row(); it == nil || it.PR == nil || !it.PR.Behind {
		t.Errorf("it doesn't notice work that isn't pushed: %+v", it)
	}
	if again, err := svc.OpenPullRequest(r.ID); err != nil || again != url {
		t.Fatalf("updating it gave %q, %v", again, err)
	}
	if it := row(); it.PR.Behind || it.PR.Checks == "failing" {
		t.Errorf("right after the push it still shows the old result: %+v", it.PR)
	}
	wait("a passing check", func(it *Item) bool {
		if it != nil && it.PR != nil && it.PR.Checks == "failing" {
			t.Error("it shows the old commit's failure for the new one")
		}
		return it != nil && it.PR != nil && it.PR.Checks == "passing"
	})

	gh("pr", "merge", url, "--squash", "--delete-branch", "--repo", name)
	wait("the task cleared away", func(it *Item) bool { return it == nil })
	if got, _ := svc.store.GetRun(r.ID); got.Status != RunMerged {
		t.Errorf("status = %s", got.Status)
	}
	if _, err := os.Stat(rec.WorktreePath); err == nil {
		t.Error("its worktree is still there")
	}
}
