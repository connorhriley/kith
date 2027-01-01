package engine

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/repo"
)

const (
	maxModuleUIBytes    = 64 * 1024
	defaultModuleTTLSec = 30
	moduleActionTimeout = 10 * time.Second
	moduleLandTimeout   = 6 * time.Minute // landing runs the verify command first, and a push can run hooks
)

// HookEventRequest delivers lightweight lifecycle events (prompt, notification, activity)
// from Claude Code / Cursor hooks so Kith tracks deterministic Needs-Input and HostContext state.
type HookEventRequest struct {
	RepoDir   string                 `json:"repoDir"`
	Client    string                 `json:"client"`
	SessionID string                 `json:"sessionId"`
	Scope     string                 `json:"scope,omitempty"`
	PID       int                    `json:"pid"`
	EventType string                 `json:"eventType"` // prompt | notification | activity
	Subtype   string                 `json:"subtype,omitempty"`
	Message   string                 `json:"message,omitempty"`
	Host      *moduleapi.HostContext `json:"host,omitempty"`
}

// HandleHookEvent updates ephemeral session attention state and HostContext without bloating SQLite.
func (e *Engine) HandleHookEvent(req HookEventRequest) map[string]any {
	key, ephemeral := BuildSessionKey(req.Client, req.SessionID, req.Scope)
	if key == "" {
		return map[string]any{"ok": true}
	}
	var layout *repo.Layout
	if strings.TrimSpace(req.RepoDir) != "" {
		layout, _ = repo.Discover(req.RepoDir)
	}
	now := time.Now().UnixMilli()
	e.mu.Lock()
	var sessID string
	var commonDir string
	if layout != nil {
		e.ensureRepoLocked(layout)
		worktree := ""
		if layout.IsLinkedWorktree {
			worktree = layout.CheckoutRoot
		}
		sess, _, _ := e.hookSessionLocked(layout, req.Client, req.SessionID, req.Scope, key, req.PID, ephemeral, worktree)
		sessID = sess.ID
		commonDir = layout.CommonGitDir
	} else {
		for id, s := range e.sessions {
			if s.SessionKey == key || (id == req.SessionID && strings.TrimSpace(req.Scope) == "") {
				sessID = id
				commonDir = s.RepoCommonDir
				s.LastSeenAt = now
				break
			}
		}
	}
	if sessID == "" {
		e.mu.Unlock()
		return map[string]any{"ok": true}
	}
	if req.Host != nil {
		hc := *req.Host
		if hc.PID == 0 {
			hc.PID = req.PID
		}
		e.sessionHosts[sessID] = &hc
	}

	evType := strings.ToLower(strings.TrimSpace(req.EventType))
	sub := strings.ToLower(strings.TrimSpace(req.Subtype))
	msg := strings.TrimSpace(req.Message)
	broadcastType := "session_activity"

	switch evType {
	case "prompt":
		e.sessionActivity[sessID] = moduleapi.SessionActivity{
			State:     moduleapi.StateWorking,
			Detail:    "Working",
			UpdatedAt: now,
		}
	case "notification":
		detail := msg
		if detail == "" {
			switch sub {
			case "permission_prompt":
				detail = "Waiting for tool approval"
			case "elicitation_dialog":
				detail = "Waiting for answer"
			case "idle_prompt":
				detail = "Waiting for reply"
			default:
				detail = "Waiting for you"
			}
		}
		if len(detail) > 120 {
			detail = detail[:117] + "..."
		}
		state := moduleapi.StateNeedsInput
		if sub == "idle_prompt" {
			state = moduleapi.StateIdle // The turn is over; nothing is blocked on an answer.
		}
		e.sessionActivity[sessID] = moduleapi.SessionActivity{
			State:     state,
			Detail:    detail,
			UpdatedAt: now,
		}
		broadcastType = "needs_input"
	default:
		if msg != "" {
			e.sessionActivity[sessID] = moduleapi.SessionActivity{
				State:     moduleapi.StateWorking,
				Detail:    msg,
				UpdatedAt: now,
			}
		}
	}
	e.mu.Unlock()
	e.broadcast(broadcastType, commonDir)
	return map[string]any{"ok": true, "sessionId": sessID}
}

