package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
)

func huntEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(t.TempDir(), "kith.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte("a\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("a\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "base"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return e, dir
}

func editBy(e *Engine, dir, id, file string) PreHookResponse {
	return e.HandlePreHook(PreHookRequest{RepoDir: dir, Client: "claude", SessionID: id, PID: os.Getpid(), ToolName: "Edit", FilePath: filepath.Join(dir, file)})
}

func claimBy(t *testing.T, e *Engine, dir, id string, patterns ...string) ClaimResponse {
	t.Helper()
	res, err := e.HandleClaim(ClaimRequest{RepoDir: dir, SessionID: id, Client: "cli", PID: os.Getpid(), Patterns: patterns})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestAbsolutePathClaimBlocksPeer(t *testing.T) {
	e, dir := huntEngine(t)
	claimBy(t, e, dir, "one", filepath.Join(dir, "src", "a.go"))
	if editBy(e, dir, "two", "src/a.go").Allowed {
		t.Fatal("claim by absolute path protected nothing")
	}
}

func TestDirectoryClaimBlocksPeer(t *testing.T) {
	e, dir := huntEngine(t)
	claimBy(t, e, dir, "one", "src")
	if editBy(e, dir, "two", "src/a.go").Allowed {
		t.Fatal("directory claim protected nothing")
	}
}

func TestCommitDirectoryRefusesPeersFile(t *testing.T) {
	e, dir := huntEngine(t)
	editBy(e, dir, "two", "src/a.go")
	_ = os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte("half done\n"), 0o644)
	res := e.HandleCommit(CommitRequest{RepoDir: dir, SessionID: "one", Message: "m", Files: []string{"src"}})
	if res.OK {
		t.Fatalf("committed another session's locked file: %v", res.CommittedFiles)
	}
}

func TestMutexWithoutSessionIsExclusive(t *testing.T) {
	e, dir := huntEngine(t)
	a, _ := e.HandleResource(ResourceRequest{RepoDir: dir, Action: "acquire_mutex", Name: "db"})
	b, _ := e.HandleResource(ResourceRequest{RepoDir: dir, Action: "acquire_mutex", Name: "db"})
	if a.Acquired && b.Acquired {
		t.Fatal("two callers without a session hold the same mutex")
	}
}

func TestMutexReleaseNeedsOwnership(t *testing.T) {
	e, dir := huntEngine(t)
	_, _ = e.HandleResource(ResourceRequest{RepoDir: dir, SessionID: "one", Action: "acquire_mutex", Name: "db"})
	_, _ = e.HandleResource(ResourceRequest{RepoDir: dir, SessionID: "two", Action: "release_mutex", Name: "db"})
	b, _ := e.HandleResource(ResourceRequest{RepoDir: dir, SessionID: "two", Action: "acquire_mutex", Name: "db"})
	if b.Acquired {
		t.Fatal("a peer released a mutex it did not hold")
	}
}
func TestAgentIsNotBlockedByItsOwnMCPClaim(t *testing.T) {
	e, dir := huntEngine(t)
	editBy(e, dir, "conv-1", "a.go")
	res, err := e.HandleBeginWork(BeginWorkRequest{RepoDir: dir, Client: "mcp", PID: os.Getpid(), Title: "t", ScopeGlobs: []string{"src/**"}})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if r := editBy(e, dir, "conv-1", "src/a.go"); !r.Allowed {
		t.Fatalf("blocked by own claim: %s", r.Message)
	}
}

func TestReleasingTaskFreesItsClaims(t *testing.T) {
	e, dir := huntEngine(t)
	w, _ := e.HandleBeginWork(BeginWorkRequest{RepoDir: dir, SessionID: "one", Client: "cli", PID: os.Getpid(), Title: "t", ScopeGlobs: []string{"src/**"}})
	if _, err := e.HandleWriteHandoff(HandoffRequest{RepoDir: dir, SessionID: w.SessionID, Summary: "over to you", ReleaseTask: true}); err != nil {
		t.Fatal(err)
	}
	if r := editBy(e, dir, "two", "src/a.go"); !r.Allowed {
		t.Fatalf("task released but still locked: %s", r.Message)
	}
}

func TestCaseVariantPathConflicts(t *testing.T) {
	e, dir := huntEngine(t)
	if _, err := os.Stat(filepath.Join(dir, "SRC", "A.GO")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	editBy(e, dir, "one", "src/a.go")
	if editBy(e, dir, "two", "SRC/A.go").Allowed {
		t.Fatal("same file under another case was not protected")
	}
}

func TestLinkedSessionsShareWork(t *testing.T) {
	e, dir := huntEngine(t)
	editBy(e, dir, "conv-1", "a.go")
	w, err := e.HandleBeginWork(BeginWorkRequest{RepoDir: dir, Client: "mcp", PID: os.Getpid(), Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	// Alone in the repo, so the guard must not count the agent's own MCP session as a peer.
	bash := e.HandlePreHook(PreHookRequest{RepoDir: dir, Client: "claude", SessionID: "conv-1", PID: os.Getpid(), ToolName: "Bash", Command: "git commit -m x"})
	if !bash.Allowed {
		t.Errorf("solo agent treated as its own peer: %s", bash.Message)
	}
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("edit\n"), 0o644)
	res, err := e.HandleFinishWork(FinishWorkRequest{RepoDir: dir, SessionID: w.SessionID, CommitMessage: "done"})
	if err != nil || !res.OK {
		t.Fatalf("finish could not find the agent's edits: %+v %v", res, err)
	}
}

func TestAgentsSharingAHostAreNotLinked(t *testing.T) {
	e, dir := huntEngine(t)
	editBy(e, dir, "conv-1", "a.go")
	editBy(e, dir, "conv-2", "b.go")
	if _, err := e.HandleBeginWork(BeginWorkRequest{RepoDir: dir, Client: "mcp", PID: os.Getpid(), Title: "t", ScopeGlobs: []string{"src/**"}}); err != nil {
		t.Fatal(err)
	}
	if editBy(e, dir, "conv-2", "src/a.go").Allowed {
		t.Fatal("ambiguous host process let an agent through another's claim")
	}
}

func TestExclusiveMutexWaitsWithinASession(t *testing.T) {
	e, dir := huntEngine(t)
	req := ResourceRequest{RepoDir: dir, SessionID: "one", Action: "acquire_mutex", Name: "npm", Exclusive: true}
	a, _ := e.HandleResource(req)
	if b, _ := e.HandleResource(req); b.Acquired {
		t.Fatal("two commands in one session ran under the same mutex")
	}
	req.Token = a.Token
	if c, _ := e.HandleResource(req); !c.Acquired || c.Token != a.Token {
		t.Fatalf("holder could not renew: %+v", c)
	}
}

func TestMutexMaxHoldRefusesRenewalAndFlagsListing(t *testing.T) {
	e, dir := huntEngine(t)
	req := ResourceRequest{
		RepoDir:        dir,
		SessionID:      "holder",
		Action:         "acquire_mutex",
		Name:           "tests",
		Exclusive:      true,
		TTLSeconds:     30,
		MaxHoldSeconds: 10,
	}
	a, err := e.HandleResource(req)
	if err != nil || !a.Acquired {
		t.Fatalf("initial acquire failed: %+v %v", a, err)
	}

	// Simulate lease held past its 10s max hold while TTL is still live.
	e.mu.Lock()
	for _, m := range e.mutexes {
		if m.Name == "tests" {
			m.AcquiredAt -= 11_000
		}
	}
	e.mu.Unlock()

	list, err := e.HandleResource(ResourceRequest{RepoDir: dir, Action: "list"})
	if err != nil || len(list.Mutexes) != 1 || !list.Mutexes[0].MaxHoldExceeded || list.Mutexes[0].MaxHoldSeconds != 10 {
		t.Fatalf("expected maxHoldExceeded in listing, got %+v %v", list, err)
	}

	req.Token = a.Token
	renew, err := e.HandleResource(req)
	if err != nil || renew.Acquired || renew.Error == "" {
		t.Fatalf("expected renewal refusal past max hold, got %+v %v", renew, err)
	}
}

func TestClaimOutsideRepositoryIsAnError(t *testing.T) {
	e, dir := huntEngine(t)
	if _, err := e.HandleClaim(ClaimRequest{RepoDir: dir, SessionID: "one", Client: "cli", PID: os.Getpid(), Patterns: []string{filepath.Join(t.TempDir(), "x.go")}}); err == nil {
		t.Fatal("claim outside the repository reported success")
	}
}

func TestClaimPatternForms(t *testing.T) {
	_, dir := huntEngine(t)
	layout, err := repo.Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"src/a.go":                        "src/a.go",
		"./src":                           "src/**",
		"new/":                            "new/**",
		".":                               "**",
		layout.CheckoutRoot:               "**",
		layout.CheckoutRoot + "/src/*.go": "src/*.go",
		"src/**/*.{ts,tsx}":               "src/**/*.{ts,tsx}",
		"app/[id]/page.tsx":               "app/[id]/page.tsx",
		"file:odd/a*.ts":                  "file:odd/a*.ts",
		"symbol:src/a.go#F":               "symbol:src/a.go#F",
		"**":                              "**",
	} {
		if got, err := claimPattern(layout.CheckoutRoot, in); err != nil || got != want {
			t.Errorf("claimPattern(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestReleaseDirectoryClaim(t *testing.T) {
	e, dir := huntEngine(t)
	claimBy(t, e, dir, "one", "src")
	res, err := e.HandleClaim(ClaimRequest{RepoDir: dir, SessionID: "one", Client: "cli", PID: os.Getpid(), Patterns: []string{"src"}, Release: true})
	if err != nil || res.Released != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrackedFileMatchingGitignoreIsStillProtected(t *testing.T) {
	e, dir := huntEngine(t)
	_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.go\n"), 0o644)
	editBy(e, dir, "one", "src/a.go")
	if editBy(e, dir, "two", "src/a.go").Allowed {
		t.Fatal("tracked file went unprotected because .gitignore matches it")
	}
}

func TestIntegrateFromWorktreeKithSawFirst(t *testing.T) {
	e, dir := huntEngine(t)
	wt := filepath.Join(t.TempDir(), "wt")
	for _, c := range [][]string{{dir, "worktree", "add", "-q", "-b", "feature", wt}} {
		if out, err := exec.Command("git", append([]string{"-C"}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	_ = os.WriteFile(filepath.Join(wt, "new.txt"), []byte("n\n"), 0o644)
	if out, err := exec.Command("sh", "-c", "cd '"+wt+"' && git add . && git commit -qm new").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	res, err := e.HandleIntegrate(IntegrateRequest{RepoDir: wt, SourceBranch: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "new.txt")); !res.OK || statErr != nil {
		t.Fatalf("reported %+v but main does not have the file", res)
	}
}
