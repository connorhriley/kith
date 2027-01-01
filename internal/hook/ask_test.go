package hook

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A question asked from inside a script has its own transcript rows, and the script's own result comes
// first. Fleet's copy may only close once the question itself has an answer.
func TestNoticesAnAnswerGivenInClaude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"host-row","block":{"type":"tool_use","id":"r1","name":"AskUserQuestion","input":{"q":"a"}}}
{"type":"host-row","block":{"type":"tool_result","tool_use_id":"r1"}}
{"type":"host-row","block":{"type":"tool_use","id":"r2","name":"AskUserQuestion","input":{"q":"a"}}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"script"}]}}
`
	at := time.Now().Add(-time.Hour)
	put := func() {
		at = at.Add(time.Second)
		if os.WriteFile(path, []byte(body), 0o600) != nil || os.Chtimes(path, at, at) != nil {
			t.Fatal("couldn't write the transcript")
		}
	}
	call := toolCall{path: path, tool: "AskUserQuestion", input: map[string]any{"q": "a"}}
	put()
	if call.answered() {
		t.Fatal("the open question was taken for answered")
	}
	body += `{"type":"host-row","block":{"type":"tool_result","tool_use_id":"r2"}}` + "\n"
	put()
	if !call.answered() {
		t.Error("missed the answer")
	}
}
