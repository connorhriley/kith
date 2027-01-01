package moduleapi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const ProtocolVersion = 1

// Attention states ordered by urgency in Fleet's Attention Queue.
const (
	StateBlocked      = "blocked"
	StateNeedsInput   = "needs_input"
	StateReadyToMerge = "ready_to_merge"
	StateWorking      = "working"
	StateIdle         = "idle"
)

// StatePriority ranks attention states (lower number = higher urgency).
func StatePriority(state string) int {
	switch state {
	case StateBlocked:
		return 0
	case StateNeedsInput:
		return 1
	case StateReadyToMerge:
		return 2
	case StateWorking:
		return 3
	case StateIdle:
		return 4
	default:
		return 5
	}
}

// Manifest is returned by `kith-<name> --kith-manifest`.
type Manifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Protocol    int      `json:"protocol"`
	Description string   `json:"description"`
	Aliases     []string `json:"aliases,omitempty"`
	Daemon      bool     `json:"daemon,omitempty"`
}

// InstalledModule pairs a discovered executable on disk with its manifest.
type InstalledModule struct {
	Path     string   `json:"path"`
	Manifest Manifest `json:"manifest"`
}

// HostContext records zero-fork process/terminal/editor context for Jump-to-Window.
type HostContext struct {
	AppBundleID   string `json:"appBundleId,omitempty"`
	AppName       string `json:"appName,omitempty"`
	TermProgram   string `json:"termProgram,omitempty"`
	TermSessionID string `json:"termSessionId,omitempty"`
	AppSessionID  string `json:"appSessionId,omitempty"` // the session's id in the desktop app that shows it
	TmuxPane      string `json:"tmuxPane,omitempty"`
	TTY           string `json:"tty,omitempty"`
	PID           int    `json:"pid,omitempty"`
	CWD           string `json:"cwd,omitempty"`
}

