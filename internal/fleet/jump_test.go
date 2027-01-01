package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/store"
)

func TestAppSessionURL(t *testing.T) {
	const app = "com.anthropic.claudefordesktop"
	for _, c := range []struct{ bundle, id, want string }{
		{app, "local_ab12-cd", "claude://code/continue?session=local_ab12-cd"},
		{app, "", ""},
		{app, "last", ""},
		{app, "local_a&source=x", ""},
		{"com.openai.codex", "01a2bee5-7b14-73a2-8907-7e37be007914", "codex://threads/01a2bee5-7b14-73a2-8907-7e37be007914"},
		{"com.openai.codex", "new", ""},
		{"com.apple.Terminal", "local_ab12-cd", ""},
	} {
		if got := appSessionURL(moduleapi.HostContext{AppBundleID: c.bundle, AppSessionID: c.id}); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestTmuxPaneIsFoundAndShown(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$1" in
list-panes) printf '/dev/ttys001 %%1\n/dev/ttys002 %%2\n' ;;
list-clients) if grep -q switch-client "` + log + `"; then echo /dev/ttys009; fi ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if got := tmuxPaneOn("/dev/ttys002"); got != "%2" {
		t.Fatalf("pane = %q", got)
	}
	if got := tmuxPaneOn("/dev/ttys003"); got != "" {
		t.Errorf("made up a pane: %q", got)
	}
	tty, err := jumpTmux("%2")
	if err != nil || tty != "/dev/ttys009" {
		t.Errorf("shown on %q, %v", tty, err)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{"select-window -t %2", "select-pane -t %2", "switch-client -t %2"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("never ran %q:\n%s", want, calls)
		}
	}
}

func TestMergedAgentKeepsItsTmuxPane(t *testing.T) {
	rows := []Item{{ID: "sess:1", Host: moduleapi.HostContext{TmuxPane: "%7"}}}
	it := mergeAgentRows(moduleapi.DiscoveredAgent{PID: 5, Host: moduleapi.HostContext{TTY: "/dev/ttys004"}}, rows, nil)
	if it.Host.TmuxPane != "%7" || it.Host.TTY != "/dev/ttys004" {
		t.Errorf("host = %+v", it.Host)
	}
}

func TestSessionsInsideOneAppGetTheirOwnRows(t *testing.T) {
	app := moduleapi.HostContext{PID: 9, AppBundleID: "com.openai.codex"}
	snap := DeriveSnapshot(nil, nil, []moduleapi.DiscoveredAgent{
		{Client: "codex", SessionKey: "a", SessionName: "One", ActivityState: moduleapi.StateWorking, RecentFiles: []string{"x.go"}, Host: app},
		{Client: "codex", SessionKey: "b", SessionName: "Two", ActivityState: moduleapi.StateIdle, Host: app},
	}, engine.SessionLive{})
	if len(snap.Attention) != 2 || snap.Attention[0].ID != "codex:a" || snap.Attention[1].ID != "codex:b" || len(snap.Attention[0].RecentFiles) != 1 {
		t.Errorf("rows = %+v", snap.Attention)
	}
}

func TestCodexHooksAndThreadAreOneRow(t *testing.T) {
	app := moduleapi.HostContext{PID: 9, AppBundleID: "com.openai.codex"}
	session := func(id, key string) store.SessionRecord {
		return store.SessionRecord{ID: id, Client: "codex", SessionKey: key, PID: 9, Status: "active", LastSeenAt: time.Now().UnixMilli()}
	}
	ws := &engine.WorkspaceStatus{Repos: []engine.RepoStatus{{CheckoutRoot: "/r", Sessions: []store.SessionRecord{session("c1", "codex:a"), session("c2", "codex:b"), session("c3", "codex:a::helper-1")}}}}
	threads := []moduleapi.DiscoveredAgent{
		{Client: "codex", SessionKey: "a", SessionName: "One", RepoRoot: "/r", ActivityState: moduleapi.StateWorking, Host: app},
		{Client: "codex", SessionKey: "b", SessionName: "Two", RepoRoot: "/r", ActivityState: moduleapi.StateIdle, Host: app},
	}
	rows := func(asks ...engine.SessionAsk) map[string]Item {
		out := make(map[string]Item)
		snap := DeriveSnapshot(ws, nil, threads, engine.SessionLive{Asks: asks})
		for _, it := range snap.Attention {
			out[it.Title] = it
		}
		if len(snap.Attention) != 2 || len(out) != 2 {
			t.Fatalf("rows = %+v", snap.Attention)
		}
		return out
	}
	if it := rows()["One"]; it.ID != "codex:a" || !it.Wired || it.ReplyVia != ReplyNextStep {
		t.Errorf("working thread = %+v", it)
	}
	if it := rows()["Two"]; it.ReplyVia != ReplyPaste {
		t.Errorf("nothing can wake an idle thread, got %q", it.ReplyVia)
	}
	ask := engine.SessionAsk{ID: "q", SessionKey: "a", Client: "codex", Tool: "Bash", Input: []byte(`{"command":"npm publish","description":"Needs the network"}`)}
	if it := rows(ask)["One"]; it.Ask == nil || it.Ask.Detail != "npm publish" || it.Ask.Reason != "Needs the network" || it.ReplyVia != ReplyAnswer {
		t.Errorf("held prompt = %+v", it)
	}
	ask.Deferred = true
	if it := rows(ask)["One"]; it.Ask != nil || it.State != moduleapi.StateNeedsInput || it.Subtitle != "Wants to run npm publish" || it.ReplyVia != ReplyPaste {
		t.Errorf("prompt open in Codex = %+v", it)
	}
	ask.SessionKey = "b"
	if it := rows(ask)["Two"]; it.State != moduleapi.StateIdle {
		t.Errorf("an interrupted turn still asks: %+v", it)
	}
}

