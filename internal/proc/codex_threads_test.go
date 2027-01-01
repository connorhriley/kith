package proc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
)

const (
	codexWorking = "00000000-0000-7000-8000-000000000001"
	codexAsking  = "00000000-0000-7000-8000-000000000002"
	codexDone    = "00000000-0000-7000-8000-000000000003"
	codexFailed  = "00000000-0000-7000-8000-000000000004"
	codexHelper  = "00000000-0000-7000-8000-000000000005"
	codexCLI     = "00000000-0000-7000-8000-000000000006"
)

func codexFixture(t *testing.T) (home, repoDir string) {
	home, repoDir = t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	if err := os.MkdirAll(filepath.Join(repoDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "sessions", "2026", "12", "31")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ev := func(payload string) string {
		return `{"timestamp":"2026-12-31T10:00:00.000Z","ordinal":1,"type":"event_msg","payload":` + payload + "}\n"
	}
	item := func(body string) string { return ev(`{"type":"item_completed","item":{` + body + "}}") }
	put := func(id, originator, extra string, lines ...string) {
		meta := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"` + repoDir + `","originator":"` + originator + `"` + extra + "}}\n"
		if err := os.WriteFile(filepath.Join(dir, "rollout-x-"+id+".jsonl"), []byte(meta+strings.Join(lines, "")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	started := ev(`{"type":"task_started"}`)
	complete := ev(`{"type":"task_complete"}`)
	ask := item(`"type":"AgentMessage","id":"call_1","content":[{"type":"Text","text":"Deploy now?\n- Yes\n- No"}]`)
	say := func(s string) string {
		return item(`"type":"AgentMessage","id":"msg_1","content":[{"type":"Text","text":"` + s + `"}]`)
	}
	put(codexWorking, "Codex Desktop", `,"source":"vscode"`, started,
		item(`"type":"UserMessage","id":"u","content":[{"type":"text","text":"# Context\n## My request for Codex:\nFix the login"}]`), ask,
		item(`"type":"UserMessage","id":"u2","content":[{"type":"text","text":"<send_user_message_question_reply>[{\"questionItemId\":\"call_1\",\"question\":\"Deploy now?\",\"answer\":\"Yes\"}]</send_user_message_question_reply>"}]`),
		item(`"type":"FileChange","id":"f","changes":{"`+repoDir+`/src/a.go":{},"/elsewhere/b.go":{}}`),
		item(`"type":"CommandExecution","id":"c","command":["/bin/zsh","-lc","go  test ./..."]`))
	put(codexAsking, "codex_work_desktop", `,"source":"vscode"`, started, ask, say("::browser-complete{}"), complete)
	put(codexDone, "Codex Desktop", `,"source":"vscode"`, started, ask, complete, started, say("The site is live. More below."), complete)
	put(codexFailed, "Codex Desktop", `,"source":"vscode"`, started, ev(`{"type":"task_complete","error":{"message":"You've hit your usage limit."}}`))
	put(codexHelper, "Codex Desktop", `,"parent_thread_id":"x","source":{"subagent":{}}`, started)
	put(codexCLI, "codex_cli_rs", `,"source":"cli"`, started, say("Looking around"))
	names := `{"id":"` + codexWorking + `","thread_name":"Old name"}` + "\n" + `{"id":"` + codexWorking + `","thread_name":"Fix login"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(names), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, repoDir
}

func TestCodexDesktopThreadsAreListed(t *testing.T) {
	home, _ := codexFixture(t)
	now := time.Now()
	got := make(map[string]moduleapi.DiscoveredAgent)
	for _, a := range discoverCodexThreads(home, 42, now.Add(-time.Hour), now) {
		got[a.SessionKey] = a
	}
	if len(got) != 4 {
		t.Fatalf("listed %d threads, want the four you started in the app: %v", len(got), got)
	}
	for id, want := range map[string][2]string{
		codexWorking: {moduleapi.StateWorking, "Ran go test ./..."},
		codexAsking:  {moduleapi.StateNeedsInput, "Deploy now?"},
		codexDone:    {moduleapi.StateIdle, "The site is live."},
		codexFailed:  {moduleapi.StateBlocked, "You've hit your usage limit."},
	} {
		if a := got[id]; a.ActivityState != want[0] || a.ActivityDetail != want[1] {
			t.Errorf("%s: %s %q, want %v", id, a.ActivityState, a.ActivityDetail, want)
		}
	}
	w := got[codexWorking]
	if w.SessionName != "Fix login" || w.LastPrompt != "Fix the login" || w.PID != 0 || w.Host.AppSessionID != codexWorking {
		t.Errorf("thread = %+v", w)
	}
	if len(w.RecentFiles) != 1 || w.RecentFiles[0] != filepath.Join("src", "a.go") {
		t.Errorf("files = %v", w.RecentFiles)
	}
	// A turn the app never finished isn't running after a restart.
	for _, a := range discoverCodexThreads(home, 42, now.Add(time.Minute), now) {
		if a.ActivityState == moduleapi.StateWorking {
			t.Errorf("%s still looks busy", a.SessionKey)
		}
	}
	if old := discoverCodexThreads(home, 42, now, now.Add(24*time.Hour)); len(old) != 0 {
		t.Errorf("listed %d old threads", len(old))
	}
}

func TestCodexCLIUsesItsOwnThread(t *testing.T) {
	home, dir := codexFixture(t)
	a := moduleapi.DiscoveredAgent{Client: "codex", PID: 7, CWD: dir}
	if !applyCodexSession(home, &a, time.Now()) || a.SessionKey != codexCLI || a.ActivityDetail != "Looking around" {
		t.Errorf("agent = %+v", a)
	}
}

func TestCodexHistoryReadsLikeAConversation(t *testing.T) {
	home, _ := codexFixture(t)
	var got []string
	for _, h := range readCodexHistory(home, codexWorking, 40) {
		got = append(got, h.Who+": "+h.Text+strings.Join(h.Steps, "; "))
	}
	want := "you: Fix the login|agent: Deploy now?\n- Yes\n- No|you: Yes|did: Edited b.go, a.go; Ran go test ./..."
	if strings.Join(got, "|") != want && strings.Join(got, "|") != strings.Replace(want, "b.go, a.go", "a.go, b.go", 1) {
		t.Errorf("history = %q", got)
	}
	if readCodexHistory(home, "../../etc", 40) != nil {
		t.Error("read something that isn't a thread")
	}
}

func TestParseElapsed(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"05:07":       5*time.Minute + 7*time.Second,
		" 01:02:03\n": time.Hour + 2*time.Minute + 3*time.Second,
		"2-00:00:01":  48*time.Hour + time.Second,
	} {
		if got := parseElapsed(in); got != want {
			t.Errorf("%q = %v", in, got)
		}
	}
}
