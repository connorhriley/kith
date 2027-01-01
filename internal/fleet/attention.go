package fleet

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
)

// Item represents one unified row in Kith Fleet's Attention Queue:
// either a Core-tracked session, a Kith Dispatch run, or a zero-config discovered agent process.
type Item struct {
	ID           string                `json:"id"`
	Kind         string                `json:"kind"` // session | run | discovered
	Client       string                `json:"client"`
	Title        string                `json:"title"`
	Subtitle     string                `json:"subtitle,omitempty"`
	State        string                `json:"state"` // blocked | needs_input | ready_to_merge | working | idle
	StateDetail  string                `json:"stateDetail,omitempty"`
	RepoName     string                `json:"repoName,omitempty"`
	RepoRoot     string                `json:"repoRoot,omitempty"`
	CheckoutPath string                `json:"checkoutPath,omitempty"`
	Branch       string                `json:"branch,omitempty"`
	PID          int                   `json:"pid,omitempty"`
	SessionID    string                `json:"sessionId,omitempty"`
	RunID        string                `json:"runId,omitempty"`
	RunStatus    string                `json:"runStatus,omitempty"` // queued | running | ready_to_merge | blocked | failed | needs_review
	LogPath      string                `json:"logPath,omitempty"`
	LockedFiles  []string              `json:"lockedFiles,omitempty"`
	RecentFiles  []string              `json:"recentFiles,omitempty"`
	Host         moduleapi.HostContext `json:"host"`
	UpdatedAt    int64                 `json:"updatedAt"`
	Wired        bool                  `json:"wired"`            // true if tracked by Kith hooks/MCP/Dispatch; false if only discovered
	Places       []string              `json:"places,omitempty"` // every repo the agent is working in, its main one first
	LastPrompt   string                `json:"lastPrompt,omitempty"`
	LastMessage  string                `json:"lastMessage,omitempty"`

	SessionKey     string `json:"sessionKey,omitempty"` // the client's own session id
	ReplyVia       string `json:"replyVia,omitempty"`   // how a reply can reach it; empty when it can't take one
	PendingReply   string `json:"pendingReply,omitempty"`
	ReplyDelivered bool   `json:"replyDelivered,omitempty"`
	Ask            *Ask   `json:"ask,omitempty"` // an open prompt that can be answered from here
	Added          int    `json:"added,omitempty"`
	Removed        int    `json:"removed,omitempty"`

	Landing   *Landing     `json:"landing,omitempty"`   // what would happen if this landed now
	PR        *PullRequest `json:"pr,omitempty"`        // its pull request
	CanOpenPR bool         `json:"canOpenPR,omitempty"` // the repository has a remote, and gh is installed

	CanRetry bool    `json:"canRetry,omitempty"` // it failed, and run.retry starts it again
	SignIn   *SignIn `json:"signIn,omitempty"`   // it failed because its agent was signed out

	canWake bool // it is idle, and a message starts a new turn
}

// Routes for a reply.
const (
	ReplyAnswer   = "answer"    // it is showing a prompt, and this answers it
	ReplyWake     = "wake"      // it is idle, and a message starts its next turn
	ReplyNextStep = "next_step" // Kith's hook hands it over while the agent works
	ReplyFollowUp = "followup"  // a finished run picks its work back up in the same worktree
	ReplyPaste    = "paste"     // nothing can deliver it: copy it and open the agent's window
)

// setReplyRoute decides how a reply can reach it. A prompt that Fleet can't answer blocks the agent, so no
// hook runs until it is answered in its own window.
func (it *Item) setReplyRoute() {
	switch {
	case it.RunID != "":
		if it.State != moduleapi.StateWorking && canFollowUp(it.Client, it.RunStatus, it.Branch) {
			it.ReplyVia = ReplyFollowUp
		}
	case it.Ask != nil:
		it.ReplyVia = ReplyAnswer
	case it.canWake && it.State != moduleapi.StateWorking:
		it.ReplyVia = ReplyWake
	case (it.Client == "claude" || it.Client == "codex") && it.Wired && it.SessionKey != "" && it.State == moduleapi.StateWorking:
		it.ReplyVia = ReplyNextStep
	default:
		it.ReplyVia = ReplyPaste
	}
}

func canFollowUp(runner, status, branch string) bool {
	switch status {
	case RunReadyToMerge, RunNeedsReview, RunBlocked, RunFailed:
		return branch != "" && runner != "cmd"
	}
	return false
}