// RecordSessionHost updates a session's HostContext from PreHook/PostHook without blocking.
func (e *Engine) recordSessionHostLocked(sessID string, host *moduleapi.HostContext, pid int) {
	if host == nil && pid <= 0 {
		return
	}
	cur := e.sessionHosts[sessID]
	if host != nil {
		cp := *host
		if cp.PID == 0 {
			cp.PID = pid
		}
		// Keep previously discovered non-empty fields if newer call lacked them.
		if cur != nil {
			if cp.TTY == "" {
				cp.TTY = cur.TTY
			}
			if cp.AppBundleID == "" {
				cp.AppBundleID = cur.AppBundleID
				cp.AppName = cur.AppName
			}
			if cp.TmuxPane == "" {
				cp.TmuxPane = cur.TmuxPane
			}
			if cp.TermSessionID == "" {
				cp.TermSessionID = cur.TermSessionID
			}
			if cp.TermProgram == "" {
				cp.TermProgram = cur.TermProgram
			}
		}
		e.sessionHosts[sessID] = &cp
	}
}

// RegisterModule registers or heartbeats a sidecar module on kithd (kithd.sock v1 contract).
func (e *Engine) RegisterModule(reg moduleapi.ModuleRegistration) (moduleapi.ModuleRegistration, error) {
	name := strings.ToLower(strings.TrimSpace(reg.Name))
	if name == "" {
		return moduleapi.ModuleRegistration{}, errors.New("module name is required")
	}
	now := time.Now().UnixMilli()
	if reg.TTLSeconds <= 0 {
		reg.TTLSeconds = defaultModuleTTLSec
	}
	e.mu.Lock()
	existing := e.modules[name]
	reg.Name = name
	reg.LastSeenAt = now
	if existing != nil && existing.RegisteredAt > 0 {
		reg.RegisteredAt = existing.RegisteredAt
	} else {
		reg.RegisteredAt = now
	}
	cp := reg
	e.modules[name] = &cp
	e.mu.Unlock()
	e.broadcast("module_registered", "")
	return reg, nil // Not cp: others change that one once the lock is released.
}

// UnregisterModule drops a module registration, its UI overlay, and its session annotations.
func (e *Engine) UnregisterModule(name string) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return
	}
	e.mu.Lock()
	delete(e.modules, name)
	delete(e.moduleUI, name)
	for sid, byMod := range e.sessionAnn {
		delete(byMod, name)
		if len(byMod) == 0 {
			delete(e.sessionAnn, sid)
		}
	}
	e.mu.Unlock()
	e.broadcast("module_unregistered", "")
}

// SetModuleUI replaces a module's declarative menu overlay (capped at 64 KB).
func (e *Engine) SetModuleUI(ui moduleapi.ModuleUI) error {
	name := strings.ToLower(strings.TrimSpace(ui.Module))
	if name == "" {
		return errors.New("module name is required")
	}
	raw, err := json.Marshal(ui)
	if err != nil {
		return err
	}
	if len(raw) > maxModuleUIBytes {
		return fmt.Errorf("module UI payload exceeds %d bytes (%d)", maxModuleUIBytes, len(raw))
	}
	now := time.Now().UnixMilli()
	ui.Module = name
	ui.UpdatedAt = now
	e.mu.Lock()
	if mod, ok := e.modules[name]; ok {
		mod.LastSeenAt = now
	}
	cp := ui
	e.moduleUI[name] = &cp
	e.mu.Unlock()
	e.broadcast("module_ui_updated", "")
	return nil
}

// AnnotateSession attaches ephemeral runtime metadata from a module onto a Core session.
func (e *Engine) AnnotateSession(ann moduleapi.SessionAnnotation) error {
	mod := strings.ToLower(strings.TrimSpace(ann.Module))
	sid := strings.TrimSpace(ann.SessionID)
	if mod == "" || sid == "" {
		return errors.New("module and sessionId are required")
	}
	now := time.Now().UnixMilli()
	ann.Module = mod
	ann.SessionID = sid
	ann.UpdatedAt = now
	e.mu.Lock()
	if e.sessionAnn[sid] == nil {
		e.sessionAnn[sid] = make(map[string]moduleapi.SessionAnnotation)
	}
	e.sessionAnn[sid][mod] = ann
	if m, ok := e.modules[mod]; ok {
		m.LastSeenAt = now
	}
	e.mu.Unlock()
	e.broadcast("session_annotated", "")
	return nil
}

