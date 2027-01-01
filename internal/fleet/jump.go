package fleet

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
)

// Desktop apps that show all their sessions in one window, and the link that opens one of them.
var appSessionLinks = map[string]struct {
	id   *regexp.Regexp
	link string
}{
	"com.anthropic.claudefordesktop": {regexp.MustCompile(`^local_[A-Za-z0-9-]{1,64}$`), "claude://code/continue?session="},
	"com.openai.codex":               {regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`), "codex://threads/"},
}

// appSessionURL returns "" when target isn't a session in one of those apps.
func appSessionURL(target moduleapi.HostContext) string {
	app, ok := appSessionLinks[target.AppBundleID]
	if !ok || !app.id.MatchString(target.AppSessionID) {
		return ""
	}
	return app.link + target.AppSessionID
}

// Open focuses the agent's window. A prompt Kith is holding goes back to the agent, so it is there to answer.
func Open(it Item) (string, error) {
	yieldAsk(daemon.NewClient(""), it.Client, it.SessionKey)
	return Jump(it.Host)
}

func yieldAsk(dc *daemon.Client, client, sessionKey string) {
	if client != "codex" || sessionKey == "" {
		return
	}
	var ignored map[string]any
	_ = dc.Call("session.defer", engine.SessionAsk{SessionKey: sessionKey}, &ignored)
}

// Jump focuses the exact terminal tab, tmux pane, editor window, or desktop app hosting target.
// Uses injection-safe `osascript -e 'on run argv' -- ...` on macOS (never interpolating untrusted strings).
func Jump(target moduleapi.HostContext) (string, error) {
	if target.TmuxPane == "" {
		target.TmuxPane = tmuxPaneOn(target.TTY)
	}
	if runtime.GOOS != "darwin" {
		if target.TmuxPane != "" {
			if _, err := jumpTmux(target.TmuxPane); err == nil {
				return "Switched to tmux pane " + target.TmuxPane, nil
			}
		}
		if target.CWD != "" {
			return fmt.Sprintf("Session lives at %s (PID %d)", target.CWD, target.PID), nil
		}
		return "", fmt.Errorf("window focusing is currently supported on macOS and tmux")
	}

	// 0. Bringing one of these apps forward isn't enough.
	if link := appSessionURL(target); link != "" {
		if exec.Command("/usr/bin/open", "-b", target.AppBundleID, link).Run() == nil {
			return "Opened in " + target.AppName, nil
		}
	}

	// 1. tmux pane takes highest priority inside any terminal host.
	if target.TmuxPane != "" {
		if tty, err := jumpTmux(target.TmuxPane); err == nil {
			if target.AppName == "" && tty == "" {
				return "Switched to tmux pane " + target.TmuxPane + ", but no terminal is showing tmux", nil
			}
			target.TTY = tty // Now bring forward the terminal that shows tmux.
		}
	}

	lowApp := strings.ToLower(target.AppName)
	lowTerm := strings.ToLower(target.TermProgram)

	// 2. Terminal.app exact tab match by controlling TTY (/dev/ttysNNN).
	var autoDenied bool
	if (lowApp == "terminal" || lowTerm == "apple_terminal") && target.TTY != "" {
		if err := jumpTerminalTTY(target.TTY); err == nil {
			return "Focused Terminal tab " + target.TTY, nil
		} else if isAutomationDenied(err) {
			autoDenied = true
		}
	}

	// 3. iTerm2 exact session match by TTY or ITERM_SESSION_ID.
	if (lowApp == "iterm2" || lowTerm == "iterm.app") && (target.TTY != "" || target.TermSessionID != "") {
		if err := jumpITerm(target.TTY, target.TermSessionID); err == nil {
			return "Focused iTerm2 session", nil
		} else if isAutomationDenied(err) {
			autoDenied = true
		}
	}

	// 3b. Kitty / WezTerm direct pane focus when remote control is available.
	if (lowApp == "kitty" || lowTerm == "kitty") && target.CWD != "" {
		if exec.Command("kitty", "@", "focus-window", "--match", "cwd:"+target.CWD).Run() == nil {
			_ = activateMacApp("kitty", "net.kovidgoyal.kitty")
			return "Focused kitty window", nil
		}
	}
	if lowApp == "wezterm" || lowTerm == "wezterm" {
		_ = activateMacApp("WezTerm", "com.github.wez.wezterm")
		return "Focused WezTerm", nil
	}

	// 4. Cursor / VS Code / Antigravity / Zed workspace window focus.
	// Opening the folder brings up the window that already has it, and needs no command-line helper.
	if target.CWD != "" {
		switch lowApp {
		case "cursor", "visual studio code", "zed":
			if exec.Command("/usr/bin/open", "-b", target.AppBundleID, target.CWD).Run() == nil {
				return "Opened " + filepath.Base(target.CWD) + " in " + target.AppName, nil
			}
		}
	}

	// 5. Fallback: if we have a TTY even when AppName wasn't set, try Terminal then iTerm2.
	if target.TTY != "" {
		if err := jumpTerminalTTY(target.TTY); err == nil {
			return "Focused Terminal tab " + target.TTY, nil
		} else if isAutomationDenied(err) {
			autoDenied = true
		}
		if err := jumpITerm(target.TTY, target.TermSessionID); err == nil {
			return "Focused iTerm2 session " + target.TTY, nil
		} else if isAutomationDenied(err) {
			autoDenied = true
		}
	}

	// 6. Activate GUI app directly by bundle ID or display name (Claude Desktop, Ghostty, Warp, WezTerm, etc.).
	if target.AppName != "" || target.AppBundleID != "" {
		if err := activateMacApp(target.AppName, target.AppBundleID); err == nil {
			label := target.AppName
			if label == "" {
				label = target.AppBundleID
			}
			if autoDenied {
				return "Activated " + label + " (allow Automation in System Settings for exact tab focus)", nil
			}
			return "Focused " + label, nil
		}
	}

	if autoDenied {
		return "", fmt.Errorf("macOS denied Automation access; allow Terminal/iTerm2 under System Settings -> Privacy & Security -> Automation")
	}
	return "", fmt.Errorf("could not resolve a jump target for PID %d", target.PID)
}

func tmux(args ...string) (string, error) {
	bin, err := exec.LookPath("tmux")
	if err != nil { // A login service doesn't have Homebrew on its PATH.
		for _, p := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux"} {
			if _, statErr := os.Stat(p); statErr == nil {
				bin, err = p, nil
				break
			}
		}
	}
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).Output()
	return strings.TrimSpace(string(out)), err
}

// tmuxPaneOn finds the pane whose terminal is tty, for agents no hook has reported a pane for.
func tmuxPaneOn(tty string) string {
	if tty == "" {
		return ""
	}
	out, _ := tmux("list-panes", "-a", "-F", "#{pane_tty} #{pane_id}")
	for line := range strings.SplitSeq(out, "\n") {
		if on, pane, ok := strings.Cut(line, " "); ok && on == tty {
			return pane
		}
	}
	return ""
}

// jumpTmux shows pane and returns the terminal that tmux is attached to, or "" when it is detached.
func jumpTmux(pane string) (tty string, err error) {
	if _, err := tmux("select-window", "-t", pane); err != nil {
		return "", err
	}
	if _, err := tmux("select-pane", "-t", pane); err != nil {
		return "", err
	}
	clients := func() string {
		out, _ := tmux("list-clients", "-t", pane, "-F", "#{client_tty}")
		first, _, _ := strings.Cut(out, "\n")
		return first
	}
	if tty = clients(); tty == "" {
		// Nothing shows this session: switch the terminal used last over to it.
		if _, err := tmux("switch-client", "-t", pane); err == nil {
			tty = clients()
		}
	}
	return tty, nil
}

func jumpTerminalTTY(tty string) error {
	script := []string{
		"-e", "on run argv",
		"-e", "set targetTTY to item 1 of argv",
		"-e", "tell application \"Terminal\"",
		"-e", "  repeat with w in windows",
		"-e", "    repeat with t in tabs of w",
		"-e", "      if (tty of t) is targetTTY then",
		"-e", "        set selected of t to true",
		"-e", "        set index of w to 1",
		"-e", "        activate",
		"-e", "        return \"OK\"",
		"-e", "      end if",
		"-e", "    end repeat",
		"-e", "  end repeat",
		"-e", "end tell",
		"-e", "error \"not found\"",
		"-e", "end run",
		"--", tty,
	}
	out, err := exec.Command("/usr/bin/osascript", script...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func jumpITerm(tty, sessionID string) error {
	script := []string{
		"-e", "on run argv",
		"-e", "set targetTTY to item 1 of argv",
		"-e", "set targetID to item 2 of argv",
		"-e", "tell application \"iTerm2\"",
		"-e", "  repeat with w in windows",
		"-e", "    repeat with tb in tabs of w",
		"-e", "      repeat with s in sessions of tb",
		"-e", "        set matched to false",
		"-e", "        if targetTTY is not \"\" and (tty of s) is targetTTY then set matched to true",
		"-e", "        if targetID is not \"\" and targetID contains (unique ID of s) then set matched to true",
		"-e", "        if matched then",
		"-e", "          select tb",
		"-e", "          select s",
		"-e", "          select w",
		"-e", "          activate",
		"-e", "          return \"OK\"",
		"-e", "        end if",
		"-e", "      end repeat",
		"-e", "    end repeat",
		"-e", "  end repeat",
		"-e", "end tell",
		"-e", "error \"not found\"",
		"-e", "end run",
		"--", tty, sessionID,
	}
	out, err := exec.Command("/usr/bin/osascript", script...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func isAutomationDenied(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "-1743") || strings.Contains(s, "not authorized to send apple events")
}

func activateMacApp(appName, bundleID string) error {
	if bundleID != "" {
		if err := exec.Command("/usr/bin/open", "-b", bundleID).Run(); err == nil {
			return nil
		}
	}
	if appName != "" {
		return exec.Command("/usr/bin/open", "-a", appName).Run()
	}
	return fmt.Errorf("missing app name and bundle id")
}