// Snapshot is the complete Fleet view served to the TUI, macOS SwiftUI HUD, CLI, and NSMenu.
type Snapshot struct {
	GeneratedAt int64        `json:"generatedAt"`
	Attention   []Item       `json:"attention"` // sorted: blocked -> needs_input -> ready_to_merge -> working -> idle
	Runs        []RunRecord  `json:"runs,omitempty"`
	Repos       []RepoDigest `json:"repos,omitempty"`
	Counts      StateCounts  `json:"counts"`
	Headline    string       `json:"headline"` // the whole fleet in one sentence
}

var numberWords = []string{"No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"}

// Headline says what the fleet is doing, most urgent first: "One is waiting for you, two are working."
func Headline(c StateCounts) string {
	var parts []string
	add := func(n int, rest string) {
		if n == 0 {
			return
		}
		word := fmt.Sprint(n)
		if n < len(numberWords) {
			word = numberWords[n]
			if len(parts) > 0 {
				word = strings.ToLower(word)
			}
		}
		verb := " are "
		if n == 1 {
			verb = " is "
		}
		parts = append(parts, word+verb+rest)
	}
	add(c.Blocked, "stuck")
	add(c.NeedsInput, "waiting for you")
	add(c.ReadyToMerge, "ready to land")
	add(c.Working, "working")
	add(c.Queued, "in line")
	if len(parts) == 0 {
		add(c.Idle, "finished")
	}
	if len(parts) == 0 {
		return "No agents running."
	}
	return strings.Join(parts, ", ") + "."
}

// StateLabel is the word people see for a state.
func StateLabel(state string) string {
	switch state {
	case moduleapi.StateBlocked:
		return "Stuck"
	case moduleapi.StateNeedsInput:
		return "Waiting for you"
	case moduleapi.StateReadyToMerge:
		return "Ready to land"
	case moduleapi.StateWorking:
		return "Working"
	}
	return "Finished"
}

// Label is StateLabel, except for a task that has not started.
func (it *Item) Label() string {
	if it.RunStatus == RunQueued {
		return "In line"
	}
	return StateLabel(it.State)
}

func agentRowID(a moduleapi.DiscoveredAgent) string {
	if a.PID == 0 { // One of several sessions inside an app.
		return a.Client + ":" + a.SessionKey
	}
	return fmt.Sprintf("pid:%d", a.PID)
}