func TestRunOutcome(t *testing.T) {
	for _, c := range []struct{ runner, log, session, why string }{
		{"claude", `{"type":"system","subtype":"init","session_id":"s1"}` + "\n" + `{"type":"result","is_error":true,"result":"Failed to authenticate: OAuth session expired and could not be refreshed"}`, "s1", "Claude Code is signed out. Run claude auth login, then try again"},
		{"codex", `{"type":"thread.started","thread_id":"t1"}` + "\n" + `{"type":"error","message":"unexpected status 401 Unauthorized: x"}` + "\n" + `{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: x"}}`, "t1", "Codex is signed out. Run codex login, then try again"},
		{"codex", `{"type":"turn.failed","error":{"message":"You've hit your usage limit."}}`, "", "You've hit your usage limit."},
		{"claude", "{\"type\":\"result\",\"is_error\":true,\"result\":\"old\"}\n{\"type\":\"system\",\"session_id\":\"s2\"}\nplain text", "s2", "Claude stopped with exit code 3"},
	} {
		path := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(path, []byte(c.log), 0o600); err != nil {
			t.Fatal(err)
		}
		session, failure := runOutcome(path)
		if got := explainFailure(c.runner, failure, 3); session != c.session || got != c.why {
			t.Errorf("%s: %q %q", c.runner, session, got)
		}
	}
}

func TestCodexRunnerCommand(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(bin))
	argv, _, err := BuildRunnerCommand("codex", RunSpec{FullPrompt: "-fix it", Resume: "t1"})
	if want := bin + " exec --json --sandbox workspace-write resume t1 -- -fix it"; err != nil || strings.Join(argv, " ") != want {
		t.Errorf("argv = %v, %v", argv, err)
	}
}

func TestTwoClaudesInOneFolderStayApart(t *testing.T) {
	now := time.Now().UnixMilli()
	ws := &engine.WorkspaceStatus{Repos: []engine.RepoStatus{{CheckoutRoot: "/r", Sessions: []store.SessionRecord{
		{ID: "claude-1", Client: "claude", PID: 11, Status: "active", LastSeenAt: now},
		{ID: "claude-2", Client: "claude", PID: 12, Status: "active", LastSeenAt: now},
	}}}}
	agents := []moduleapi.DiscoveredAgent{
		{Client: "claude", PID: 11, SessionKey: "a", SessionName: "One", RepoRoot: "/r", CWD: "/r", ActivityState: moduleapi.StateWorking},
		{Client: "claude", PID: 12, SessionKey: "b", SessionName: "Two", RepoRoot: "/r", CWD: "/r", ActivityState: moduleapi.StateIdle},
	}
	got := map[string]string{}
	snap := DeriveSnapshot(ws, nil, agents, engine.SessionLive{})
	for _, it := range snap.Attention {
		got[it.Title] = it.SessionID + " " + it.State
	}
	if len(snap.Attention) != 2 || got["One"] != "claude-1 "+moduleapi.StateWorking || got["Two"] != "claude-2 "+moduleapi.StateIdle {
		t.Errorf("rows = %+v", got)
	}
}
