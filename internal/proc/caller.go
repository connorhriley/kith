package proc

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// CheckUserProcess returns an error when pid runs under a coding agent, or is a background process that
// can't be traced to the user. Programs inside trustedDir (Kith's own app) always pass.
func CheckUserProcess(pid int, trustedDir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows := listProcesses(ctx)
	if len(rows) == 0 {
		return fmt.Errorf("couldn't check who sent this")
	}
	return checkUserProcess(rows, pid, trustedDir)
}

func checkUserProcess(rows []processRow, pid int, trustedDir string) error {
	byPID := make(map[int]processRow, len(rows))
	for _, r := range rows {
		byPID[r.pid] = r
	}
	self, ok := byPID[pid]
	if !ok {
		return fmt.Errorf("couldn't check who sent this")
	}
	if trustedDir != "" && strings.HasPrefix(self.path, trustedDir) {
		return nil
	}
	for cur, step := self, 0; step < 40; step++ {
		client := classifyAgentProcess(cur.path, cur.args)
		if client == "" && (isCodexApp(cur.path) || strings.EqualFold(filepath.Base(cur.path), "codex")) {
			client = "codex" // Its server isn't a session of its own, but runs the commands of every thread.
		}
		if client != "" {
			return fmt.Errorf("only you can do this, and the request came from inside %s", client)
		}
		next, ok := byPID[cur.ppid]
		if !ok || cur.ppid <= 1 {
			break
		}
		cur = next
	}
	if self.tty == "" || strings.HasPrefix(self.tty, "?") {
		return fmt.Errorf("only you can do this, from the Kith app or a terminal")
	}
	return nil
}

// Attendance says whether anyone is there to act on what an agent process shows. Agents wait for their hooks,
// so one that waits for the user would hang a script (claude -p, codex exec).
func Attendance(pid int) (canPrompt, staysOpen bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, r := range listProcesses(ctx) {
		if r.pid == pid {
			if strings.EqualFold(filepath.Base(r.path), "codex") {
				switch codexSubcommand(r.args) {
				case "exec", "e", "review":
					return false, false
				}
				return true, false
			}
			return attendance(r.args)
		}
	}
	return false, false
}

func attendance(args string) (canPrompt, staysOpen bool) {
	print, host := false, false
	for _, a := range strings.Fields(args) {
		host = host || strings.HasPrefix(a, "--permission-prompt-tool") // a program that shows prompts itself
		short := strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "p")
		print = print || short || a == "--print"
	}
	return !print || host, !print
}

// ReadTail returns up to the last max bytes of a file.
func ReadTail(path string, max int64) []byte { return readTailBytes(path, max) }