// mergeAgentRows folds the Core sessions of one agent process into a single row. Core keeps one session
// per repository, but a person sees one agent. asked holds when Core last recorded activity for each row.
func mergeAgentRows(a moduleapi.DiscoveredAgent, rows []Item, asked map[string]int64) Item {
	slices.SortStableFunc(rows, func(x, y Item) int {
		if hx, hy := x.RepoRoot == a.RepoRoot, y.RepoRoot == a.RepoRoot; hx != hy {
			if hx {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(len(y.RecentFiles), len(x.RecentFiles)); c != 0 {
			return c
		}
		return cmp.Compare(y.UpdatedAt, x.UpdatedAt)
	})
	it := rows[0]
	it.ID = agentRowID(a)
	if len(it.RecentFiles) == 0 {
		it.RecentFiles = a.RecentFiles
	}
	it.Title = firstNonEmptyStr(a.SessionName, it.Title)
	it.State, it.Subtitle = a.ActivityState, a.ActivityDetail
	it.LastPrompt, it.LastMessage, it.SessionKey = a.LastPrompt, a.LastMessage, a.SessionKey
	it.UpdatedAt = a.LastActivityAt
	it.Host = a.Host
	it.LockedFiles = nil
	var newest int64
	for _, r := range rows {
		// Only a hook running inside the agent can see these.
		it.Host.TmuxPane = firstNonEmptyStr(it.Host.TmuxPane, r.Host.TmuxPane)
		it.Host.TermSessionID = firstNonEmptyStr(it.Host.TermSessionID, r.Host.TermSessionID)
		newest = max(newest, asked[r.ID])
	}
	for i, r := range rows {
		it.Places = append(it.Places, r.RepoName)
		for _, l := range r.LockedFiles {
			if i > 0 {
				l = r.RepoName + "/" + l
			}
			it.LockedFiles = append(it.LockedFiles, l)
		}
		// Core clears a question at the next tool call, but in the repository of that call.
		waiting := r.State == moduleapi.StateNeedsInput && asked[r.ID] >= newest &&
			(a.ActivityState == moduleapi.StateWorking || asked[r.ID] >= a.LastActivityAt)
		urgent := r.State == moduleapi.StateBlocked || waiting ||
			(r.State == moduleapi.StateReadyToMerge && a.ActivityState == moduleapi.StateIdle)
		if urgent && moduleapi.StatePriority(r.State) < moduleapi.StatePriority(it.State) {
			it.State, it.Subtitle = r.State, r.StateDetail
		}
	}
	it.StateDetail = it.Subtitle
	return it
}

// RepoDigest summarizes one tracked repository for the HUD/TUI repo picker.
type RepoDigest struct {
	Name         string `json:"name"`
	Root         string `json:"root"`
	Branch       string `json:"branch,omitempty"`
	WorkflowMode string `json:"workflowMode,omitempty"`
	DirtyCount   int    `json:"dirtyCount"`
	ActiveCount  int    `json:"activeCount"`
	LockCount    int    `json:"lockCount"`
}

// StateCounts aggregates attention states across all Fleet items.
type StateCounts struct {
	Blocked      int `json:"blocked"`
	NeedsInput   int `json:"needsInput"`
	ReadyToMerge int `json:"readyToMerge"`
	Working      int `json:"working"`
	Idle         int `json:"idle"`
	Queued       int `json:"queued"` // tasks that have not started
	Discovered   int `json:"discovered"`
}

// DeriveSnapshot merges Core's WorkspaceStatus, Dispatch runs, and zero-config discovered OS agents
// into a single deduplicated, urgency-ordered Attention Queue.
func DeriveSnapshot(ws *engine.WorkspaceStatus, runs []RunRecord, discovered []moduleapi.DiscoveredAgent, live engine.SessionLive) Snapshot {
	now := time.Now().UnixMilli()
	var items []Item
	var repos []RepoDigest

	// Processes whose exact session is known; their Core sessions become one row.
	known := make(map[int]moduleapi.DiscoveredAgent)
	for _, a := range discovered {
		if a.SessionKey != "" && a.PID > 0 {
			known[a.PID] = a
		}
	}
	// An app runs several sessions in one process, so those are matched by their own id.
	knownKey := make(map[string]moduleapi.DiscoveredAgent)
	for _, a := range discovered {
		if a.SessionKey != "" && a.Client == "codex" {
			knownKey[a.Client+":"+a.SessionKey] = a
		}
	}
	rowsByPID := make(map[int][]Item)
	rowsByKey := make(map[string][]Item)
	asked := make(map[string]int64)

	seenPIDs := make(map[int]bool)
	seenRunSessions := make(map[string]bool)

	// 1. Dispatched runs (authoritative for ready_to_merge, running, queued, and failed runs).
	for _, r := range runs {
		if r.Status == RunMerged || r.Status == RunDiscarded || r.Status == RunCancelled {
			continue
		}
		if r.SessionID != "" {
			seenRunSessions[r.SessionID] = true
		}
		if r.PID > 0 {
			seenPIDs[r.PID] = true
		}
		state := moduleapi.StateWorking
		detail := r.StatusDetail
		switch r.Status {
		case RunReadyToMerge:
			state = moduleapi.StateReadyToMerge
			if detail == "" {
				detail = "Ready to land"
			}
		case RunBlocked, RunFailed, RunNeedsReview:
			state = moduleapi.StateBlocked
			if r.Status == RunNeedsReview { // It finished, and you decide what happens next.
				state = moduleapi.StateNeedsInput
			}
			if detail == "" {
				detail = r.Diagnostics
			}
		case RunQueued:
			state = moduleapi.StateIdle
			if detail == "" {
				detail = "Next in line"
			}
		case RunRunning:
			state = moduleapi.StateWorking
			if detail == "" {
				detail = "Working in its own worktree"
			}
		}
		items = append(items, Item{
			ID:           "run:" + r.ID,
			Kind:         "run",
			Client:       r.Runner,
			Title:        r.Title,
			Subtitle:     detail,
			State:        state,
			StateDetail:  detail,
			RepoName:     filepath.Base(r.RepoRoot),
			RepoRoot:     r.RepoRoot,
			CheckoutPath: r.WorktreePath, // Empty until it has one: the repository's own checkout holds your work, not the task's.
			Branch:       r.Branch,
			PID:          r.PID,
			SessionID:    r.SessionID,
			RunID:        r.ID,
			RunStatus:    r.Status,
			LogPath:      r.LogPath,
			LockedFiles:  r.ScopeGlobs,
			Host:         moduleapi.HostContext{PID: r.PID, CWD: firstNonEmptyStr(r.WorktreePath, r.RepoRoot)},
			UpdatedAt:    r.UpdatedAt,
			LastPrompt:   r.asked(),
			Wired:        true,
			CanRetry:     r.Status == RunFailed,
		})
		if r.signedOut() {
			if command := signInCommand(r.Runner); command != "" {
				items[len(items)-1].SignIn = &SignIn{Runner: r.Runner, Command: command}
			}
		}
	}

	// 2. Live Core sessions from kithd (hooks + MCP).
	if ws != nil {
		for _, repoSt := range ws.Repos {
			repoName := filepath.Base(repoSt.CheckoutRoot)
			repos = append(repos, RepoDigest{
				Name:         repoName,
				Root:         repoSt.CheckoutRoot,
				Branch:       repoSt.Branch,
				WorkflowMode: repoSt.WorkflowMode,
				DirtyCount:   repoSt.DirtyCount,
				ActiveCount:  len(repoSt.Sessions),
				LockCount:    len(repoSt.Locks),
			})

			locksBySession := make(map[string][]string)
			for _, l := range repoSt.Locks {
				locksBySession[l.OwnerSessionID] = append(locksBySession[l.OwnerSessionID], l.Pattern)
			}
			taskBySession := make(map[string]string)
			for _, t := range repoSt.Tasks {
				if t.Status == "active" && t.OwnerSessionID != "" {
					taskBySession[t.OwnerSessionID] = t.Title
				}
			}
			failedBranch := make(map[string]string)
			for _, integ := range repoSt.Integrations {
				if integ.Status == "failed" {
					failedBranch[integ.SourceBranch] = integ.Diagnostics
				}
			}

			for _, s := range repoSt.Sessions {
				if seenRunSessions[s.ID] || s.PID == os.Getpid() { // Fleet's own sessions are its tasks, listed above.
					continue
				}
				if s.PID > 0 {
					seenPIDs[s.PID] = true
				}
				state := moduleapi.StateWorking
				detail := ""
				if act, ok := repoSt.SessionActivity[s.ID]; ok && act.State != "" {
					state = act.State
					detail = act.Detail
				} else if now-s.LastSeenAt > 5*60*1000 && len(locksBySession[s.ID]) == 0 {
					state = moduleapi.StateIdle
					detail = "Idle"
				}
				if diag, ok := failedBranch[s.Branch]; ok && diag != "" {
					state = moduleapi.StateBlocked
					detail = "Couldn't land: " + firstLine(diag, 80)
				}
				host := repoSt.SessionHosts[s.ID]
				if host.PID == 0 {
					host.PID = s.PID
				}
				checkout := s.WorktreePath
				if checkout == "" {
					checkout = repoSt.CheckoutRoot
				}
				if host.CWD == "" {
					host.CWD = checkout
				}
				title := taskBySession[s.ID]
				if title == "" {
					title = ClientName(s.Client) + " in " + repoName
				}
				sub := detail
				if sub == "" && len(locksBySession[s.ID]) > 0 {
					sub = fmt.Sprintf("%d locked, %s", len(locksBySession[s.ID]), filepath.Base(locksBySession[s.ID][0]))
				} else if sub == "" && s.Branch != "" {
					sub = s.Branch
				}
				row := Item{
					ID:           "sess:" + s.ID,
					Kind:         "session",
					Client:       s.Client,
					Title:        title,
					Subtitle:     sub,
					State:        state,
					StateDetail:  detail,
					RepoName:     repoName,
					RepoRoot:     repoSt.CheckoutRoot,
					CheckoutPath: checkout,
					Branch:       s.Branch,
					PID:          s.PID,
					SessionID:    s.ID,
					LockedFiles:  locksBySession[s.ID],
					RecentFiles:  s.RecentFiles,
					Host:         host,
					UpdatedAt:    s.LastSeenAt,
					Wired:        true,
				}
				key, _, _ := strings.Cut(s.SessionKey, "::") // A subagent's work belongs to its session.
				if _, ok := knownKey[key]; ok {
					asked[row.ID] = repoSt.SessionActivity[s.ID].UpdatedAt
					rowsByKey[key] = append(rowsByKey[key], row)
					continue
				}
				if s.Client == "codex" {
					_, row.SessionKey, _ = strings.Cut(key, ":")
				}
				if _, ok := known[s.PID]; ok && s.Client != "codex" {
					asked[row.ID] = repoSt.SessionActivity[s.ID].UpdatedAt
					rowsByPID[s.PID] = append(rowsByPID[s.PID], row)
					continue
				}
				items = append(items, row)
			}
		}
	}
	for pid, rows := range rowsByPID {
		items = append(items, mergeAgentRows(known[pid], rows, asked))
	}
	for key, rows := range rowsByKey {
		items = append(items, mergeAgentRows(knownKey[key], rows, asked))
	}

	// 3. Zero-config discovered live OS agents not already tracked by Core or Dispatch.
	for _, a := range discovered {
		if len(rowsByKey[a.Client+":"+a.SessionKey]) > 0 || (a.PID > 0 && seenPIDs[a.PID]) {
			continue
		}
		repoName := a.RepoName
		if repoName == "" && a.CWD != "" {
			repoName = filepath.Base(a.CWD)
		}
		title := firstNonEmptyStr(a.SessionName, a.TaskTitle)
		if title == "" {
			title = ClientName(a.Client)
			if repoName != "" {
				title += " in " + repoName
			}
		}
		state := a.ActivityState
		if state == "" {
			state = moduleapi.StateWorking
		}
		detail := a.ActivityDetail
		if detail == "" {
			detail = "Running"
		}
		subParts := []string{}
		if a.ActivityDetail != "" {
			subParts = append(subParts, a.ActivityDetail)
		}
		if len(subParts) == 0 {
			subParts = append(subParts, "Running")
		}
		updatedAt := a.LastActivityAt
		if updatedAt == 0 {
			updatedAt = now
		}
		items = append(items, Item{
			ID:           agentRowID(a),
			Kind:         "discovered",
			Client:       a.Client,
			Title:        title,
			Subtitle:     strings.Join(subParts, ", "),
			State:        state,
			StateDetail:  detail,
			RepoName:     repoName,
			RepoRoot:     a.RepoRoot,
			CheckoutPath: firstNonEmptyStr(a.RepoRoot, a.CWD),
			Branch:       a.Branch,
			PID:          a.PID,
			Host:         a.Host,
			UpdatedAt:    updatedAt,
			LastPrompt:   a.LastPrompt,
			LastMessage:  a.LastMessage,
			SessionKey:   a.SessionKey,
			RecentFiles:  a.RecentFiles,
			Wired:        false,
		})
	}

	applyLive(items, live)
	slices.SortFunc(items, func(a, b Item) int {
		if c := cmp.Compare(moduleapi.StatePriority(a.State), moduleapi.StatePriority(b.State)); c != 0 {
			return c
		}
		if a.Wired != b.Wired {
			if a.Wired {
				return -1
			}
			return 1
		}
		// Working agents report activity every few seconds, so ordering them by time would keep moving rows.
		if a.State == moduleapi.StateWorking {
			return cmp.Or(cmp.Compare(a.RepoName, b.RepoName), cmp.Compare(a.ID, b.ID))
		}
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})

	var counts StateCounts
	for i := range items {
		items[i].setReplyRoute()
	}
	for _, it := range items {
		if !it.Wired {
			counts.Discovered++
		}
		switch it.State {
		case moduleapi.StateBlocked:
			counts.Blocked++
		case moduleapi.StateNeedsInput:
			counts.NeedsInput++
		case moduleapi.StateReadyToMerge:
			counts.ReadyToMerge++
		case moduleapi.StateWorking:
			counts.Working++
		case moduleapi.StateIdle:
			if it.RunStatus == RunQueued {
				counts.Queued++
			} else {
				counts.Idle++
			}
		}
	}

	return Snapshot{
		GeneratedAt: now,
		Attention:   items,
		Runs:        runs,
		Repos:       repos,
		Counts:      counts,
		Headline:    Headline(counts),
	}
}

// BuildMenuUI constructs the calm declarative NSMenu overlay for Kith.app.
// At rest with zero attention items and zero active runs, Fleet adds only a single `Fleet >` submenu.
func BuildMenuUI(snap Snapshot) moduleapi.ModuleUI {
	ui := moduleapi.ModuleUI{
		Module:       "fleet",
		Priority:     10,
		SectionTitle: "Fleet",
	}

	if snap.Counts.NeedsInput > 0 {
		ui.HeaderHint = &moduleapi.HeaderHint{
			Label: fmt.Sprintf("%d waiting for you", snap.Counts.NeedsInput),
			Tone:  "amber",
		}
	} else if snap.Counts.ReadyToMerge > 0 {
		ui.HeaderHint = &moduleapi.HeaderHint{
			Label: fmt.Sprintf("%d ready to land", snap.Counts.ReadyToMerge),
			Tone:  "green",
		}
	}

	// Top-level attention rows only for urgent states (asking you / ready to land).
	for _, it := range snap.Attention {
		if it.State != moduleapi.StateNeedsInput && it.State != moduleapi.StateReadyToMerge {
			continue
		}
		tone := "amber"
		if it.State == moduleapi.StateReadyToMerge {
			tone = "green"
		}
		hostCopy := it.Host
		row := moduleapi.MenuItem{
			ID:       it.ID,
			Title:    it.Title,
			Subtitle: it.Subtitle,
			Brand:    it.Client,
			Tone:     tone,
		}
		if it.State == moduleapi.StateReadyToMerge && it.RunID != "" {
			row.Action = &moduleapi.MenuAction{
				Kind:    "module_action",
				Module:  "fleet",
				Action:  "run.land",
				Payload: map[string]any{"runId": it.RunID, "strategy": "squash", "cleanup": true},
			}
			row.Children = []moduleapi.MenuItem{
				{
					Title:  "Land It",
					Symbol: "arrow.triangle.merge",
					Action: &moduleapi.MenuAction{
						Kind:    "module_action",
						Module:  "fleet",
						Action:  "run.land",
						Payload: map[string]any{"runId": it.RunID, "strategy": "squash", "cleanup": true},
					},
				},
				{
					Title:  "Open Worktree",
					Symbol: "folder",
					Action: &moduleapi.MenuAction{Kind: "open_path", Path: firstNonEmptyStr(it.CheckoutPath, it.RepoRoot)},
				},
				{
					Title:  "Throw It Away...",
					Symbol: "trash",
					Tone:   "amber",
					Action: &moduleapi.MenuAction{
						Kind:    "module_action",
						Module:  "fleet",
						Action:  "run.discard",
						Payload: map[string]any{"runId": it.RunID},
					},
				},
			}
		} else {
			row.Action = &moduleapi.MenuAction{Kind: "jump", Target: &hostCopy}
			row.Children = []moduleapi.MenuItem{
				{
					Title:  "Open Its Window",
					Symbol: "arrow.up.forward.app",
					Action: &moduleapi.MenuAction{Kind: "jump", Target: &hostCopy},
				},
			}
			if it.CheckoutPath != "" {
				row.Children = append(row.Children, moduleapi.MenuItem{
					Title:  "Open Folder",
					Symbol: "folder",
					Action: &moduleapi.MenuAction{Kind: "open_path", Path: it.CheckoutPath},
				})
			}
		}
		ui.TopItems = append(ui.TopItems, row)
		if len(ui.TopItems) >= 6 {
			break
		}
	}

	// Fleet submenu items.
	ui.SectionItems = append(ui.SectionItems,
		moduleapi.MenuItem{
			Title:    "Open Fleet (⌘⇧K)",
			Symbol:   "rectangle.grid.2x2",
			Action:   &moduleapi.MenuAction{Kind: "open_hud"},
			Subtitle: snap.Headline,
		},
	)
	for _, it := range snap.Attention {
		if it.Kind != "discovered" {
			continue
		}
		hostCopy := it.Host
		ui.SectionItems = append(ui.SectionItems, moduleapi.MenuItem{
			Title:    it.Title,
			Subtitle: it.Subtitle,
			Brand:    it.Client,
			Action:   &moduleapi.MenuAction{Kind: "jump", Target: &hostCopy},
		})
	}
	return ui
}

func ClientName(c string) string {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case "claude":
		return "Claude"
	case "cursor":
		return "Cursor"
	case "codex":
		return "Codex"
	case "gemini":
		return "Gemini"
	case "opencode":
		return "OpenCode"
	case "aider":
		return "Aider"
	case "antigravity":
		return "Antigravity"
	case "cmd":
		return "Custom"
	default:
		if c == "" {
			return "Agent"
		}
		return strings.ToUpper(c[:1]) + c[1:]
	}
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if len(s) > max {
		cut := strings.ToValidUTF8(s[:max-len("…")], "")
		// End on a whole word, unless the last one is so long that little would be left.
		if at := strings.LastIndexByte(cut, ' '); at > max/2 && s[len(cut)] != ' ' {
			cut = cut[:at]
		}
		return strings.TrimRight(cut, " ,.;:") + "…"
	}
	return s
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
