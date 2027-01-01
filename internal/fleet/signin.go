package fleet

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SignIn says that an agent's command is signed out, and which command signs it in.
type SignIn struct {
	Runner  string `json:"runner"`
	Command string `json:"command"`
}

// signedOut reports whether the run failed because its agent has to sign in, in the words of explainFailure.
func (r RunRecord) signedOut() bool {
	return r.Status == RunFailed && strings.Contains(r.StatusDetail, " is signed out. ")
}

// signInCommand is what to run in a terminal to sign runner in, or empty when Fleet doesn't know.
func signInCommand(runner string) string {
	args := map[string]string{"claude": " auth login", "codex": " login"}[runner]
	bin := resolveBinary(runner)
	if args == "" || bin == "" {
		return ""
	}
	return "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'" + args
}

type signInCheck struct {
	out bool
	at  time.Time
}

// signInChecks remembers what each agent's own status command said. The form asks every few seconds.
type signInChecks struct {
	mu   sync.Mutex
	last map[string]signInCheck
}

func (c *signInChecks) signedOut(runner string) bool {
	c.mu.Lock()
	got, ok := c.last[runner]
	c.mu.Unlock()
	keep := time.Minute
	if got.out {
		keep = 3 * time.Second // You may be signing in right now.
	}
	if !ok || time.Since(got.at) > keep {
		got = signInCheck{out: runnerSignedOut(runner), at: time.Now()}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.last == nil {
			c.last = make(map[string]signInCheck)
		}
		c.last[runner] = got
	}
	return got.out
}

// missingSignIns lists the installed agents that say they are signed out.
func (s *Service) missingSignIns() []SignIn {
	found := make([]*SignIn, 2)
	var wg sync.WaitGroup
	for i, runner := range []string{"claude", "codex"} {
		wg.Go(func() {
			if command := signInCommand(runner); command != "" && s.signIns.signedOut(runner) {
				found[i] = &SignIn{Runner: runner, Command: command}
			}
		})
	}
	wg.Wait()
	var out []SignIn
	for _, f := range found {
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}

// runnerSignedOut asks the agent's own command. Only a clear no counts: a slow, old or unusual setup is
// taken to be signed in, because the run itself will say otherwise.
func runnerSignedOut(runner string) bool {
	bin := resolveBinary(runner)
	if bin == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	run := func(args ...string) string {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.WaitDelay = 200 * time.Millisecond
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	switch runner {
	case "claude":
		if claudeUsesOwnToken() {
			return false
		}
		var st struct {
			LoggedIn   *bool  `json:"loggedIn"`
			AuthMethod string `json:"authMethod"`
		}
		out := run("auth", "status")
		at := strings.Index(out, "{")
		return at >= 0 && json.Unmarshal([]byte(out[at:]), &st) == nil && st.LoggedIn != nil && !*st.LoggedIn && st.AuthMethod == "none"
	case "codex":
		return strings.HasPrefix(strings.TrimSpace(run("login", "status")), "Not logged in")
	}
	return false
}

// claudeUsesOwnToken spots setups that work although `claude auth status` calls them signed out.
func claudeUsesOwnToken() bool {
	if os.Getenv("ANTHROPIC_AUTH_TOKEN") != "" {
		return true
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	return strings.Contains(string(raw), `"ANTHROPIC_AUTH_TOKEN"`) || strings.Contains(string(raw), `"apiKeyHelper"`)
}