// ListModules returns live registered modules (pruning expired leases).
func (e *Engine) ListModules() []moduleapi.ModuleRegistration {
	now := time.Now().UnixMilli()
	e.mu.Lock()
	e.pruneExpiredModulesLocked(now)
	out := make([]moduleapi.ModuleRegistration, 0, len(e.modules))
	for _, m := range e.modules {
		out = append(out, *m)
	}
	e.mu.Unlock()
	slices.SortFunc(out, func(a, b moduleapi.ModuleRegistration) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// ModuleLive reports whether a module is registered and its lease is current.
func (e *Engine) ModuleLive(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pruneExpiredModulesLocked(time.Now().UnixMilli())
	return e.modules[name] != nil
}

// ProxyModuleAction forwards a UI/CLI action from kithd to a registered module's Unix socket.
func (e *Engine) ProxyModuleAction(req moduleapi.ActionRequest) (moduleapi.ActionResponse, error) {
	name := strings.ToLower(strings.TrimSpace(req.Module))
	if name == "" || strings.TrimSpace(req.Action) == "" {
		return moduleapi.ActionResponse{}, errors.New("module and action are required")
	}
	e.mu.RLock()
	mod := e.modules[name]
	var sockPath string
	if mod != nil {
		sockPath = mod.SocketPath
	}
	e.mu.RUnlock()
	if mod == nil || sockPath == "" {
		return moduleapi.ActionResponse{OK: false, Error: fmt.Sprintf("module %q is not running", name)}, fmt.Errorf("module %q is not running", name)
	}

	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return moduleapi.ActionResponse{OK: false, Error: err.Error()}, err
	}
	defer conn.Close()
	timeout := moduleActionTimeout
	if req.Action == "run.land" || req.Action == "run.pr" {
		timeout = moduleLandTimeout
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))

	wire, err := json.Marshal(req)
	if err != nil {
		return moduleapi.ActionResponse{}, err
	}
	wire = append(wire, '\n')
	if _, err := conn.Write(wire); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return moduleapi.ActionResponse{}, err
		}
		return moduleapi.ActionResponse{}, errors.New("module closed connection without reply")
	}
	var resp moduleapi.ActionResponse
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return moduleapi.ActionResponse{}, err
	}
	return resp, nil
}

func moduleExpired(m *moduleapi.ModuleRegistration, now int64) bool {
	ttlMs := int64(m.TTLSeconds) * 1000
	if ttlMs <= 0 {
		ttlMs = defaultModuleTTLSec * 1000
	}
	return now-m.LastSeenAt > ttlMs*3
}

func (e *Engine) pruneExpiredModulesLocked(now int64) {
	for name, m := range e.modules {
		if moduleExpired(m, now) {
			delete(e.modules, name)
			delete(e.moduleUI, name)
			for sid, byMod := range e.sessionAnn {
				delete(byMod, name)
				if len(byMod) == 0 {
					delete(e.sessionAnn, sid)
				}
			}
		}
	}
}

func (e *Engine) snapshotModulesLocked(now int64) ([]moduleapi.ModuleUI, []moduleapi.ModuleRegistration) {
	// Callers hold only the read lock, so skip expired modules here; ReapExpired deletes them.
	uis := make([]moduleapi.ModuleUI, 0, len(e.moduleUI))
	for name, ui := range e.moduleUI {
		if m := e.modules[name]; m != nil && moduleExpired(m, now) {
			continue
		}
		uis = append(uis, *ui)
	}
	slices.SortFunc(uis, func(a, b moduleapi.ModuleUI) int {
		if c := cmp.Compare(a.Priority, b.Priority); c != 0 {
			return c
		}
		return cmp.Compare(a.Module, b.Module)
	})
	regs := make([]moduleapi.ModuleRegistration, 0, len(e.modules))
	for _, r := range e.modules {
		if moduleExpired(r, now) {
			continue
		}
		regs = append(regs, *r)
	}
	slices.SortFunc(regs, func(a, b moduleapi.ModuleRegistration) int { return cmp.Compare(a.Name, b.Name) })
	return uis, regs
}
