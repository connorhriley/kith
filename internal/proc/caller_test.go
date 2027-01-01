package proc

import (
	"testing"

	"github.com/connorhriley/kith/internal/moduleapi"
)

func TestAgentsCannotActAsTheUser(t *testing.T) {
	const app = "/Users/me/.local/share/kith/Kith.app/"
	rows := []processRow{
		{pid: 10, ppid: 1, tty: "??", path: "/Applications/Claude.app/Contents/MacOS/Claude"},
		{pid: 11, ppid: 10, tty: "??", path: "/Users/me/Library/Application Support/Claude/claude-code/2.1/claude.app/Contents/MacOS/claude"},
		{pid: 12, ppid: 11, tty: "??", path: "/bin/zsh"},
		{pid: 13, ppid: 12, tty: "ttys009", path: "/usr/local/bin/kith-fleet"},
		{pid: 20, ppid: 1, tty: "??", path: "/usr/bin/python3"},
		{pid: 30, ppid: 1, tty: "??", path: app + "Contents/MacOS/kith-menubar"},
		{pid: 40, ppid: 1, tty: "ttys001", path: "/usr/bin/login"},
		{pid: 41, ppid: 40, tty: "ttys001", path: "/bin/zsh"},
		{pid: 42, ppid: 41, tty: "ttys001", path: "/usr/local/bin/kith-fleet"},
		{pid: 60, ppid: 1, tty: "??", path: "/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"},
		{pid: 61, ppid: 60, tty: "??", path: "/Applications/ChatGPT.app/Contents/Resources/codex", args: "app-server"},
		{pid: 62, ppid: 61, tty: "ttys011", path: "/bin/zsh"}, // a command that a thread runs in a terminal
		{pid: 70, ppid: 1, tty: "??", path: "/opt/homebrew/bin/codex", args: "app-server --listen unix"},
		{pid: 71, ppid: 70, tty: "ttys012", path: "/bin/zsh"},
		{pid: 50, ppid: 10, tty: "ttys002", path: "/bin/zsh"}, // a terminal pane in the desktop app
	}
	for pid, ok := range map[int]bool{13: false, 12: false, 20: false, 30: true, 42: true, 50: true, 62: false, 71: false, 99: false} {
		if err := checkUserProcess(rows, pid, app); (err == nil) != ok {
			t.Errorf("pid %d: err = %v, want allowed = %v", pid, err, ok)
		}
	}
}

func TestAttendance(t *testing.T) {
	for args, want := range map[string][2]bool{
		"-p fix it":         {false, false},
		"--print --verbose": {false, false},
		"":                  {true, true},
		"--resume abc":      {true, true},
		"--args-from-env":   {true, true}, // the desktop app
		"-p --input-format stream-json --permission-prompt-tool stdio": {true, false},
		"-p --input-format stream-json":                                {false, false},
	} {
		if prompt, open := attendance(args); prompt != want[0] || open != want[1] {
			t.Errorf("%q = %v %v", args, prompt, open)
		}
	}
}

func TestCodexSubcommand(t *testing.T) {
	for args, want := range map[string]string{
		"exec fix it": "exec", "-m gpt-6 -p work": "", "-c a=b --sandbox read-only exec": "exec", "app-server": "app-server", "": "",
	} {
		if got := codexSubcommand(args); got != want {
			t.Errorf("%q = %q, want %q", args, got, want)
		}
	}
}

func TestWhereIsUser(t *testing.T) {
	app := moduleapi.HostContext{AppBundleID: "com.openai.codex"}
	term := moduleapi.HostContext{AppBundleID: "com.apple.Terminal", TTY: "/dev/ttys001"}
	for _, c := range []struct {
		host  moduleapi.HostContext
		front string
		fleet bool
		want  Attention
	}{
		{app, "com.google.Chrome", false, Away},
		{app, "com.openai.codex", true, AtAgent},
		{term, "dev.kith.app", false, Away},
		{term, "com.apple.Terminal", false, AtAgent},
		{term, "com.apple.Terminal", true, AtFleet},
		{term, "", true, AtFleet}, // Linux
		{moduleapi.HostContext{}, "com.google.Chrome", false, AtAgent},
	} {
		if got := whereIsUser(c.host, c.front, func() bool { return c.fleet }); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
}
