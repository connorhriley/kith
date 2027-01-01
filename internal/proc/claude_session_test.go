package proc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestTwoClaudesInOneFolderKeepTheirOwnNameAndStatus(t *testing.T) {
	home, cwd := t.TempDir(), "/work/app"
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logs := filepath.Join(home, ".claude", "projects", encodeClaudeProjectDir(cwd))
	put(filepath.Join(home, ".claude/sessions/11.json"), `{"pid":11,"sessionId":"aa","cwd":"/work/app","name":"Fix login","hostSessionId":"local_1","status":"busy","statusUpdatedAt":5}`)
	put(filepath.Join(home, ".claude/sessions/12.json"), `{"pid":12,"sessionId":"bb","cwd":"/work/app","name":"Write docs","status":"idle","statusUpdatedAt":6}`)
	put(filepath.Join(home, ".claude/sessions/13.json"), `{"pid":13,"sessionId":"cc","cwd":"/work/app","name":"Pick a color","status":"busy","statusUpdatedAt":7}`)
	put(filepath.Join(home, ".claude/sessions/14.json"), `{"pid":14,"sessionId":"dd","cwd":"/work/app","name":"Indent","status":"waiting","waitingFor":"input needed","statusUpdatedAt":8}`)
	put(filepath.Join(home, ".claude/sessions/15.json"), `{"pid":15,"sessionId":"ee","cwd":"/work/app","name":"Newer","status":"something new","statusUpdatedAt":9}`)
	put(filepath.Join(logs, "dd.jsonl"), `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"REPL","input":{"description":"Ask"}}]}}
{"type":"host-row","block":{"type":"tool_use","id":"r1","name":"AskUserQuestion","input":{"questions":[{"question":"Old one?"}]}}}
{"type":"host-row","block":{"type":"tool_result","tool_use_id":"r1"}}
{"type":"host-row","block":{"type":"tool_use","id":"r2","name":"AskUserQuestion","input":{"questions":[{"question":"Tabs or spaces?"}]}}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1"}]}}`)
	put(filepath.Join(logs, "aa.jsonl"), `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./...","description":"Run the tests"}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Poll","input":{}}]}}`)
	put(filepath.Join(logs, "bb.jsonl"), `{"type":"last-prompt","lastPrompt":"write the docs"}
{"type":"assistant","message":{"content":[{"type":"text","text":"The docs are **written**. More below."}]}}`)
	put(filepath.Join(logs, "cc.jsonl"), `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"AskUserQuestion","input":{"questions":[{"question":"Blue or green?"}]}}]}}`)

	for _, want := range []struct {
		pid                 int
		name, state, detail string
	}{
		{11, "Fix login", moduleapi.StateWorking, "Run the tests"},
		{12, "Write docs", moduleapi.StateIdle, "The docs are written."},
		{13, "Pick a color", moduleapi.StateNeedsInput, "Blue or green?"},
		{14, "Indent", moduleapi.StateNeedsInput, "Tabs or spaces?"},
		{15, "Newer", moduleapi.StateWorking, "Working"},
	} {
		a := moduleapi.DiscoveredAgent{Client: "claude", PID: want.pid, CWD: cwd}
		if !applyClaudeSession(home, &a) || a.SessionKey == "" || a.SessionName != want.name || a.ActivityState != want.state || a.ActivityDetail != want.detail {
			t.Errorf("pid %d: %q %s %q, want %+v", want.pid, a.SessionName, a.ActivityState, a.ActivityDetail, want)
		}
	}
	a := moduleapi.DiscoveredAgent{PID: 11}
	if applyClaudeSession(home, &a); a.Host.AppSessionID != "local_1" {
		t.Errorf("app session = %q", a.Host.AppSessionID)
	}
	if applyClaudeSession(home, &moduleapi.DiscoveredAgent{PID: 99}) {
		t.Error("claimed a session for an unknown process")
	}
	if got := cleanText("a\x1b[31mb", 20); got != "a[31mb" {
		t.Errorf("a transcript escape code reached the output: %q", got)
	}
}
