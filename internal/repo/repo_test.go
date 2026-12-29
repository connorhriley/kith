package repo

import (
	"os"
	"testing"
)

// A daemon started by a Git hook must not keep pointing at that hook's repository.
func TestClearGitEnv(t *testing.T) {
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_AUTHOR_DATE"} {
		t.Setenv(name, "from-hook")
	}
	t.Setenv("GIT_SSH_COMMAND", "ssh -i key")
	ClearGitEnv()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_AUTHOR_DATE"} {
		if v, ok := os.LookupEnv(name); ok {
			t.Errorf("%s survived as %q", name, v)
		}
	}
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		t.Error("cleared a setting that does not name a repository")
	}
}
