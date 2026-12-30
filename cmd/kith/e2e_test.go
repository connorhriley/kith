package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
)

func buildTestBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kith")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}
	return bin
}

func makeSandboxEnv(t *testing.T) ([]string, string) {
	t.Helper()
	home := t.TempDir()
	// Keep Unix socket path short (<104 bytes on macOS).
	sockDir, err := os.MkdirTemp("/tmp", "kith-t-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "d.sock")
	env := append(os.Environ(),
		"KITH_HOME="+home,
		"KITH_STATE_DIR="+filepath.Join(home, ".local/share/kith"),
		"KITH_SOCKET="+sock,
	)
	return env, sock
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.ts"), []byte("export const a = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.ts"), []byte("export const b = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
}

func TestBinaryEndToEndHooksCommitMCPAndMultiRepo(t *testing.T) {
	bin := buildTestBinary(t)
	env, sock := makeSandboxEnv(t)
	t.Cleanup(func() {
		// Cleanly shut down test daemon.
		cmd := exec.Command(bin, "uninstall", "--dry-run")
		cmd.Env = env
		_ = cmd.Run()
		// Direct shutdown over socket via doctor/daemon cleanup if running.
		c := exec.Command("sh", "-c", fmt.Sprintf(`printf '{"method":"shutdown"}\n' | nc -U %q >/dev/null 2>&1 || true`, sock))
		_ = c.Run()
	})

	workspace := t.TempDir()
	repoA := filepath.Join(workspace, "platform")
	repoB := filepath.Join(workspace, "core")
	initGitRepo(t, repoA)
	initGitRepo(t, repoB)

	runCLI := func(stdin string, args ...string) (string, string, int) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Dir = workspace
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %v: %v", args, err)
			}
		}
		return outBuf.String(), errBuf.String(), code
	}

	// 1. Out-of-repo edit (e.g. /tmp/memory.md) passes through silently even from repo cwd.
	_, _, code := runCLI(
		`{"session_id":"s1","cwd":"`+repoA+`","tool_name":"Write","tool_input":{"file_path":"/tmp/kith-outside-ok.md"}}`,
		"hook", "pre", "--client", "claude",
	)
	if code != 0 {
		t.Fatalf("out-of-repo edit returned exit %d, want 0", code)
	}

	// 2. Multi-repo parent CWD (/workspace) routes hook by tool_input.file_path into platform/a.ts!
	_, _, code = runCLI(
		`{"session_id":"s1","cwd":"`+workspace+`","tool_name":"Edit","tool_input":{"file_path":"`+filepath.Join(repoA, "a.ts")+`"}}`,
		"hook", "pre", "--client", "claude",
	)
	if code != 0 {
		t.Fatalf("s1 edit in platform returned %d, want 0", code)
	}

	// 3. Second session editing platform/a.ts is denied (Claude exit 2, Cursor JSON permission=deny).
	_, stderr, code := runCLI(
		`{"session_id":"s2","cwd":"`+workspace+`","tool_name":"Edit","tool_input":{"file_path":"`+filepath.Join(repoA, "a.ts")+`"}}`,
		"hook", "pre", "--client", "claude",
	)
	if code != 2 || !strings.Contains(stderr, "KITH LOCK GUARD") {
		t.Fatalf("expected Claude deny exit 2, got code=%d stderr=%q", code, stderr)
	}

	stdout, _, code := runCLI(
		`{"conversation_id":"c2","cwd":"`+repoA+`","tool_name":"Edit","tool_input":{"file_path":"a.ts"}}`,
		"hook", "pre", "--client", "cursor",
	)
	if code != 2 || !strings.Contains(stdout, `"permission":"deny"`) {
		t.Fatalf("expected Cursor JSON deny, got code=%d stdout=%q", code, stdout)
	}

	// 4. Multi-repo status shows both platform (active) and core (idle).
	statusOut, _, code := runCLI("", "status", workspace)
	if code != 0 || !strings.Contains(statusOut, "2 repositories") || !strings.Contains(statusOut, "Idle repos (1): core") {
		t.Fatalf("unexpected multi-repo status (code=%d):\n%s", code, statusOut)
	}

	// 5. Safe scoped `kith commit` refuses peer-locked file a.ts and commits b.ts cleanly.
	if err := os.WriteFile(filepath.Join(repoA, "a.ts"), []byte("export const a = 99;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoA, "b.ts"), []byte("export const b = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runCLI("", "commit", "--repo", repoA, "--session", "other-agent", "-m", "steal", "a.ts")
	if code == 0 || !strings.Contains(errOut, "locked by active session") {
		t.Fatalf("expected commit of peer-locked a.ts to fail, code=%d err=%q", code, errOut)
	}
	commitOut, errOut, code := runCLI("", "commit", "--repo", repoA, "--session", "other-agent", "-m", "update b", "b.ts")
	if code != 0 || !strings.Contains(commitOut, "b.ts") {
		t.Fatalf("expected scoped commit of b.ts to succeed, code=%d out=%q err=%q", code, commitOut, errOut)
	}

	// 6. Compact 6-tool MCP stdio round-trip (initialize -> tools/list -> kith_work -> kith_finish).
	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kith_work","arguments":{"repo":"` + repoB + `","title":"API cleanup"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kith_resource","arguments":{"repo":"` + repoB + `","action":"acquire_port","name":"web","basePort":4600}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"kith_finish","arguments":{"repo":"` + repoB + `","summary":"Finished API cleanup"}}}`,
	}, "\n") + "\n"
	mcpOut, mcpErr, code := runCLI(mcpInput, "mcp", "--repo", repoB)
	if code != 0 {
		t.Fatalf("mcp failed code=%d stderr=%q", code, mcpErr)
	}
	lines := strings.Split(strings.TrimSpace(mcpOut), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 MCP responses, got %d:\n%s", len(lines), mcpOut)
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 6 {
		t.Fatalf("expected exactly 6 compact MCP tools, got %d", len(listResp.Result.Tools))
	}
	// Verify kith_work with omitted scopeGlobs did NOT lock `**`.
	statusB, _, _ := runCLI("", "status", repoB, "--json")
	if strings.Contains(statusB, `"pattern": "**"`) {
		t.Fatalf("kith_work with omitted scopeGlobs must not lock **:\n%s", statusB)
	}

	// 7. Doctor passes against live daemon & repo, and outside a Git repo too.
	docOut, _, code := runCLI("", "doctor", repoA)
	if code != 0 || !strings.Contains(docOut, "Kith doctor: passed") {
		t.Fatalf("doctor failed (code=%d):\n%s", code, docOut)
	}
	nonRepoDir := t.TempDir()
	docNonRepo, _, code := runCLI("", "doctor", nonRepoDir)
	if code != 0 || !strings.Contains(docNonRepo, "Kith doctor: passed") {
		t.Fatalf("doctor outside git repo should pass (code=%d):\n%s", code, docNonRepo)
	}

	// 7b. `kith <dir>` routes directly to status; `kith gc --dry-run` previews without mutating;
	// `kith handoff write` parses flags after positional files; `kith worktree create <name>` uses positional name.
	dirOut, dirErr, code := runCLI("", repoA)
	if code != 0 || !strings.Contains(dirOut, "Kith") {
		t.Fatalf("`kith <dir>` failed code=%d stderr=%q stdout=%q", code, dirErr, dirOut)
	}
	gcDryOut, gcDryErr, code := runCLI("", "gc", "--dry-run", repoA)
	if code != 0 || !strings.Contains(gcDryOut, "Kith GC (dry-run):") {
		t.Fatalf("`kith gc --dry-run` failed code=%d stderr=%q stdout=%q", code, gcDryErr, gcDryOut)
	}
	hoOut, hoErr, code := runCLI("", "handoff", "write", "src/a.ts", "--summary", "flag after file", "--repo", repoA)
	if code != 0 || !strings.Contains(hoOut, "Recorded handoff") {
		t.Fatalf("`kith handoff write` interspersed flags failed code=%d stderr=%q stdout=%q", code, hoErr, hoOut)
	}
	wtOut, wtErr, code := runCLI("", "worktree", "create", "named-feat", "--repo", repoA, "--json")
	if code != 0 || !strings.Contains(wtOut, `"branch": "kith/named-feat"`) {
		t.Fatalf("`kith worktree create <name>` failed code=%d stderr=%q stdout=%q", code, wtErr, wtOut)
	}

	// 7c. Global daemon enforcement mode governs `kith hook pre` when --enforcement is omitted.
	dc := daemon.NewClient(sock)
	var enfResp map[string]string
	if err := dc.Call("config.set", map[string]string{"enforcement": "warn"}, &enfResp); err != nil {
		t.Fatalf("config.set warn failed: %v", err)
	}
	// Agent A locks src/enf.ts; Agent B tries to edit under global warn mode -> allowed with warning!
	enfFile := filepath.Join(repoA, "src", "enf.ts")
	_ = os.WriteFile(enfFile, []byte("export const e = 1;\n"), 0o644)
	pLock := fmt.Sprintf(`{"session_id":"enf-a","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":%q}}`, repoA, enfFile)
	if _, stderr, c := runCLI(pLock, "hook", "pre", "--client", "claude"); c != 0 {
		t.Fatalf("enf-a lock failed code=%d stderr=%q", c, stderr)
	}
	pWarn := fmt.Sprintf(`{"session_id":"enf-b","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":%q}}`, repoA, enfFile)
	warnOut, warnErr, code := runCLI(pWarn, "hook", "pre", "--client", "claude")
	if code != 0 || !strings.Contains(warnOut, "[KITH WARNING]") {
		t.Fatalf("expected global warn mode to allow with warning, got code=%d stdout=%q stderr=%q", code, warnOut, warnErr)
	}
	if err := dc.Call("config.set", map[string]string{"enforcement": "block"}, &enfResp); err != nil {
		t.Fatalf("config.set block failed: %v", err)
	}
	_, blockErr, code := runCLI(pWarn, "hook", "pre", "--client", "claude")
	if code != 2 || !strings.Contains(blockErr, "[KITH LOCK GUARD]") {
		t.Fatalf("expected global block mode to deny (code 2), got code=%d stderr=%q", code, blockErr)
	}

	// 8. 15-way parallel cold binary hook stress benchmark.
	t0 := time.Now()
	var wg sync.WaitGroup
	wg.Add(15)
	for i := range 15 {
		i := i
		go func() {
			defer wg.Done()
			payload := fmt.Sprintf(`{"session_id":"par-%d","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"src/p_%d.ts"}}`, i, repoB, i)
			_, stderr, c := runCLI(payload, "hook", "pre", "--client", "claude")
			if c != 0 {
				t.Errorf("parallel hook %d failed code=%d stderr=%q", i, c, stderr)
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(t0)
	t.Logf("15 parallel cold binary `kith hook pre` calls finished in %s", elapsed.Round(time.Millisecond))
}
