package proc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoryRetellsASession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	log := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-31T10:00:00Z","message":{"content":"Fix the login redirect"}}`,
		`{"type":"user","isMeta":true,"message":{"content":"hidden"}}`,
		`{"type":"user","message":{"content":"<system-reminder>hidden</system-reminder>"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Looking."},{"type":"tool_use","name":"Read","input":{"file_path":"/a/session.ts"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"file body"}]}}`,
		`{"type":"assistant","isSidechain":true,"message":{"content":[{"type":"text","text":"helper talk"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/a/session.ts"}},{"type":"tool_use","name":"Edit","input":{"file_path":"/a/session.ts"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]},"toolUseResult":{"questions":[{"question":"Home or back?"}],"answers":{"Home or back?":"Back"}}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]},"toolUseResult":"plain text"}`,
	}, "\n")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range readClaudeHistory(path, 40) {
		got = append(got, h.Who+":"+h.Text+strings.Join(h.Steps, "+"))
	}
	want := "you:Fix the login redirect|agent:Looking.|did:Reading session.ts+Editing session.ts|agent:Home or back?|you:Back"
	if strings.Join(got, "|") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, "|"), want)
	}
	if short := readClaudeHistory(path, 2); len(short) != 2 || short[1].Text != "Back" {
		t.Fatalf("limit: %+v", short)
	}
}