// SessionActivity is Core's ephemeral hook-driven attention state for a session.
type SessionActivity struct {
	State     string `json:"state"`
	Detail    string `json:"detail,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
}

// SessionAnnotation lets a module attach runtime metadata to an existing Core session.
type SessionAnnotation struct {
	Module       string       `json:"module"`
	SessionID    string       `json:"sessionId"`
	State        string       `json:"state,omitempty"`
	StateDetail  string       `json:"stateDetail,omitempty"`
	RunID        string       `json:"runId,omitempty"`
	LogPath      string       `json:"logPath,omitempty"`
	VerifyStatus string       `json:"verifyStatus,omitempty"`
	JumpTarget   *HostContext `json:"jumpTarget,omitempty"`
	UpdatedAt    int64        `json:"updatedAt"`
}

// ModuleRegistration identifies an active sidecar module connected to kithd.
type ModuleRegistration struct {
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	SocketPath   string   `json:"socketPath"`
	Capabilities []string `json:"capabilities,omitempty"`
	PID          int      `json:"pid"`
	TTLSeconds   int      `json:"ttlSeconds,omitempty"`
	RegisteredAt int64    `json:"registeredAt,omitempty"`
	LastSeenAt   int64    `json:"lastSeenAt,omitempty"`
}

// HeaderHint optionally overrides or augments the Kith.app menu bar header subtitle.
type HeaderHint struct {
	Label   string `json:"label"`
	Tone    string `json:"tone,omitempty"` // green | amber | red | muted
	Warning bool   `json:"warning,omitempty"`
}

// MenuAction describes what happens when a user clicks a declarative module menu item.
type MenuAction struct {
	Kind    string         `json:"kind"` // jump | module_action | open_hud | open_path | open_terminal
	Module  string         `json:"module,omitempty"`
	Action  string         `json:"action,omitempty"`
	Path    string         `json:"path,omitempty"`
	Target  *HostContext   `json:"target,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

// MenuItem is a declarative native NSMenuItem rendered cleanly by Kith.app.
type MenuItem struct {
	ID       string      `json:"id,omitempty"`
	Title    string      `json:"title"`
	Subtitle string      `json:"subtitle,omitempty"`
	Brand    string      `json:"brand,omitempty"`
	Symbol   string      `json:"symbol,omitempty"`
	Tone     string      `json:"tone,omitempty"`
	Action   *MenuAction `json:"action,omitempty"`
	Children []MenuItem  `json:"children,omitempty"`
}

// ModuleUI is the declarative menu overlay submitted by a sidecar module via `module.ui.set`.
type ModuleUI struct {
	Module       string      `json:"module"`
	Priority     int         `json:"priority,omitempty"`
	HeaderHint   *HeaderHint `json:"headerHint,omitempty"`
	TopItems     []MenuItem  `json:"topItems,omitempty"`
	SectionTitle string      `json:"sectionTitle,omitempty"`
	SectionItems []MenuItem  `json:"sectionItems,omitempty"`
	UpdatedAt    int64       `json:"updatedAt,omitempty"`
}

// ActionRequest proxies a UI/CLI action from kithd to a registered module's Unix socket.
type ActionRequest struct {
	Module  string         `json:"module"`
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload,omitempty"`
}

// NeedsUser reports an action that only the user may take. An agent that could take it would be landing its own
// work, speaking in the user's name, or giving itself more freedom than it was given.
func (r ActionRequest) NeedsUser() bool {
	switch r.Action {
	case "run.land", "run.pr", "run.discard", "run.followup", "run.update", "run.retry":
		return true
	case "dispatch":
		// Read it the way the module does: JSON field names match whatever their case.
		var d struct {
			Yolo        bool   `json:"yolo"`
			LandingMode string `json:"landingMode"`
		}
		raw, err := json.Marshal(r.Payload)
		if err != nil || json.Unmarshal(raw, &d) != nil {
			return true
		}
		return d.Yolo || strings.EqualFold(strings.TrimSpace(d.LandingMode), "auto_merge")
	}
	return false
}

// ActionResponse is returned by a module handling a proxied `module.action`.
type ActionResponse struct {
	OK       bool           `json:"ok"`
	Message  string         `json:"message,omitempty"`
	Error    string         `json:"error,omitempty"`
	CopyText string         `json:"copyText,omitempty"`
	OpenPath string         `json:"openPath,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

// DiscoveredAgent represents a live coding agent process discovered without prior hook setup.
type DiscoveredAgent struct {
	Client         string      `json:"client"` // claude | codex | gemini | opencode | aider
	PID            int         `json:"pid"`
	PPID           int         `json:"ppid"`
	Comm           string      `json:"comm"`
	Args           string      `json:"args,omitempty"`
	CWD            string      `json:"cwd,omitempty"`
	RepoRoot       string      `json:"repoRoot,omitempty"`
	RepoName       string      `json:"repoName,omitempty"`
	Branch         string      `json:"branch,omitempty"`
	TTY            string      `json:"tty,omitempty"`
	Host           HostContext `json:"host"`
	StartedAt      string      `json:"startedAt,omitempty"`
	TaskTitle      string      `json:"taskTitle,omitempty"`
	LastTool       string      `json:"lastTool,omitempty"`
	ActivityState  string      `json:"activityState,omitempty"`
	ActivityDetail string      `json:"activityDetail,omitempty"`
	LastActivityAt int64       `json:"lastActivityAt,omitempty"`

	// Set only when the client publishes which session a process is running (Claude Code does).
	SessionKey  string `json:"sessionKey,omitempty"`
	SessionName string `json:"sessionName,omitempty"`
	LastPrompt  string `json:"lastPrompt,omitempty"`
	LastMessage string `json:"lastMessage,omitempty"`

	RecentFiles []string `json:"recentFiles,omitempty"` // edited, inside RepoRoot, newest last
}

// DiscoverInstalledModules scans searchDirs for executable `kith-<name>` module binaries
// and probes each with `--kith-manifest` (bounded per binary).
func DiscoverInstalledModules(searchDirs ...string) []InstalledModule {
	seen := make(map[string]bool)
	var out []InstalledModule
	for _, dir := range searchDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasPrefix(name, "kith-") || name == "kith-menubar" {
				continue
			}
			full := filepath.Join(dir, name)
			fi, err := os.Stat(full)
			if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
				continue
			}
			manifest, err := ProbeManifest(full)
			if err != nil || manifest.Name == "" || seen[manifest.Name] {
				continue
			}
			seen[manifest.Name] = true
			out = append(out, InstalledModule{Path: full, Manifest: manifest})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest.Name < out[j].Manifest.Name })
	return out
}

// ProbeManifest runs `<bin> --kith-manifest`. The first launch of a new binary on macOS is scanned by
// the OS and can take several hundred milliseconds, so the bound is generous; warm probes take ~5 ms.
func ProbeManifest(binPath string) (Manifest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "--kith-manifest")
	raw, err := cmd.Output()
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}
