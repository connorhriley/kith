package fleet

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/hook"
	"github.com/connorhriley/kith/internal/moduleapi"
)

type hookRun struct {
	code     int
	out, err string
}

func startHook(t *testing.T, svc *Service, phase, payload string) <-chan hookRun {
	t.Helper()
	t.Setenv("KITH_AGENT_ID", "")
	done := make(chan hookRun, 1)
	go func() {
		var out, errOut bytes.Buffer
		code := hook.Run(hook.Options{Phase: phase, Client: "claude", SocketPath: svc.coreSock, Stdin: strings.NewReader(payload), Stdout: &out, Stderr: &errOut})
		done <- hookRun{code, out.String(), errOut.String()}
	}()
	return done
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("never happened: " + what)
}

func finished(t *testing.T, ch <-chan hookRun) hookRun {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(6 * time.Second):
		t.Fatal("the hook is still waiting")
		return hookRun{}
	}
}

func decision(t *testing.T, out string) map[string]any {
	t.Helper()
	var v struct {
		Out struct {
			Event    string         `json:"hookEventName"`
			Decision map[string]any `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Out.Event != "PermissionRequest" {
		t.Fatalf("bad hook output %q: %v", out, err)
	}
	return v.Out.Decision
}

const askQuestion = `{"session_id":"s-1","tool_name":"AskUserQuestion","tool_input":{"questions":[{"question":"Tabs or spaces?","header":"Indent","multiSelect":false,"options":[{"label":"Tabs"},{"label":"Spaces"}]}]}}`

func TestQuestionIsAnsweredFromFleet(t *testing.T) {
	core, svc, _ := startSafetyFleet(t)
	run := startHook(t, svc, "ask", askQuestion)
	eng := core.Engine()
	eventually(t, "the question reaches kithd", func() bool { return len(eng.SessionLive().Asks) == 1 })

	live := eng.SessionLive()
	snap := DeriveSnapshot(nil, nil, []moduleapi.DiscoveredAgent{{Client: "claude", PID: 9, SessionKey: "s-1", ActivityState: moduleapi.StateWorking}}, live)
	it := snap.Attention[0]
	if it.State != moduleapi.StateNeedsInput || it.ReplyVia != ReplyAnswer || it.Ask == nil || it.Ask.Questions[0].Options[1].Label != "Spaces" || snap.Counts.NeedsInput != 1 {
		t.Fatalf("item = %+v", it)
	}

	if err := eng.AnswerAsk(engine.AskAnswer{ID: it.Ask.ID, Allow: true}); err == nil {
		t.Fatal("accepted without an answer")
	}
	if err := eng.AnswerAsk(engine.AskAnswer{ID: it.Ask.ID, Allow: true, Answers: map[string]string{"Tabs or spaces?": "Spaces"}}); err != nil {
		t.Fatal(err)
	}
	d := decision(t, finished(t, run).out)
	in, _ := d["updatedInput"].(map[string]any)
	answers, _ := in["answers"].(map[string]any)
	if d["behavior"] != "allow" || answers["Tabs or spaces?"] != "Spaces" || in["questions"] == nil {
		t.Fatalf("decision = %v", d)
	}
	if err := eng.AnswerAsk(engine.AskAnswer{ID: it.Ask.ID, Allow: true}); err == nil {
		t.Fatal("answered twice")
	}
}

func TestPermissionDecisions(t *testing.T) {
	core, svc, _ := startSafetyFleet(t)
	eng := core.Engine()
	payload := `{"session_id":"s-1","tool_name":"Bash","tool_input":{"command":"npm test"},"permission_suggestions":[
		{"type":"addRules","behavior":"allow","destination":"localSettings","rules":[{"toolName":"Bash","ruleContent":"npm test"}]},
		{"type":"addDirectories","directories":["/"],"destination":"session"},{"type":"setMode","mode":"acceptEdits","destination":"session"}]}`
	answer := func(ans engine.AskAnswer) map[string]any {
		run := startHook(t, svc, "ask", payload)
		eventually(t, "the prompt opens", func() bool { return len(eng.SessionLive().Asks) == 1 })
		ask := describeAsk(eng.SessionLive().Asks[0])
		if ask.Kind != "permission" || ask.Detail != "npm test" || ask.Always != "Bash(npm test)" {
			t.Fatalf("ask = %+v", ask)
		}
		ans.ID = ask.ID
		if err := eng.AnswerAsk(ans); err != nil {
			t.Fatal(err)
		}
		return decision(t, finished(t, run).out)
	}
	if d := answer(engine.AskAnswer{Allow: true}); d["behavior"] != "allow" || d["updatedPermissions"] != nil {
		t.Errorf("allow once = %v", d)
	}
	d := answer(engine.AskAnswer{Allow: true, Always: true})
	if rules, _ := d["updatedPermissions"].([]any); len(rules) != 1 || rules[0].(map[string]any)["type"] != "addRules" {
		t.Errorf("always must save only the rule it showed: %v", d)
	}
	if d := answer(engine.AskAnswer{Message: "use pnpm"}); d["behavior"] != "deny" || !strings.Contains(d["message"].(string), "use pnpm") {
		t.Errorf("deny = %v", d)
	}
}

func TestPromptAnsweredInClaudeLeavesFleet(t *testing.T) {
	core, svc, _ := startSafetyFleet(t)
	eng := core.Engine()
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	use := func(id string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"npm test"}}]}}` + "\n"
	}
	result := func(id string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"}]}}` + "\n"
	}
	// The same command ran before, so only the new call counts.
	log := use("old") + result("old") + use("new")
	write := func() {
		if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	run := startHook(t, svc, "ask", `{"session_id":"s-1","tool_name":"Bash","tool_input":{"command":"npm test"},"transcript_path":"`+path+`"}`)
	eventually(t, "the prompt opens", func() bool { return len(eng.SessionLive().Asks) == 1 })
	time.Sleep(900 * time.Millisecond)
	if len(eng.SessionLive().Asks) != 1 {
		t.Fatal("an earlier identical command closed the prompt")
	}
	log += result("new")
	write()
	if r := finished(t, run); r.out != "" || r.code != 0 {
		t.Fatalf("it must not decide anything: %+v", r)
	}
	eventually(t, "the prompt closes", func() bool { return len(eng.SessionLive().Asks) == 0 })
}

func TestMessageWakesIdleSession(t *testing.T) {
	core, svc, _ := startSafetyFleet(t)
	eng := core.Engine()
	idle := `{"session_id":"s-1"}`
	listening := func() bool { return len(eng.SessionLive().Listening) == 1 }

	run := startHook(t, svc, "wait", idle)
	eventually(t, "it listens", listening)
	if err := eng.SetSessionMessage("s-1", "now add tests"); err != nil {
		t.Fatal(err)
	}
	if r := finished(t, run); r.code != 2 || !strings.Contains(r.err, "now add tests") {
		t.Fatalf("hook = %+v", r)
	}
	if text := eng.TakeSessionMessage("claude", "s-1", ""); text != "" {
		t.Fatalf("delivered twice: %q", text)
	}

	// A new turn ends the wait without waking anything.
	run = startHook(t, svc, "wait", idle)
	eventually(t, "it listens again", listening)
	eng.SessionMoved("s-1", "", true)
	if r := finished(t, run); r.code != 0 || r.err != "" {
		t.Fatalf("hook = %+v", r)
	}

	// Left over from while it was working: it goes out as soon as the agent is idle.
	if err := eng.SetSessionMessage("s-1", "one more"); err != nil {
		t.Fatal(err)
	}
	if r := finished(t, startHook(t, svc, "wait", idle)); r.code != 2 || !strings.Contains(r.err, "one more") {
		t.Fatalf("hook = %+v", r)
	}
}

func TestPromptEndsWhenTheAgentStops(t *testing.T) {
	core, svc, _ := startSafetyFleet(t)
	run := startHook(t, svc, "ask", askQuestion)
	eventually(t, "the question opens", func() bool { return len(core.Engine().SessionLive().Asks) == 1 })
	core.Engine().SettleAsks("s-1", "")
	if r := finished(t, run); r.out != "" || r.code != 0 {
		t.Fatalf("hook = %+v", r)
	}
}
