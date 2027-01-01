package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestOnlyQuestionsNeedInputWhileAToolIsPending(t *testing.T) {
	for tool, want := range map[string]string{
		"Bash":            moduleapi.StateWorking,
		"AskUserQuestion": moduleapi.StateNeedsInput,
		"ExitPlanMode":    moduleapi.StateNeedsInput,
	} {
		home, cwd := t.TempDir(), "/work/app"
		dir := filepath.Join(home, ".claude", "projects", encodeClaudeProjectDir(cwd))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(dir, "s.jsonl")
		lines := `{"type":"user","message":{"role":"user","content":"run the tests"}}` + "\n" +
			fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","name":%q,"input":{}}]}}`, tool) + "\n"
		if err := os.WriteFile(log, []byte("{}\n"+lines), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Minute)
		if err := os.Chtimes(log, old, old); err != nil {
			t.Fatal(err)
		}
		if got := inspectClaudeTranscript(home, cwd); got.ActivityState != want {
			t.Errorf("%s pending for 2m: %s (%s), want %s", tool, got.ActivityState, got.ActivityDetail, want)
		}
	}
}
