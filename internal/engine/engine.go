package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/gitops"
	"github.com/connorhriley/kith/internal/glob"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
)

const (
	DefaultLeaseTTL        = 30 * time.Minute
	EphemeralLeaseTTL      = 5 * time.Minute
	LockRenewWindow        = 60 * time.Second
	SessionPersistInterval = 30 * time.Second
	MaxRecentFiles         = 32
	MaxTouchedFiles        = 128
	headDiffTimeout        = 1500 * time.Millisecond
	ignoreCacheCap         = 4096
	giMtimeCacheTTL        = 2 * time.Second
)

// UpdateEvent is broadcast over the daemon socket to live UI subscribers (menubar, kith top).
type UpdateEvent struct {
	Type          string `json:"type"`
	RepoCommonDir string `json:"repoCommonDir,omitempty"`
	Timestamp     int64  `json:"timestamp"`
}

// MutexLease represents an in-memory exclusive command/resource lease.
type MutexLease struct {
	Name            string `json:"name"`
	RepoCommonDir   string `json:"repoCommonDir"`
	OwnerSessionID  string `json:"ownerSessionId"`
	Token           string `json:"token"`
	AcquiredAt      int64  `json:"acquiredAt"`
	ExpiresAt       int64  `json:"expiresAt"`
	MaxHoldSeconds  int    `json:"maxHoldSeconds,omitempty"`
	MaxHoldExceeded bool   `json:"maxHoldExceeded,omitempty"`
}

func mutexSnapshot(m *MutexLease, now int64) MutexLease {
	snap := *m
	if snap.MaxHoldSeconds > 0 && now >= snap.AcquiredAt+int64(snap.MaxHoldSeconds)*1000 {
		snap.MaxHoldExceeded = true
	}
	return snap
}

// PortLease represents a reserved localhost TCP port.
type PortLease struct {
	ServiceName    string `json:"serviceName"`
	RepoCommonDir  string `json:"repoCommonDir"`
	OwnerSessionID string `json:"ownerSessionId"`
	Port           int    `json:"port"`
	AcquiredAt     int64  `json:"acquiredAt"`
	ExpiresAt      int64  `json:"expiresAt"`
}

type ignoreEntry struct {
	ignored   bool
	expiresAt int64
	giMtime   int64
}

type giMtimeEntry struct {
	mtime     int64
	checkedAt int64
}

type gitInspectEntry struct {
	dirtyCount int
	dirtyFiles []repo.DirtyFile
	overlaps   []repo.WorktreeOverlap
	updatedAt  time.Time
	seeded     bool
	refreshing bool
	ready      chan struct{}
}

// Engine is the single-owner in-memory coordination engine backed by store.Store.
type Engine struct {
	mu               sync.RWMutex
	store            *store.Store
	repos            map[string]*store.RepoRecord
	sessions         map[string]*store.SessionRecord                   // by session ID
	sessionsByRepo   map[string]map[string]*store.SessionRecord        // repoCommonDir -> session ID -> record
	sessionKeys      map[string]string                                 // repoCommonDir + "\x00" + sessionKey -> session ID
	sessionPersisted map[string]int64                                  // session ID -> last SQLite upsert unix ms
	sessionHosts     map[string]*moduleapi.HostContext                 // ephemeral zero-fork host/TTY context per session
	messages         map[string]SessionMessage                         // by the client's session id
	sent             []SessionMessage                                  // delivered messages, for the history
	asks             map[string]*openAsk                               // prompts agents are showing, by ask id
	deferred         map[string]deferredAsk                            // prompts only the client can answer
	listeners        map[string]chan string                            // idle sessions, by the client's session id
	sessionActivity  map[string]moduleapi.SessionActivity              // ephemeral hook-driven attention state per session
	modules          map[string]*moduleapi.ModuleRegistration          // registered sidecar modules by name
	moduleUI         map[string]*moduleapi.ModuleUI                    // declarative menu overlays by module name
	sessionAnn       map[string]map[string]moduleapi.SessionAnnotation // sessionID -> module -> annotation
	locks            map[string]*store.LockRecord                      // by lock ID
	locksByRepo      map[string]map[string]*store.LockRecord           // repoCommonDir -> lock ID -> record
	tasks            map[string]*store.TaskRecord                      // by task ID
	tasksByRepo      map[string]map[string]*store.TaskRecord           // repoCommonDir -> task ID -> record
	mutexes          map[string]*MutexLease                            // repoCommonDir + "\x00" + name
	ports            map[string]*PortLease                             // repoCommonDir + "\x00" + service
	commitLocks      map[string]*sync.Mutex                            // per-repo commit & merge promotion serializer
	integrateLocks   map[string]*sync.Mutex                            // per-repo merge-queue serializer
	legacyChecked    map[string]bool                                   // per-repo O(1) guard for one-time legacy import
	caseFolds        map[string]bool                                   // per-repo: does the filesystem ignore case?
	enforcementMode  string                                            // global default: block | warn | off
	startedAt        int64
	ignoreMu         sync.RWMutex
	ignoreCache      map[string]ignoreEntry
	ignorePrev       map[string]ignoreEntry
	giMtimeCache     map[string]giMtimeEntry
	gitCacheMu       sync.Mutex
	gitCache         map[string]*gitInspectEntry
	gitCacheTTL      time.Duration
	subsMu           sync.Mutex
	subs             map[chan UpdateEvent]struct{}
}

// New initializes the in-memory engine and hydrates active state from SQLite.
func New(st *store.Store) (*Engine, error) {
	e := &Engine{
		store:            st,
		repos:            make(map[string]*store.RepoRecord),
		sessions:         make(map[string]*store.SessionRecord),
		sessionsByRepo:   make(map[string]map[string]*store.SessionRecord),
		sessionKeys:      make(map[string]string),
		sessionPersisted: make(map[string]int64),
		sessionHosts:     make(map[string]*moduleapi.HostContext),
		sessionActivity:  make(map[string]moduleapi.SessionActivity),
		messages:         make(map[string]SessionMessage),
		asks:             make(map[string]*openAsk),
		deferred:         make(map[string]deferredAsk),
		listeners:        make(map[string]chan string),
		modules:          make(map[string]*moduleapi.ModuleRegistration),
		moduleUI:         make(map[string]*moduleapi.ModuleUI),
		sessionAnn:       make(map[string]map[string]moduleapi.SessionAnnotation),
		locks:            make(map[string]*store.LockRecord),
		locksByRepo:      make(map[string]map[string]*store.LockRecord),
		tasks:            make(map[string]*store.TaskRecord),
		tasksByRepo:      make(map[string]map[string]*store.TaskRecord),
		mutexes:          make(map[string]*MutexLease),
		ports:            make(map[string]*PortLease),
		commitLocks:      make(map[string]*sync.Mutex),
		integrateLocks:   make(map[string]*sync.Mutex),
		legacyChecked:    make(map[string]bool),
		caseFolds:        make(map[string]bool),
		enforcementMode:  "block",
		startedAt:        time.Now().UnixMilli(),
		ignoreCache:      make(map[string]ignoreEntry),
		ignorePrev:       make(map[string]ignoreEntry),
		giMtimeCache:     make(map[string]giMtimeEntry),
		gitCache:         make(map[string]*gitInspectEntry),
		gitCacheTTL:      15 * time.Second,
		subs:             make(map[chan UpdateEvent]struct{}),
	}
	if err := e.hydrate(); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *Engine) putSessionLocked(s *store.SessionRecord) {
	e.sessions[s.ID] = s
	e.sessionKeys[sessionCompositeKey(s.RepoCommonDir, s.SessionKey)] = s.ID
	byRepo := e.sessionsByRepo[s.RepoCommonDir]
	if byRepo == nil {
		byRepo = make(map[string]*store.SessionRecord)
		e.sessionsByRepo[s.RepoCommonDir] = byRepo
	}
	byRepo[s.ID] = s
}

func (e *Engine) deleteSessionLocked(s *store.SessionRecord) {
	delete(e.sessions, s.ID)
	delete(e.sessionKeys, sessionCompositeKey(s.RepoCommonDir, s.SessionKey))
	delete(e.sessionPersisted, s.ID)
	delete(e.sessionHosts, s.ID)
	delete(e.sessionActivity, s.ID)
	delete(e.sessionAnn, s.ID)
	if byRepo := e.sessionsByRepo[s.RepoCommonDir]; byRepo != nil {
		delete(byRepo, s.ID)
		if len(byRepo) == 0 {
			delete(e.sessionsByRepo, s.RepoCommonDir)
		}
	}
}

func (e *Engine) putLockLocked(l *store.LockRecord) {
	e.locks[l.ID] = l
	byRepo := e.locksByRepo[l.RepoCommonDir]
	if byRepo == nil {
		byRepo = make(map[string]*store.LockRecord)
		e.locksByRepo[l.RepoCommonDir] = byRepo
	}
	byRepo[l.ID] = l
}

func (e *Engine) deleteLockLocked(l *store.LockRecord) {
	delete(e.locks, l.ID)
	if byRepo := e.locksByRepo[l.RepoCommonDir]; byRepo != nil {
		delete(byRepo, l.ID)
		if len(byRepo) == 0 {
			delete(e.locksByRepo, l.RepoCommonDir)
		}
	}
}

func (e *Engine) putTaskLocked(t *store.TaskRecord) {
	e.tasks[t.ID] = t
	byRepo := e.tasksByRepo[t.RepoCommonDir]
	if byRepo == nil {
		byRepo = make(map[string]*store.TaskRecord)
		e.tasksByRepo[t.RepoCommonDir] = byRepo
	}
	byRepo[t.ID] = t
}

func (e *Engine) deleteTaskLocked(t *store.TaskRecord) {
	delete(e.tasks, t.ID)
	if byRepo := e.tasksByRepo[t.RepoCommonDir]; byRepo != nil {
		delete(byRepo, t.ID)
		if len(byRepo) == 0 {
			delete(e.tasksByRepo, t.RepoCommonDir)
		}
	}
}

func (e *Engine) hydrate() error {
	now := time.Now().UnixMilli()
	repos, err := e.store.LoadRepos()
	if err != nil {
		return err
	}
	for i := range repos {
		r := repos[i]
		e.repos[r.CommonGitDir] = &r
	}
	sessions, err := e.store.LoadActiveSessions()
	if err != nil {
		return err
	}
	for i := range sessions {
		s := sessions[i]
		e.putSessionLocked(&s)
		e.sessionPersisted[s.ID] = s.LastSeenAt
	}
	locks, err := e.store.LoadActiveLocks(now)
	if err != nil {
		return err
	}
	for i := range locks {
		l := locks[i]
		if _, ok := e.sessions[l.OwnerSessionID]; ok {
			e.putLockLocked(&l)
		} else {
			_ = e.store.DeleteLock(l.ID)
		}
	}
	tasks, err := e.store.LoadOpenTasks()
	if err != nil {
		return err
	}
	for i := range tasks {
		t := tasks[i]
		e.putTaskLocked(&t)
	}
	if mode, ok := e.store.GetMeta("enforcement_mode"); ok {
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case "block", "warn", "off":
			e.enforcementMode = strings.ToLower(strings.TrimSpace(mode))
		}
	}
	e.ReapExpired()
	return nil
}

// GetEnforcementMode returns the active global hook enforcement mode ("block", "warn", or "off").
func (e *Engine) GetEnforcementMode() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.enforcementMode == "" {
		return "block"
	}
	return e.enforcementMode
}

// SetEnforcementMode updates and persists global hook enforcement ("block", "warn", or "off").
func (e *Engine) SetEnforcementMode(mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != "block" && m != "warn" && m != "off" {
		return "", fmt.Errorf("enforcement must be 'block', 'warn', or 'off' (got %q)", mode)
	}
	e.mu.Lock()
	e.enforcementMode = m
	err := e.store.SetMeta("enforcement_mode", m)
	e.mu.Unlock()
	if err != nil {
		return "", err
	}
	e.broadcast("enforcement_changed", "")
	return m, nil
}

// ForceReleaseLock releases a single active file/glob lock by ID without clearing the owning session.
func (e *Engine) ForceReleaseLock(lockID string) bool {
	e.mu.Lock()
	l, ok := e.locks[lockID]
	if !ok {
		e.mu.Unlock()
		return false
	}
	commonDir := l.RepoCommonDir
	pat := l.Pattern
	owner := l.OwnerSessionID
	e.deleteLockLocked(l)
	_ = e.store.DeleteLock(lockID)
	if r, ok := e.repos[commonDir]; ok {
		_, _ = e.store.AppendEvent(commonDir, r.RepoID, owner, "lock_released", map[string]any{
			"lockId":  lockID,
			"pattern": pat,
		})
	}
	e.mu.Unlock()
	e.broadcast("locks_released", commonDir)
	return true
}

// Subscribe registers a non-blocking push channel for live UI updates.
func (e *Engine) Subscribe() chan UpdateEvent {
	ch := make(chan UpdateEvent, 16)
	e.subsMu.Lock()
	e.subs[ch] = struct{}{}
	e.subsMu.Unlock()
	return ch
}

// Unsubscribe removes a previously subscribed channel.
func (e *Engine) Unsubscribe(ch chan UpdateEvent) {
	e.subsMu.Lock()
	delete(e.subs, ch)
	e.subsMu.Unlock()
}

func (e *Engine) broadcast(eventType, repoCommonDir string) {
	ev := UpdateEvent{
		Type:          eventType,
		RepoCommonDir: repoCommonDir,
		Timestamp:     time.Now().UnixMilli(),
	}
	e.subsMu.Lock()
	for ch := range e.subs {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber is lagging; UI will pull fresh snapshot on next tick.
		}
	}
	e.subsMu.Unlock()
}

// BuildSessionKey constructs an unambiguous, injection-safe session key supporting optional subagent scopes.
func BuildSessionKey(client, rawSessionID, rawScope string) (key string, ephemeral bool) {
	c := strings.ToLower(strings.TrimSpace(client))
	if c == "" {
		c = "cli"
	}
	escID := escapeSessionPart(strings.TrimSpace(rawSessionID))
	if escID == "" {
		return "", false
	}
	base := c + ":" + escID
	if len(base) > 120 {
		h := sha1.Sum([]byte(base))
		base = c + ":" + hex.EncodeToString(h[:10])
	}
	scope := strings.TrimSpace(rawScope)
	if scope == "" {
		return base, false
	}
	slug := nonSlugRe.ReplaceAllString(strings.ToLower(scope), "-")
	slug = strings.Trim(slug, "-")
	if len(slug) > 24 {
		slug = slug[:24]
	}
	if slug == "" {
		slug = "sub"
	}
	h := sha1.Sum([]byte(scope))
	return base + "::" + slug + "-" + hex.EncodeToString(h[:4]), true
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func escapeSessionPart(s string) string {
	s = strings.ReplaceAll(s, "%", "%25")
	s = strings.ReplaceAll(s, "::", "%3A%3A")
	return s
}

func sessionCompositeKey(repoCommonDir, sessionKey string) string {
	return repoCommonDir + "\x00" + sessionKey
}

func shortID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func (e *Engine) ensureRepoLocked(layout *repo.Layout) *store.RepoRecord {
	now := time.Now().UnixMilli()
	if existing, ok := e.repos[layout.CommonGitDir]; ok {
		changed := false
		if existing.CheckoutRoot != layout.CheckoutRoot && !layout.IsLinkedWorktree {
			existing.CheckoutRoot = layout.CheckoutRoot
			changed = true
		}
		if !e.legacyChecked[layout.CommonGitDir] {
			e.legacyChecked[layout.CommonGitDir] = true
			if importedMode, _ := e.store.ImportLegacyCoordState(layout.CommonGitDir, existing.CheckoutRoot); importedMode != "" && existing.WorkflowMode == "main" && importedMode != existing.WorkflowMode {
				existing.WorkflowMode = importedMode
				changed = true
			}
		}
		if changed {
			existing.UpdatedAt = now
			_ = e.store.UpsertRepo(*existing)
		}
		return existing
	}
	mode := "main"
	e.legacyChecked[layout.CommonGitDir] = true
	if importedMode, _ := e.store.ImportLegacyCoordState(layout.CommonGitDir, layout.CheckoutRoot); importedMode != "" {
		mode = importedMode
	}
	rec := &store.RepoRecord{
		CommonGitDir: layout.CommonGitDir,
		RepoID:       layout.RepoID,
		CheckoutRoot: layout.CheckoutRoot,
		WorkflowMode: mode,
		UpdatedAt:    now,
	}
	e.repos[layout.CommonGitDir] = rec
	_ = e.store.UpsertRepo(*rec)
	return rec
}

func (e *Engine) upsertSessionLocked(layout *repo.Layout, client, sessionKey string, pid int, ephemeral bool, worktreePath string) (sess *store.SessionRecord, newlyJoined bool, needsPersist bool) {
	now := time.Now().UnixMilli()
	ttl := DefaultLeaseTTL
	if ephemeral {
		ttl = EphemeralLeaseTTL
	}
	headSHA, branch, _ := repo.ReadHead(layout)
	ck := sessionCompositeKey(layout.CommonGitDir, sessionKey)
	if id, ok := e.sessionKeys[ck]; ok {
		if s, ok := e.sessions[id]; ok {
			metaChanged := false
			s.LastSeenAt = now
			s.LeaseExpiresAt = now + ttl.Milliseconds()
			if pid > 0 && pid != s.PID {
				s.PID = pid
				s.PIDStart = proc.StartTime(pid)
				metaChanged = true
			}
			if branch != "" && branch != s.Branch {
				s.Branch = branch
				metaChanged = true
			}
			if worktreePath != "" && worktreePath != s.WorktreePath {
				s.WorktreePath = worktreePath
				metaChanged = true
			}
			if s.LastSeenHead == "" && headSHA != "" {
				s.LastSeenHead = headSHA
				metaChanged = true
			}
			dirty := metaChanged || now-e.sessionPersisted[s.ID] >= SessionPersistInterval.Milliseconds()
			return s, false, dirty
		}
	}

	prefix := strings.ToLower(strings.TrimSpace(client))
	if prefix == "" {
		prefix = "agent"
	}
	h := sha1.Sum([]byte(layout.CommonGitDir + "\x00" + sessionKey))
	id := fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(h[:4]))
	if _, clash := e.sessions[id]; clash {
		id = shortID(prefix)
	}
	pidStart := ""
	if pid > 0 {
		pidStart = proc.StartTime(pid)
	}
	s := &store.SessionRecord{
		ID:             id,
		RepoCommonDir:  layout.CommonGitDir,
		SessionKey:     sessionKey,
		Client:         prefix,
		PID:            pid,
		PIDStart:       pidStart,
		WorktreePath:   worktreePath,
		Branch:         branch,
		Status:         "active",
		Ephemeral:      ephemeral,
		TouchedFiles:   []string{},
		RecentFiles:    []string{},
		LastSeenHead:   headSHA,
		CreatedAt:      now,
		LastSeenAt:     now,
		LeaseExpiresAt: now + ttl.Milliseconds(),
	}
	e.putSessionLocked(s)
	_ = e.store.UpsertSession(cloneSessionRecord(s))
	e.sessionPersisted[s.ID] = now
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, s.ID, "session_joined", map[string]any{
		"client":    s.Client,
		"pid":       s.PID,
		"ephemeral": s.Ephemeral,
	})
	return s, true, false
}

var sessionRev atomic.Uint64

// cloneSessionRecord copies a session for use after e.mu is released. Call it with e.mu held, so that copies are
// numbered in the order the changes were made.
func cloneSessionRecord(s *store.SessionRecord) store.SessionRecord {
	cp := *s
	cp.Rev = sessionRev.Add(1)
	cp.TouchedFiles = slices.Clone(s.TouchedFiles)
	cp.RecentFiles = slices.Clone(s.RecentFiles)
	return cp
}

// saveLock writes a lock without holding e.mu. If it was released in the meantime, its row goes again, so a
// restart can't bring it back.
func (e *Engine) saveLock(l store.LockRecord) {
	_ = e.store.UpsertLock(l)
	e.mu.RLock()
	_, held := e.locks[l.ID]
	e.mu.RUnlock()
	if !held {
		_ = e.store.DeleteLock(l.ID)
	}
}

func cloneTaskRecord(t *store.TaskRecord) store.TaskRecord {
	cp := *t
	cp.ScopeGlobs = slices.Clone(t.ScopeGlobs)
	return cp
}

// FlushSessions persists any active session heartbeats that were debounced in memory.
func (e *Engine) FlushSessions() {
	e.mu.Lock()
	var toPersist []store.SessionRecord
	for id, s := range e.sessions {
		if s.LastSeenAt > e.sessionPersisted[id] {
			toPersist = append(toPersist, cloneSessionRecord(s))
			e.sessionPersisted[id] = s.LastSeenAt
		}
	}
	e.mu.Unlock()
	for _, s := range toPersist {
		_ = e.store.UpsertSession(s)
	}
}

// ReapExpired removes dead OS processes and expired leases. Called periodically by the daemon
// background loop so hot-path hooks never stall on process table scans.
func (e *Engine) ReapExpired() int {
	e.mu.Lock()
	now := time.Now().UnixMilli()
	reaped := 0
	var changedRepos []string
	var dirtyHeartbeats []store.SessionRecord

	// 1. Reap dead or expired sessions FIRST, extending live host sessions and their active locks
	// before pruning expired locks (otherwise a long-running agent loses its locks while its session survives).
	extendedSessions := make(map[string]int64)
	for id, s := range e.sessions {
		if s.Status != "active" {
			continue
		}
		dead := false
		if s.PID > 0 && !proc.IsAlive(s.PID, s.PIDStart) {
			dead = true
		} else if s.LeaseExpiresAt <= now {
			if s.Ephemeral || s.PID <= 0 {
				dead = true
			} else if proc.IsAlive(s.PID, s.PIDStart) {
				// Long-lived live host (e.g. Claude running a 40m test command): extend lease
				// while the host process is alive and not ephemeral.
				newExpiry := now + DefaultLeaseTTL.Milliseconds()
				s.LeaseExpiresAt = newExpiry
				extendedSessions[id] = newExpiry
				dirtyHeartbeats = append(dirtyHeartbeats, cloneSessionRecord(s))
				e.sessionPersisted[id] = now
			} else {
				dead = true
			}
		} else if s.LastSeenAt > e.sessionPersisted[id] && now-e.sessionPersisted[id] >= SessionPersistInterval.Milliseconds() {
			dirtyHeartbeats = append(dirtyHeartbeats, cloneSessionRecord(s))
			e.sessionPersisted[id] = s.LastSeenAt
		}
		if dead {
			e.retireSessionLocked(id, "dead")
			changedRepos = append(changedRepos, s.RepoCommonDir)
			reaped++
		}
	}

	// 2. Extend locks belonging to live renewed sessions; prune genuinely expired locks.
	var extendedLocks []store.LockRecord
	for id, l := range e.locks {
		if newExp, ok := extendedSessions[l.OwnerSessionID]; ok {
			if l.ExpiresAt < newExp {
				l.ExpiresAt = newExp
				extendedLocks = append(extendedLocks, *l)
			}
			continue
		}
		if l.ExpiresAt <= now {
			// Also renew locks for live non-ephemeral sessions whose own lease is still active.
			if owner, ok := e.sessions[l.OwnerSessionID]; ok && owner.Status == "active" && !owner.Ephemeral && owner.PID > 0 && proc.IsAlive(owner.PID, owner.PIDStart) {
				l.ExpiresAt = now + DefaultLeaseTTL.Milliseconds()
				extendedLocks = append(extendedLocks, *l)
				continue
			}
			e.deleteLockLocked(l)
			_ = e.store.DeleteLock(id)
			changedRepos = append(changedRepos, l.RepoCommonDir)
		}
	}

	// 3. Prune expired mutexes, ports, and stale module registrations.
	e.pruneExpiredModulesLocked(now)
	for k, m := range e.mutexes {
		if m.ExpiresAt <= now {
			delete(e.mutexes, k)
		}
	}
	for k, p := range e.ports {
		if p.ExpiresAt <= now {
			delete(e.ports, k)
		}
	}
	e.mu.Unlock()

	for _, l := range extendedLocks {
		e.saveLock(l)
	}
	for _, s := range dirtyHeartbeats {
		_ = e.store.UpsertSession(s)
	}
	if len(changedRepos) > 0 {
		e.broadcast("state_changed", changedRepos[0])
	}
	return reaped
}

func (e *Engine) countReapableSessions() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	now := time.Now().UnixMilli()
	count := 0
	for _, s := range e.sessions {
		if s.Status != "active" {
			continue
		}
		if s.PID > 0 && !proc.IsAlive(s.PID, s.PIDStart) {
			count++
		} else if s.LeaseExpiresAt <= now && (s.Ephemeral || s.PID <= 0 || !proc.IsAlive(s.PID, s.PIDStart)) {
			count++
		}
	}
	return count
}

func (e *Engine) retireSessionLocked(sessionID, newStatus string) {
	s, ok := e.sessions[sessionID]
	if !ok {
		return
	}
	now := time.Now().UnixMilli()
	s.Status = newStatus
	s.LastSeenAt = now
	_ = e.store.UpsertSession(cloneSessionRecord(s))
	e.deleteSessionLocked(s)

	for _, l := range e.locksByRepo[s.RepoCommonDir] {
		if l.OwnerSessionID == sessionID {
			e.deleteLockLocked(l)
		}
	}
	_ = e.store.DeleteLocksForSession(sessionID)

	for k, m := range e.mutexes {
		if m.OwnerSessionID == sessionID {
			delete(e.mutexes, k)
		}
	}
	for k, p := range e.ports {
		if p.OwnerSessionID == sessionID {
			delete(e.ports, k)
		}
	}

	if r, ok := e.repos[s.RepoCommonDir]; ok {
		_, _ = e.store.AppendEvent(s.RepoCommonDir, r.RepoID, sessionID, "session_"+newStatus, map[string]any{
			"client": s.Client,
			"pid":    s.PID,
		})
	}
}

// PreHookRequest is sent by `kith hook pre` over the Unix socket.
type PreHookRequest struct {
	RepoDir     string                 `json:"repoDir"`
	Client      string                 `json:"client"`
	SessionID   string                 `json:"sessionId"`
	Scope       string                 `json:"scope,omitempty"`
	PID         int                    `json:"pid"`
	ToolName    string                 `json:"toolName"`
	FilePath    string                 `json:"filePath,omitempty"`
	Command     string                 `json:"command,omitempty"`
	Enforcement string                 `json:"enforcement,omitempty"`
	CheckOnly   bool                   `json:"checkOnly,omitempty"` // look for a conflict without locking the file
	Host        *moduleapi.HostContext `json:"host,omitempty"`
}

// PreHookResponse is returned by the daemon in <1 ms.
type PreHookResponse struct {
	Allowed   bool   `json:"allowed"`
	ExitCode  int    `json:"exitCode"`
	Message   string `json:"message,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

// HandlePreHook executes the hot-path pre-tool check purely in memory (persisting only on state changes).
func (e *Engine) HandlePreHook(req PreHookRequest) PreHookResponse {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return PreHookResponse{Allowed: true, ExitCode: 0}
	}
	key, ephemeral := BuildSessionKey(req.Client, req.SessionID, req.Scope)
	if key == "" {
		return PreHookResponse{Allowed: true, ExitCode: 0}
	}
	enforcement := strings.ToLower(strings.TrimSpace(req.Enforcement))
	if enforcement == "" {
		enforcement = e.GetEnforcementMode()
	}
	if enforcement == "off" {
		return PreHookResponse{Allowed: true, ExitCode: 0}
	}

	tool := strings.ToLower(strings.TrimSpace(req.ToolName))
	isEdit := req.FilePath != "" && (strings.Contains(tool, "edit") || strings.Contains(tool, "write") || strings.Contains(tool, "replace") || strings.Contains(tool, "delete"))
	isBash := tool == "bash" || tool == "run_command" || req.Command != ""

	var relFile string
	if isEdit {
		rel, err := repo.NormalizeRelPath(layout.CheckoutRoot, req.FilePath)
		if err != nil {
			// File is outside this repository (e.g. /tmp or ~/.claude memory): pass through silently.
			return PreHookResponse{Allowed: true, ExitCode: 0}
		}
		if e.isIgnoredCached(layout.CheckoutRoot, rel) {
			return PreHookResponse{Allowed: true, ExitCode: 0}
		}
		relFile = rel
	}

	head := e.scanHeadMove(layout, req.SessionID, req.Scope, key)

	e.mu.Lock()
	e.ensureRepoLocked(layout)
	worktree := ""
	if layout.IsLinkedWorktree {
		worktree = layout.CheckoutRoot
	}
	sess, newlyJoined, sessDirty := e.hookSessionLocked(layout, req.Client, req.SessionID, req.Scope, key, req.PID, ephemeral, worktree)
	e.recordSessionHostLocked(sess.ID, req.Host, req.PID)
	e.sessionActivity[sess.ID] = moduleapi.SessionActivity{
		State:     moduleapi.StateWorking,
		Detail:    req.ToolName,
		UpdatedAt: sess.LastSeenAt,
	}

	var notices []string
	linked := e.linkedSessionLocked(sess.ID)
	peerCount := e.countRepoPeersWithLinkedLocked(layout.CommonGitDir, sess.ID, linked)
	if newlyJoined && peerCount > 0 {
		notices = append(notices, fmt.Sprintf("[kith] %d sessions active in %s; enforcing file locks.", peerCount+1, filepath.Base(layout.CheckoutRoot)))
	}

	// Check HEAD drift once per new HEAD SHA.
	if drift, headUpdated := e.consumeHeadDriftLocked(head, sess, relFile); drift != "" || headUpdated {
		if headUpdated {
			sessDirty = true
		}
		if drift != "" {
			notices = append(notices, drift)
		}
	}

	// 1. Pre-Edit file lock check & auto-acquire.
	if isEdit && relFile != "" {
		if conflict := e.findConflictingLockWithLinkedLocked(layout.CommonGitDir, sess.ID, linked, glob.Literal(relFile)); conflict != nil {
			owner := e.sessions[conflict.OwnerSessionID]
			detail := formatLockConflict(relFile, conflict, owner, e.activeTaskForSessionLocked(layout.CommonGitDir, conflict.OwnerSessionID))
			e.sessionActivity[sess.ID] = moduleapi.SessionActivity{
				State:     moduleapi.StateBlocked,
				Detail:    "Blocked on " + relFile,
				UpdatedAt: sess.LastSeenAt,
			}
			var persistSnap *store.SessionRecord
			if sessDirty {
				cp := cloneSessionRecord(sess)
				persistSnap = &cp
				e.sessionPersisted[sess.ID] = sess.LastSeenAt
			}
			e.mu.Unlock()
			if persistSnap != nil {
				_ = e.store.UpsertSession(*persistSnap)
			}
			_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sess.ID, "lock_conflict", map[string]any{
				"filePath": relFile,
				"owner":    conflict.OwnerSessionID,
				"pattern":  conflict.Pattern,
			})
			e.broadcast("lock_conflict", layout.CommonGitDir)
			if enforcement == "warn" {
				return PreHookResponse{Allowed: true, ExitCode: 0, Message: "[KITH WARNING] " + detail, SessionID: sess.ID}
			}
			return PreHookResponse{Allowed: false, ExitCode: 2, Message: detail, SessionID: sess.ID}
		}

		if req.CheckOnly {
			sessID := sess.ID
			e.mu.Unlock()
			return PreHookResponse{Allowed: true, SessionID: sessID}
		}

		// Acquire exclusive lock unless already held by this session with >60s left.
		lockChanged, newLock, lockType := e.ensureFileLockInMemLocked(layout, sess, glob.Literal(relFile), "Auto-locked on "+req.ToolName)
		touched := recordFileTouch(sess, relFile)
		var persistSnap *store.SessionRecord
		if sessDirty || touched {
			cp := cloneSessionRecord(sess)
			persistSnap = &cp
			e.sessionPersisted[sess.ID] = sess.LastSeenAt
		}
		sessID := sess.ID
		e.mu.Unlock()

		if newLock != nil {
			e.saveLock(*newLock)
			if lockType != "" {
				_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sessID, "lock_acquired", map[string]any{
					"pattern":  newLock.Pattern,
					"lockType": lockType,
				})
			}
		}
		if persistSnap != nil {
			_ = e.store.UpsertSession(*persistSnap)
		}
		if lockChanged {
			e.broadcast("lock_acquired", layout.CommonGitDir)
		}
		return PreHookResponse{Allowed: true, ExitCode: 0, Message: strings.Join(notices, "\n"), SessionID: sessID}
	}

	// 2. Pre-Bash destructive shared-checkout guard (fast pattern check, zero whole-repo hashing!).
	if isBash {
		sessID := sess.ID
		var persistSnap *store.SessionRecord
		if sessDirty {
			cp := cloneSessionRecord(sess)
			persistSnap = &cp
			e.sessionPersisted[sess.ID] = sess.LastSeenAt
		}
		// Only treat a linked worktree as isolated when no peer session shares that same checkout root.
		isolatedWorktree := layout.IsLinkedWorktree && !e.hasPeerInCheckoutLocked(layout.CommonGitDir, layout.CheckoutRoot, sess.ID, linked)
		safe, reason := gitops.CheckSharedBashSafety(req.Command, peerCount > 0, isolatedWorktree, sessID, layout.CheckoutRoot)
		e.mu.Unlock()
		if persistSnap != nil {
			_ = e.store.UpsertSession(*persistSnap)
		}
		if !safe {
			msg := "[KITH BASH GUARD] " + reason
			if enforcement == "warn" {
				return PreHookResponse{Allowed: true, ExitCode: 0, Message: msg, SessionID: sessID}
			}
			return PreHookResponse{Allowed: false, ExitCode: 2, Message: msg, SessionID: sessID}
		}
		return PreHookResponse{Allowed: true, ExitCode: 0, Message: strings.Join(notices, "\n"), SessionID: sessID}
	}

	var persistSnap *store.SessionRecord
	if sessDirty {
		cp := cloneSessionRecord(sess)
		persistSnap = &cp
		e.sessionPersisted[sess.ID] = sess.LastSeenAt
	}
	sessID := sess.ID
	e.mu.Unlock()
	if persistSnap != nil {
		_ = e.store.UpsertSession(*persistSnap)
	}
	return PreHookResponse{Allowed: true, ExitCode: 0, Message: strings.Join(notices, "\n"), SessionID: sessID}
}

// PostHookRequest is sent by `kith hook post`.
type PostHookRequest struct {
	RepoDir   string `json:"repoDir"`
	Client    string `json:"client"`
	SessionID string `json:"sessionId"`
	Scope     string `json:"scope,omitempty"`
	PID       int    `json:"pid"`
	ToolName  string `json:"toolName"`
	FilePath  string `json:"filePath,omitempty"`
}

// PostHookResponse returns optional concise context (e.g. HEAD drift notice).
type PostHookResponse struct {
	UserMessage string `json:"userMessage,omitempty"` // sent by the user from Fleet
	Message     string `json:"message,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
}

// HandlePostHook updates touched files and checks HEAD drift without running shadow-git or AST writes.
func (e *Engine) HandlePostHook(req PostHookRequest) PostHookResponse {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return PostHookResponse{}
	}
	key, ephemeral := BuildSessionKey(req.Client, req.SessionID, req.Scope)
	if key == "" {
		return PostHookResponse{}
	}
	var relFile string
	if req.FilePath != "" {
		if rel, err := repo.NormalizeRelPath(layout.CheckoutRoot, req.FilePath); err == nil && !e.isIgnoredCached(layout.CheckoutRoot, rel) {
			relFile = rel
		}
	}

	head := e.scanHeadMove(layout, req.SessionID, req.Scope, key)

	e.mu.Lock()
	e.ensureRepoLocked(layout)
	worktree := ""
	if layout.IsLinkedWorktree {
		worktree = layout.CheckoutRoot
	}
	sess, _, sessDirty := e.hookSessionLocked(layout, req.Client, req.SessionID, req.Scope, key, req.PID, ephemeral, worktree)
	changed := false
	if relFile != "" {
		if recordFileTouch(sess, relFile) {
			changed = true
		}
	}
	drift, headUpdated := e.consumeHeadDriftLocked(head, sess, relFile)
	var persistSnap *store.SessionRecord
	if sessDirty || changed || headUpdated {
		cp := cloneSessionRecord(sess)
		persistSnap = &cp
		e.sessionPersisted[sess.ID] = sess.LastSeenAt
	}
	sessID := sess.ID
	e.mu.Unlock()

	if persistSnap != nil {
		_ = e.store.UpsertSession(*persistSnap)
	}
	if changed {
		e.broadcast("file_touched", layout.CommonGitDir)
	}
	return PostHookResponse{Message: drift, SessionID: sessID}
}

// StopHookRequest is sent by `kith hook stop` at the end of a turn.
type StopHookRequest struct {
	RepoDir   string `json:"repoDir"`
	Client    string `json:"client"`
	SessionID string `json:"sessionId"`
	Scope     string `json:"scope,omitempty"`
	PID       int    `json:"pid"`
}

// HandleStopHook releases ad-hoc per-turn file locks on taskless sessions while keeping
// long-lived client presence alive (and immediately retires ephemeral scoped subagents).
func (e *Engine) HandleStopHook(req StopHookRequest) {
	key, ephemeral := BuildSessionKey(req.Client, req.SessionID, req.Scope)
	if key == "" {
		return
	}
	var targetCommonDir string
	if strings.TrimSpace(req.RepoDir) != "" {
		if layout, err := repo.Discover(req.RepoDir); err == nil {
			targetCommonDir = layout.CommonGitDir
		}
	}
	now := time.Now().UnixMilli()
	e.mu.Lock()
	var touchedRepos []string
	for id, s := range e.sessions {
		if targetCommonDir != "" && s.RepoCommonDir != targetCommonDir {
			continue
		}
		if s.SessionKey != key && !(id == req.SessionID && strings.TrimSpace(req.Scope) == "") {
			continue
		}
		linked := e.linkedSessionLocked(id)
		hasTask := e.activeTaskForSessionLocked(s.RepoCommonDir, id) != nil ||
			(linked != "" && e.activeTaskForSessionLocked(s.RepoCommonDir, linked) != nil)
		if ephemeral && !hasTask {
			e.retireSessionLocked(id, "completed")
			touchedRepos = append(touchedRepos, s.RepoCommonDir)
			continue
		}
		s.LastSeenAt = now
		s.LeaseExpiresAt = now + DefaultLeaseTTL.Milliseconds()
		s.TouchedFiles = []string{}
		if s.WorktreePath != "" {
			e.sessionActivity[id] = moduleapi.SessionActivity{
				State:     moduleapi.StateReadyToMerge,
				Detail:    "Turn complete in worktree",
				UpdatedAt: now,
			}
		} else {
			e.sessionActivity[id] = moduleapi.SessionActivity{
				State:     moduleapi.StateIdle,
				Detail:    "Waiting for next prompt",
				UpdatedAt: now,
			}
		}
		_ = e.store.UpsertSession(cloneSessionRecord(s))
		e.sessionPersisted[id] = now
		if !hasTask {
			released := false
			for _, l := range e.locksByRepo[s.RepoCommonDir] {
				if l.OwnerSessionID == id {
					e.deleteLockLocked(l)
					released = true
				}
			}
			if released {
				_ = e.store.DeleteLocksForSession(id)
				touchedRepos = append(touchedRepos, s.RepoCommonDir)
			}
		}
	}
	e.mu.Unlock()

	if len(touchedRepos) > 0 {
		e.broadcast("turn_stopped", touchedRepos[0])
	}
}

// ClaimRequest requests exclusive file/glob/symbol locks for a session.
type ClaimRequest struct {
	RepoDir   string   `json:"repoDir"`
	SessionID string   `json:"sessionId"`
	Client    string   `json:"client,omitempty"`
	PID       int      `json:"pid,omitempty"`
	Patterns  []string `json:"patterns"`
	Reason    string   `json:"reason,omitempty"`
	Release   bool     `json:"release,omitempty"`
}

// ClaimConflict describes a lock held by another active session.
type ClaimConflict struct {
	Requested string `json:"requested"`
	HeldBy    string `json:"heldBy"`
	Pattern   string `json:"pattern"`
	Reason    string `json:"reason,omitempty"`
}

// ClaimResponse reports acquired or conflicting claims.
type ClaimResponse struct {
	OK        bool            `json:"ok"`
	SessionID string          `json:"sessionId"`
	Acquired  []string        `json:"acquired,omitempty"`
	Released  int             `json:"released,omitempty"`
	Conflicts []ClaimConflict `json:"conflicts,omitempty"`
}

// HandleClaim acquires or releases explicit claims for a session (used by CLI & MCP `kith_claim`).
func (e *Engine) HandleClaim(req ClaimRequest) (ClaimResponse, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return ClaimResponse{}, err
	}
	patterns, err := claimPatterns(layout, req.Patterns)
	if err != nil && !req.Release {
		return ClaimResponse{}, err
	}
	e.mu.Lock()
	e.ensureRepoLocked(layout)
	sess := e.resolveOrCreateSessionLocked(layout, req.SessionID, req.Client, req.PID)

	if req.Release {
		released := 0
		if len(req.Patterns) == 0 {
			for _, l := range e.locksByRepo[layout.CommonGitDir] {
				if l.OwnerSessionID == sess.ID {
					e.deleteLockLocked(l)
					released++
				}
			}
			_ = e.store.DeleteLocksForSession(sess.ID)
		} else {
			want := make(map[string]bool, len(req.Patterns))
			for _, p := range patterns {
				want[p] = true
			}
			for _, p := range req.Patterns {
				// Match as written too, and as a directory that has since been deleted.
				n := glob.Normalize(p)
				want[n], want[n+"/**"] = true, true
			}
			for _, l := range e.locksByRepo[layout.CommonGitDir] {
				if l.OwnerSessionID == sess.ID && want[l.Pattern] {
					e.deleteLockLocked(l)
					_ = e.store.DeleteLock(l.ID)
					released++
				}
			}
		}
		e.mu.Unlock()
		if released > 0 {
			e.broadcast("locks_released", layout.CommonGitDir)
		}
		return ClaimResponse{OK: true, SessionID: sess.ID, Released: released}, nil
	}

	normalized := make([]string, 0, len(req.Patterns))
	var conflicts []ClaimConflict
	for _, p := range patterns {
		if c := e.findConflictingLockLocked(layout.CommonGitDir, sess.ID, p); c != nil {
			conflicts = append(conflicts, ClaimConflict{
				Requested: p,
				HeldBy:    c.OwnerSessionID,
				Pattern:   c.Pattern,
				Reason:    c.Reason,
			})
			continue
		}
		normalized = append(normalized, p)
	}
	if len(conflicts) > 0 {
		e.mu.Unlock()
		return ClaimResponse{OK: false, SessionID: sess.ID, Conflicts: conflicts}, nil
	}
	for _, p := range normalized {
		e.ensureFileLockLocked(layout, sess, p, req.Reason)
	}
	e.mu.Unlock()
	if len(normalized) > 0 {
		e.broadcast("lock_acquired", layout.CommonGitDir)
	}
	return ClaimResponse{OK: true, SessionID: sess.ID, Acquired: normalized}, nil
}

// BeginWorkRequest declares a task + optional explicit scope globs (`kith_work`).
type BeginWorkRequest struct {
	RepoDir         string   `json:"repoDir"`
	SessionID       string   `json:"sessionId,omitempty"`
	Client          string   `json:"client,omitempty"`
	PID             int      `json:"pid,omitempty"`
	Title           string   `json:"title"`
	IntentSummary   string   `json:"intentSummary,omitempty"`
	ScopeGlobs      []string `json:"scopeGlobs,omitempty"`
	IsolateWorktree bool     `json:"isolateWorktree,omitempty"`
}

// BeginWorkResponse returns session, task, optional worktree, and any claim conflicts.
type BeginWorkResponse struct {
	OK        bool                  `json:"ok"`
	SessionID string                `json:"sessionId"`
	Task      *store.TaskRecord     `json:"task,omitempty"`
	Worktree  *store.WorktreeRecord `json:"worktree,omitempty"`
	Conflicts []ClaimConflict       `json:"conflicts,omitempty"`
	Brief     RepoStatus            `json:"brief"`
}

// HandleBeginWork registers a session, opens a task, and claims only explicitly provided scopeGlobs (never `**` by default).
func (e *Engine) HandleBeginWork(req BeginWorkRequest) (BeginWorkResponse, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return BeginWorkResponse{}, err
	}
	scopes, err := claimPatterns(layout, req.ScopeGlobs)
	if err != nil {
		return BeginWorkResponse{}, err
	}
	now := time.Now().UnixMilli()
	e.mu.Lock()
	e.ensureRepoLocked(layout)
	_, sessionExisted := e.sessions[req.SessionID]
	sess := e.resolveOrCreateSessionLocked(layout, req.SessionID, req.Client, req.PID)
	heldBefore := make(map[string]bool)
	for id, l := range e.locksByRepo[layout.CommonGitDir] {
		if l.OwnerSessionID == sess.ID {
			heldBefore[id] = true
		}
	}

	var conflicts []ClaimConflict
	cleanScopes := make([]string, 0, len(req.ScopeGlobs))
	for _, p := range scopes {
		if c := e.findConflictingLockLocked(layout.CommonGitDir, sess.ID, p); c != nil {
			conflicts = append(conflicts, ClaimConflict{
				Requested: p,
				HeldBy:    c.OwnerSessionID,
				Pattern:   c.Pattern,
				Reason:    c.Reason,
			})
		} else {
			cleanScopes = append(cleanScopes, p)
		}
	}
	if len(conflicts) > 0 {
		status := e.repoStatusMemoryLocked(layout, now)
		e.mu.Unlock()
		statuses := []RepoStatus{status}
		e.hydrateRepoStatuses([]*repo.Layout{layout}, statuses)
		return BeginWorkResponse{OK: false, SessionID: sess.ID, Conflicts: conflicts, Brief: statuses[0]}, nil
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Active work"
	}
	task := &store.TaskRecord{
		ID:             shortID("task"),
		RepoCommonDir:  layout.CommonGitDir,
		Title:          title,
		IntentSummary:  strings.TrimSpace(req.IntentSummary),
		Status:         "active",
		OwnerSessionID: sess.ID,
		ScopeGlobs:     cleanScopes,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	e.putTaskLocked(task)
	_ = e.store.UpsertTask(*task)

	for _, p := range cleanScopes {
		e.ensureFileLockLocked(layout, sess, p, title)
	}
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sess.ID, "task_started", map[string]any{
		"taskId": task.ID,
		"title":  task.Title,
		"scopes": cleanScopes,
	})
	// Honor explicit IsolateWorktree requests regardless of repo default mode (e.g. `kith run --worktree`,
	// `kith dispatch`, or `kith_work isolateWorktree: true`). If creation fails, fail loudly instead of
	// silently executing inside the shared primary checkout.
	wantWT := req.IsolateWorktree && sess.WorktreePath == ""
	sessID := sess.ID
	taskID := task.ID
	status := e.repoStatusMemoryLocked(layout, now)
	e.mu.Unlock()

	var wtRec *store.WorktreeRecord
	if wantWT {
		created, wtErr := e.CreateWorktree(layout.CheckoutRoot, sessID, "")
		if wtErr != nil {
			// Roll back newly created task & claims so caller doesn't leak locks on a failed isolated start.
			e.mu.Lock()
			if t := e.tasks[taskID]; t != nil {
				e.deleteTaskLocked(t)
			}
			for id, l := range e.locksByRepo[layout.CommonGitDir] {
				if l.OwnerSessionID == sessID && !heldBefore[id] {
					e.deleteLockLocked(l)
					_ = e.store.DeleteLock(id)
				}
			}
			if !sessionExisted {
				e.retireSessionLocked(sessID, "abandoned")
			}
			e.mu.Unlock()
			return BeginWorkResponse{}, fmt.Errorf("create isolated worktree: %w", wtErr)
		}
		wtRec = created
		e.mu.RLock()
		status = e.repoStatusMemoryLocked(layout, time.Now().UnixMilli())
		e.mu.RUnlock()
	}
	statuses := []RepoStatus{status}
	e.hydrateRepoStatuses([]*repo.Layout{layout}, statuses)
	e.broadcast("task_started", layout.CommonGitDir)
	return BeginWorkResponse{OK: true, SessionID: sessID, Task: task, Worktree: wtRec, Brief: statuses[0]}, nil
}

// HandoffRequest records a structured handoff note.
type HandoffRequest struct {
	RepoDir     string         `json:"repoDir"`
	SessionID   string         `json:"sessionId,omitempty"`
	Client      string         `json:"client,omitempty"`
	TaskID      string         `json:"taskId,omitempty"`
	Kind        string         `json:"kind,omitempty"`
	Summary     string         `json:"summary"`
	Details     map[string]any `json:"details,omitempty"`
	Files       []string       `json:"files,omitempty"`
	ReleaseTask bool           `json:"releaseTask,omitempty"`
}

// HandleWriteHandoff stores a handoff note and optionally releases the task/locks.
func (e *Engine) HandleWriteHandoff(req HandoffRequest) (*store.HandoffRecord, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		return nil, fmt.Errorf("handoff summary is required")
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "progress"
	}
	_, branch, _ := repo.ReadHead(layout)

	e.mu.Lock()
	e.ensureRepoLocked(layout)
	sessID := strings.TrimSpace(req.SessionID)
	var files []string
	if len(req.Files) > 0 {
		files = req.Files
	} else if s, ok := e.sessions[sessID]; ok {
		files = append([]string(nil), s.RecentFiles...)
	}
	if sessID == "" {
		sessID = "cli"
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		if t := e.activeTaskForSessionLocked(layout.CommonGitDir, sessID); t != nil {
			taskID = t.ID
		}
	}
	h := &store.HandoffRecord{
		ID:            shortID("ho"),
		RepoCommonDir: layout.CommonGitDir,
		SessionID:     sessID,
		TaskID:        taskID,
		Kind:          kind,
		Summary:       summary,
		Details:       req.Details,
		Files:         files,
		Branch:        branch,
		CreatedAt:     time.Now().UnixMilli(),
	}
	if err := e.store.InsertHandoff(*h); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	if req.ReleaseTask && taskID != "" {
		if t, ok := e.tasks[taskID]; ok {
			owner := t.OwnerSessionID
			t.Status = "queued"
			t.OwnerSessionID = ""
			t.UpdatedAt = time.Now().UnixMilli()
			_ = e.store.UpsertTask(*t)
			for _, l := range e.locksByRepo[layout.CommonGitDir] {
				if l.OwnerSessionID == owner && containsString(t.ScopeGlobs, l.Pattern) {
					e.deleteLockLocked(l)
					_ = e.store.DeleteLock(l.ID)
				}
			}
		}
	}
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sessID, "handoff_written", map[string]any{
		"handoffId": h.ID,
		"kind":      h.Kind,
		"summary":   h.Summary,
	})
	e.mu.Unlock()
	e.broadcast("handoff_written", layout.CommonGitDir)
	return h, nil
}

// FinishWorkRequest completes a session's active task, optionally performs a scoped commit, writes a done handoff, and releases claims.
type FinishWorkRequest struct {
	RepoDir       string   `json:"repoDir"`
	SessionID     string   `json:"sessionId"`
	Summary       string   `json:"summary,omitempty"`
	CommitMessage string   `json:"commitMessage,omitempty"`
	CommitFiles   []string `json:"commitFiles,omitempty"`
	Abandon       bool     `json:"abandon,omitempty"`
}

// FinishWorkResponse summarizes completion and optional scoped commit.
type FinishWorkResponse struct {
	OK           bool                 `json:"ok"`
	SessionID    string               `json:"sessionId"`
	CommitResult *gitops.CommitResult `json:"commitResult,omitempty"`
	HandoffID    string               `json:"handoffId,omitempty"`
	Error        string               `json:"error,omitempty"`
}

// HandleFinishWork completes work cleanly and releases locks.
func (e *Engine) HandleFinishWork(req FinishWorkRequest) (FinishWorkResponse, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return FinishWorkResponse{}, err
	}

	var commitRes *gitops.CommitResult
	if strings.TrimSpace(req.CommitMessage) != "" && !req.Abandon {
		res := e.HandleCommit(CommitRequest{
			RepoDir:   req.RepoDir,
			SessionID: req.SessionID,
			Message:   req.CommitMessage,
			Files:     req.CommitFiles,
		})
		commitRes = &res
		if !res.OK {
			return FinishWorkResponse{OK: false, SessionID: req.SessionID, CommitResult: commitRes, Error: res.Error}, nil
		}
	}

	e.mu.Lock()
	e.ensureRepoLocked(layout)
	now := time.Now().UnixMilli()
	var completedTaskID string
	for id, t := range e.tasksByRepo[layout.CommonGitDir] {
		if t.OwnerSessionID == req.SessionID && t.Status == "active" {
			completedTaskID = id
			if req.Abandon {
				t.Status = "queued"
				t.OwnerSessionID = ""
			} else {
				t.Status = "done"
			}
			t.UpdatedAt = now
			_ = e.store.UpsertTask(*t)
			if t.Status == "done" {
				e.deleteTaskLocked(t)
			}
		}
	}

	var handoffID string
	summary := strings.TrimSpace(req.Summary)
	if summary == "" && commitRes != nil && commitRes.OK {
		summary = req.CommitMessage
	}
	if summary != "" {
		kind := "done"
		if req.Abandon {
			kind = "abandoned"
		}
		_, branch, _ := repo.ReadHead(layout)
		var files []string
		if commitRes != nil {
			files = commitRes.CommittedFiles
		} else if s, ok := e.sessions[req.SessionID]; ok {
			files = append([]string(nil), s.RecentFiles...)
		}
		h := store.HandoffRecord{
			ID:            shortID("ho"),
			RepoCommonDir: layout.CommonGitDir,
			SessionID:     req.SessionID,
			TaskID:        completedTaskID,
			Kind:          kind,
			Summary:       summary,
			Files:         files,
			Branch:        branch,
			CreatedAt:     now,
		}
		if err := e.store.InsertHandoff(h); err == nil {
			handoffID = h.ID
		}
	}

	status := "completed"
	if req.Abandon {
		status = "abandoned"
	}
	e.retireSessionLocked(req.SessionID, status)
	e.mu.Unlock()
	e.broadcast("work_finished", layout.CommonGitDir)
	return FinishWorkResponse{OK: true, SessionID: req.SessionID, CommitResult: commitRes, HandoffID: handoffID}, nil
}

// CommitRequest commits scoped files safely without touching peer edits.
type CommitRequest struct {
	RepoDir   string   `json:"repoDir"`
	SessionID string   `json:"sessionId,omitempty"`
	PID       int      `json:"pid,omitempty"`
	Message   string   `json:"message"`
	Files     []string `json:"files,omitempty"`
}

// HandleCommit validates ownership against peer locks, serializes per-repo commits, and executes CommitScopedFiles.
func (e *Engine) HandleCommit(req CommitRequest) gitops.CommitResult {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return gitops.CommitResult{OK: false, Error: fmt.Sprintf("not a git repository: %v", err)}
	}

	// Obtain per-repo commit lock without holding e.mu across git subprocess calls.
	e.mu.Lock()
	cLock, ok := e.commitLocks[layout.CommonGitDir]
	if !ok {
		cLock = &sync.Mutex{}
		e.commitLocks[layout.CommonGitDir] = cLock
	}
	e.mu.Unlock()

	cLock.Lock()
	defer cLock.Unlock()

	e.mu.Lock()
	e.ensureRepoLocked(layout)
	callerID := strings.TrimSpace(req.SessionID)
	if callerID == "" && req.PID > 0 {
		// Only auto-match by PID when strictly 1 active session owns that PID in this repo
		// (shared-PID hosts like Claude Desktop require explicit --session).
		var matches []string
		for id, s := range e.sessionsByRepo[layout.CommonGitDir] {
			if s.PID == req.PID && !s.Ephemeral && !(s.Client == "mcp" && e.linkedSessionLocked(id) != "") {
				matches = append(matches, id)
			}
		}
		if len(matches) == 1 {
			callerID = matches[0]
		} else if len(matches) > 1 {
			e.mu.Unlock()
			return gitops.CommitResult{
				OK:    false,
				Error: fmt.Sprintf("multiple active sessions share PID %d (%s); pass --session <id> explicitly", req.PID, strings.Join(matches, ", ")),
			}
		}
	}

	files := append([]string(nil), req.Files...)
	linked := e.linkedSessionLocked(callerID)
	if len(files) == 0 && callerID != "" {
		// Auto-collect caller's locked and touched files.
		seen := make(map[string]bool)
		for _, l := range e.locksByRepo[layout.CommonGitDir] {
			p, literal := glob.LiteralPath(l.Pattern)
			if literal && (l.OwnerSessionID == callerID || l.OwnerSessionID == linked) {
				if !seen[p] {
					seen[p] = true
					files = append(files, p)
				}
			}
		}
		for _, id := range []string{callerID, linked} {
			s, ok := e.sessions[id]
			if !ok {
				continue
			}
			for _, f := range s.TouchedFiles {
				if !seen[f] {
					seen[f] = true
					files = append(files, f)
				}
			}
		}
	}
	if len(files) == 0 {
		e.mu.Unlock()
		return gitops.CommitResult{OK: false, Error: "no files specified and no tracked edits found for this session; pass explicit file paths"}
	}

	// Refuse any file locked by another active session.
	for _, raw := range files {
		rels, err := repo.CommitPaths(layout.CheckoutRoot, raw)
		if err != nil {
			e.mu.Unlock()
			return gitops.CommitResult{OK: false, Error: err.Error()}
		}
		for _, rel := range rels {
			// The path may be a directory, so look for locks on anything under it too.
			for _, pattern := range []string{glob.Literal(rel), rel + "/**"} {
				if c := e.findConflictingLockLocked(layout.CommonGitDir, callerID, pattern); c != nil {
					e.mu.Unlock()
					return gitops.CommitResult{
						OK:    false,
						Error: fmt.Sprintf("refusing to commit %q: locked by active session %s (%s)", rel, c.OwnerSessionID, c.Pattern),
					}
				}
			}
		}
	}
	e.mu.Unlock()

	res := gitops.CommitScopedFiles(gitops.CommitParams{
		RepoRoot: layout.CheckoutRoot,
		Message:  req.Message,
		Files:    files,
	})
	if res.OK {
		e.mu.Lock()
		for _, id := range []string{callerID, linked} {
			if s, ok := e.sessions[id]; ok {
				s.LastSeenHead = res.CommitSHA
				// Remove committed files from touchedFiles.
				committedSet := make(map[string]bool, len(res.CommittedFiles))
				for _, f := range res.CommittedFiles {
					committedSet[f] = true
				}
				kept := make([]string, 0, len(s.TouchedFiles))
				for _, f := range s.TouchedFiles {
					if !committedSet[f] {
						kept = append(kept, f)
					}
				}
				s.TouchedFiles = kept
				_ = e.store.UpsertSession(cloneSessionRecord(s))
				e.sessionPersisted[s.ID] = s.LastSeenAt
			}
		}
		_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, callerID, "scoped_commit", map[string]any{
			"commit": res.CommitSHA,
			"branch": res.Branch,
			"files":  res.CommittedFiles,
		})
		e.mu.Unlock()
		e.invalidateGitCache(layout.CommonGitDir)
		e.broadcast("scoped_commit", layout.CommonGitDir)
	}
	return res
}

// ResourceRequest manages lightweight in-memory mutexes and port leases (`kith_resource`).
type ResourceRequest struct {
	RepoDir        string `json:"repoDir"`
	SessionID      string `json:"sessionId,omitempty"`
	Action         string `json:"action"` // acquire_mutex, release_mutex, acquire_port, release_port, list
	Name           string `json:"name,omitempty"`
	Token          string `json:"token,omitempty"`
	Exclusive      bool   `json:"exclusive,omitempty"` // wait even for a mutex held by the same session
	BasePort       int    `json:"basePort,omitempty"`
	TTLSeconds     int    `json:"ttlSeconds,omitempty"`
	MaxHoldSeconds int    `json:"maxHoldSeconds,omitempty"`
}

// ResourceResponse returns mutex/port allocation state.
type ResourceResponse struct {
	OK       bool         `json:"ok"`
	Acquired bool         `json:"acquired,omitempty"`
	Token    string       `json:"token,omitempty"`
	Port     int          `json:"port,omitempty"`
	Holder   string       `json:"holder,omitempty"`
	Mutexes  []MutexLease `json:"mutexes,omitempty"`
	Ports    []PortLease  `json:"ports,omitempty"`
	Error    string       `json:"error,omitempty"`
}

// HandleResource executes in-memory mutex & port leasing inside the daemon.
func (e *Engine) HandleResource(req ResourceRequest) (ResourceResponse, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return ResourceResponse{}, err
	}
	now := time.Now().UnixMilli()
	ttl := 5 * time.Minute
	if req.TTLSeconds > 0 && req.TTLSeconds <= 3600 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	switch req.Action {
	case "acquire_mutex":
		name := strings.TrimSpace(req.Name)
		if name == "" {
			return ResourceResponse{OK: false, Error: "mutex name is required"}, nil
		}
		key := layout.CommonGitDir + "\x00" + name
		if cur, ok := e.mutexes[key]; ok && cur.ExpiresAt > now {
			mine := req.Token == cur.Token || (req.SessionID != "" && req.SessionID == cur.OwnerSessionID && !req.Exclusive)
			if !mine {
				return ResourceResponse{OK: true, Acquired: false, Holder: cur.OwnerSessionID}, nil
			}
			if cur.MaxHoldSeconds > 0 && now >= cur.AcquiredAt+int64(cur.MaxHoldSeconds)*1000 {
				cur.MaxHoldExceeded = true
				return ResourceResponse{
					OK:     true,
					Holder: cur.OwnerSessionID,
					Error:  fmt.Sprintf("mutex %q exceeded max hold limit (%ds); renewal refused", name, cur.MaxHoldSeconds),
				}, nil
			}
			cur.ExpiresAt = now + ttl.Milliseconds()
			return ResourceResponse{OK: true, Acquired: true, Token: cur.Token}, nil
		}
		tok := shortID("mtx")
		maxHold := req.MaxHoldSeconds
		if maxHold < 0 {
			maxHold = 0
		}
		e.mutexes[key] = &MutexLease{
			Name:           name,
			RepoCommonDir:  layout.CommonGitDir,
			OwnerSessionID: req.SessionID,
			Token:          tok,
			AcquiredAt:     now,
			ExpiresAt:      now + ttl.Milliseconds(),
			MaxHoldSeconds: maxHold,
		}
		return ResourceResponse{OK: true, Acquired: true, Token: tok}, nil

	case "release_mutex":
		key := layout.CommonGitDir + "\x00" + strings.TrimSpace(req.Name)
		if cur, ok := e.mutexes[key]; ok {
			// A token names one lease exactly; without one, the session must match.
			mine := cur.Token == req.Token
			if req.Token == "" {
				mine = req.SessionID != "" && cur.OwnerSessionID == req.SessionID
			}
			if !mine {
				return ResourceResponse{OK: false, Holder: cur.OwnerSessionID, Error: fmt.Sprintf("mutex is held by %s", cur.OwnerSessionID)}, nil
			}
			delete(e.mutexes, key)
		}
		return ResourceResponse{OK: true}, nil

	case "acquire_port":
		svc := strings.TrimSpace(req.Name)
		if svc == "" {
			svc = "default"
		}
		key := layout.CommonGitDir + "\x00" + svc + "\x00" + req.SessionID
		if cur, ok := e.ports[key]; ok && cur.ExpiresAt > now {
			cur.ExpiresAt = now + ttl.Milliseconds()
			return ResourceResponse{OK: true, Acquired: true, Port: cur.Port}, nil
		}
		base := req.BasePort
		if base <= 1024 {
			base = 3100
		}
		used := make(map[int]bool)
		for _, p := range e.ports {
			if p.ExpiresAt > now {
				used[p.Port] = true
			}
		}
		chosen := 0
		for port := base; port < base+200; port++ {
			if used[port] {
				continue
			}
			if isTCPPortFree(port) {
				chosen = port
				break
			}
		}
		if chosen == 0 {
			return ResourceResponse{OK: false, Error: "no free TCP port available in range"}, nil
		}
		e.ports[key] = &PortLease{
			ServiceName:    svc,
			RepoCommonDir:  layout.CommonGitDir,
			OwnerSessionID: req.SessionID,
			Port:           chosen,
			AcquiredAt:     now,
			ExpiresAt:      now + ttl.Milliseconds(),
		}
		return ResourceResponse{OK: true, Acquired: true, Port: chosen}, nil

	case "release_port":
		svc := strings.TrimSpace(req.Name)
		key := layout.CommonGitDir + "\x00" + svc + "\x00" + req.SessionID
		delete(e.ports, key)
		return ResourceResponse{OK: true}, nil

	case "list":
		var mutexes []MutexLease
		for _, m := range e.mutexes {
			if m.RepoCommonDir == layout.CommonGitDir && m.ExpiresAt > now {
				mutexes = append(mutexes, mutexSnapshot(m, now))
			}
		}
		var ports []PortLease
		for _, p := range e.ports {
			if p.RepoCommonDir == layout.CommonGitDir && p.ExpiresAt > now {
				ports = append(ports, *p)
			}
		}
		return ResourceResponse{OK: true, Mutexes: mutexes, Ports: ports}, nil

	default:
		return ResourceResponse{
			OK:    false,
			Error: fmt.Sprintf("unknown resource action %q (expected acquire_mutex, release_mutex, acquire_port, release_port, or list)", req.Action),
		}, nil
	}
}

type tcpProbe struct {
	network string
	host    string
	ipv4    bool
}

var tcpPortProbes = []tcpProbe{
	{network: "tcp4", host: "127.0.0.1", ipv4: true},
	{network: "tcp4", host: "0.0.0.0", ipv4: true},
	{network: "tcp6", host: "[::1]", ipv4: false},
	{network: "tcp6", host: "[::]", ipv4: false},
}

// isTCPPortFree probes both IPv4 and IPv6 loopback and wildcard addresses.
// On macOS and Linux, binding 127.0.0.1 alone can succeed while a server is
// already listening on ::, ::1, or 0.0.0.0. IPv6 is skipped only when the
// address family itself is unavailable on the host.
func isTCPPortFree(port int) bool {
	for _, p := range tcpPortProbes {
		ln, err := net.Listen(p.network, fmt.Sprintf("%s:%d", p.host, port))
		if err == nil {
			_ = ln.Close()
			continue
		}
		if !p.ipv4 && (errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EPROTONOSUPPORT)) {
			continue
		}
		return false
	}
	return true
}

// RepoStatus is the canonical snapshot returned by status, brief, and live UI subscribers.
type RepoStatus struct {
	CheckoutRoot    string                                   `json:"checkoutRoot"`
	CommonGitDir    string                                   `json:"commonGitDir"`
	RepoID          string                                   `json:"repoId"`
	WorkflowMode    string                                   `json:"workflowMode"`
	Branch          string                                   `json:"branch,omitempty"`
	HeadSHA         string                                   `json:"headSha,omitempty"`
	DirtyCount      int                                      `json:"dirtyCount"`
	DirtyFiles      []repo.DirtyFile                         `json:"dirtyFiles,omitempty"`
	Overlaps        []repo.WorktreeOverlap                   `json:"overlaps,omitempty"`
	Sessions        []store.SessionRecord                    `json:"sessions"`
	SessionHosts    map[string]moduleapi.HostContext         `json:"sessionHosts,omitempty"`
	SessionActivity map[string]moduleapi.SessionActivity     `json:"sessionActivity,omitempty"`
	Annotations     map[string][]moduleapi.SessionAnnotation `json:"annotations,omitempty"`
	Locks           []store.LockRecord                       `json:"locks"`
	Tasks           []store.TaskRecord                       `json:"tasks"`
	Handoffs        []store.HandoffRecord                    `json:"handoffs"`
	Worktrees       []store.WorktreeRecord                   `json:"worktrees,omitempty"`
	Integrations    []store.IntegrationRecord                `json:"integrations,omitempty"`
	Mutexes         []MutexLease                             `json:"mutexes,omitempty"`
	Ports           []PortLease                              `json:"ports,omitempty"`
	ObservedAt      int64                                    `json:"observedAt"`
}

// DaemonInfo describes the live kithd process for native control-plane views.
type DaemonInfo struct {
	Version   string `json:"version"`
	PID       int    `json:"pid"`
	StartedAt int64  `json:"startedAt"`
	DBBytes   int64  `json:"dbBytes"`
}

// ActivityEvent is a workspace-scoped event entry enriched with its repo name.
type ActivityEvent struct {
	ID        int64          `json:"id"`
	RepoName  string         `json:"repoName"`
	RepoRoot  string         `json:"repoRoot"`
	SessionID string         `json:"sessionId,omitempty"`
	EventType string         `json:"eventType"`
	Payload   map[string]any `json:"payload,omitempty"`
	Timestamp int64          `json:"timestamp"`
}

// WorkspaceStatus aggregates one or more repositories (supports parent directories like ~/work).
type WorkspaceStatus struct {
	TargetDir       string                         `json:"targetDir"`
	MultiRepo       bool                           `json:"multiRepo"`
	EnforcementMode string                         `json:"enforcementMode,omitempty"`
	Daemon          *DaemonInfo                    `json:"daemon,omitempty"`
	KnownWorkspaces []string                       `json:"knownWorkspaces,omitempty"`
	RecentEvents    []ActivityEvent                `json:"recentEvents,omitempty"`
	Modules         []moduleapi.ModuleUI           `json:"modules,omitempty"`
	ActiveModules   []moduleapi.ModuleRegistration `json:"activeModules,omitempty"`
	Repos           []RepoStatus                   `json:"repos"`
	ObservedAt      int64                          `json:"observedAt"`
}

// GetStatus returns the live status for a repository or multi-repo workspace directory
// without holding the engine lock across disk or SQLite reads.
func (e *Engine) GetStatus(targetDir string) (WorkspaceStatus, error) {
	now := time.Now().UnixMilli()
	if layout, err := repo.Discover(targetDir); err == nil {
		e.mu.RLock()
		st := e.repoStatusMemoryLocked(layout, now)
		e.mu.RUnlock()
		statuses := []RepoStatus{st}
		e.hydrateRepoStatuses([]*repo.Layout{layout}, statuses)
		return WorkspaceStatus{
			TargetDir:       layout.CheckoutRoot,
			MultiRepo:       false,
			EnforcementMode: e.GetEnforcementMode(),
			Repos:           statuses,
			ObservedAt:      now,
		}, nil
	}
	children := repo.DiscoverChildren(targetDir)
	if len(children) == 0 {
		return WorkspaceStatus{
			TargetDir:       targetDir,
			MultiRepo:       false,
			EnforcementMode: e.GetEnforcementMode(),
			Repos:           []RepoStatus{},
			ObservedAt:      now,
		}, nil
	}
	e.mu.RLock()
	out := make([]RepoStatus, 0, len(children))
	for _, child := range children {
		out = append(out, e.repoStatusMemoryLocked(child, now))
	}
	e.mu.RUnlock()
	e.hydrateRepoStatuses(children, out)
	slices.SortFunc(out, func(a, b RepoStatus) int { return cmp.Compare(a.CheckoutRoot, b.CheckoutRoot) })
	return WorkspaceStatus{
		TargetDir:       targetDir,
		MultiRepo:       true,
		EnforcementMode: e.GetEnforcementMode(),
		Repos:           out,
		ObservedAt:      now,
	}, nil
}

// ClearSession removes a session (by ID or sessionKey, including scoped children) and releases its locks.
func (e *Engine) ClearSession(repoDir, target string) int {
	var commonDir string
	if layout, err := repo.Discover(repoDir); err == nil {
		commonDir = layout.CommonGitDir
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	cleared := 0
	candidates := e.sessions
	if commonDir != "" {
		candidates = e.sessionsByRepo[commonDir]
	}
	var toRetire []string
	for id, s := range candidates {
		match := target == "" ||
			id == target ||
			s.SessionKey == target ||
			strings.HasPrefix(s.SessionKey, target+"::")
		if match {
			toRetire = append(toRetire, id)
		}
	}
	for _, id := range toRetire {
		e.retireSessionLocked(id, "cleared")
		cleared++
	}
	if cleared > 0 {
		e.broadcast("session_cleared", commonDir)
	}
	return cleared
}

// QueryEvents reads the durable event log for a repo.
func (e *Engine) QueryEvents(repoDir string, sinceID int64, prefix string, limit int) ([]store.EventRecord, error) {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return nil, err
	}
	return e.store.QueryEvents(layout.CommonGitDir, sinceID, prefix, limit)
}

// RunGC reaps expired sessions/locks and compacts the durable SQLite store (or previews when dryRun is true).
func (e *Engine) RunGC(repoDir string, staleDays int, dryRun bool) (store.GCStats, int, error) {
	if staleDays <= 0 {
		staleDays = 14
	}
	var commonDir string
	if repoDir != "" {
		if layout, err := repo.Discover(repoDir); err == nil {
			commonDir = layout.CommonGitDir
		}
	}
	cutoff := time.Now().Add(-time.Duration(staleDays) * 24 * time.Hour).UnixMilli()
	if dryRun {
		reaped := e.countReapableSessions()
		stats, err := e.store.GCPreview(commonDir, cutoff)
		return stats, reaped, err
	}
	reaped := e.ReapExpired()
	stats, err := e.store.GC(commonDir, cutoff)
	return stats, reaped, err
}

// StorePath returns the SQLite database path.
func (e *Engine) StorePath() string { return e.store.Path() }

// CheckpointWAL performs a periodic passive WAL checkpoint without holding the engine mutex.
func (e *Engine) CheckpointWAL() {
	_ = e.store.CheckpointPassive()
}

// --- Internal locked helpers ---

func (e *Engine) repoStatusMemoryLocked(layout *repo.Layout, now int64) RepoStatus {
	mode := "main"
	if r, ok := e.repos[layout.CommonGitDir]; ok && r.WorkflowMode != "" {
		mode = r.WorkflowMode
	}

	var sessions []store.SessionRecord
	sessionHosts := make(map[string]moduleapi.HostContext)
	sessionActivity := make(map[string]moduleapi.SessionActivity)
	annotations := make(map[string][]moduleapi.SessionAnnotation)
	for _, s := range e.sessionsByRepo[layout.CommonGitDir] {
		if s.Status == "active" {
			sessions = append(sessions, cloneSessionRecord(s))
			if hc := e.sessionHosts[s.ID]; hc != nil {
				sessionHosts[s.ID] = *hc
			}
			if act, ok := e.sessionActivity[s.ID]; ok {
				sessionActivity[s.ID] = act
			}
			if anns := e.sessionAnn[s.ID]; len(anns) > 0 {
				list := make([]moduleapi.SessionAnnotation, 0, len(anns))
				for _, a := range anns {
					list = append(list, a)
				}
				annotations[s.ID] = list
			}
		}
	}
	slices.SortFunc(sessions, func(a, b store.SessionRecord) int { return cmp.Compare(b.LastSeenAt, a.LastSeenAt) })

	var locks []store.LockRecord
	for _, l := range e.locksByRepo[layout.CommonGitDir] {
		if l.ExpiresAt > now {
			locks = append(locks, *l)
		}
	}
	slices.SortFunc(locks, func(a, b store.LockRecord) int { return cmp.Compare(a.Pattern, b.Pattern) })

	var tasks []store.TaskRecord
	for _, t := range e.tasksByRepo[layout.CommonGitDir] {
		tasks = append(tasks, cloneTaskRecord(t))
	}
	slices.SortFunc(tasks, func(a, b store.TaskRecord) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })

	var mutexes []MutexLease
	for _, m := range e.mutexes {
		if m.RepoCommonDir == layout.CommonGitDir && m.ExpiresAt > now {
			mutexes = append(mutexes, mutexSnapshot(m, now))
		}
	}
	var ports []PortLease
	for _, p := range e.ports {
		if p.RepoCommonDir == layout.CommonGitDir && p.ExpiresAt > now {
			ports = append(ports, *p)
		}
	}

	if sessions == nil {
		sessions = []store.SessionRecord{}
	}
	if locks == nil {
		locks = []store.LockRecord{}
	}
	if tasks == nil {
		tasks = []store.TaskRecord{}
	}

	if len(sessionHosts) == 0 {
		sessionHosts = nil
	}
	if len(sessionActivity) == 0 {
		sessionActivity = nil
	}
	if len(annotations) == 0 {
		annotations = nil
	}

	return RepoStatus{
		CheckoutRoot:    layout.CheckoutRoot,
		CommonGitDir:    layout.CommonGitDir,
		RepoID:          layout.RepoID,
		WorkflowMode:    mode,
		Sessions:        sessions,
		SessionHosts:    sessionHosts,
		SessionActivity: sessionActivity,
		Annotations:     annotations,
		Locks:           locks,
		Tasks:           tasks,
		Handoffs:        []store.HandoffRecord{},
		Mutexes:         mutexes,
		Ports:           ports,
		ObservedAt:      now,
	}
}

// hydrateRepoStatuses fills HEAD metadata and batched SQLite records outside e.mu.
func (e *Engine) hydrateRepoStatuses(layouts []*repo.Layout, statuses []RepoStatus) {
	if len(layouts) == 0 {
		return
	}
	commonDirs := make([]string, len(layouts))
	for i, l := range layouts {
		commonDirs[i] = l.CommonGitDir
		headSHA, branch, _ := repo.ReadHead(l)
		statuses[i].HeadSHA = headSHA
		statuses[i].Branch = branch
	}
	handoffsByRepo, _ := e.store.ListHandoffsBatch(commonDirs, 20)
	worktreesByRepo, _ := e.store.LoadWorktreesBatch(commonDirs)
	integrationsByRepo, _ := e.store.ListIntegrationsBatch(commonDirs, 10)
	for i, common := range commonDirs {
		if hs := handoffsByRepo[common]; hs != nil {
			statuses[i].Handoffs = hs
		} else {
			statuses[i].Handoffs = []store.HandoffRecord{}
		}
		statuses[i].Worktrees = worktreesByRepo[common]
		statuses[i].Integrations = integrationsByRepo[common]
	}
}

func (e *Engine) resolveOrCreateSessionLocked(layout *repo.Layout, rawID, client string, pid int) *store.SessionRecord {
	if rawID != "" {
		if s, ok := e.sessions[rawID]; ok {
			s.LastSeenAt = time.Now().UnixMilli()
			s.LeaseExpiresAt = s.LastSeenAt + DefaultLeaseTTL.Milliseconds()
			_ = e.store.UpsertSession(cloneSessionRecord(s))
			e.sessionPersisted[s.ID] = s.LastSeenAt
			return s
		}
	}
	if client == "" {
		client = "mcp"
	}
	keySeed := rawID
	if keySeed == "" {
		keySeed = shortID("sess")
	}
	key, eph := BuildSessionKey(client, keySeed, "")
	worktree := ""
	if layout.IsLinkedWorktree {
		worktree = layout.CheckoutRoot
	}
	s, _, needsPersist := e.upsertSessionLocked(layout, client, key, pid, eph, worktree)
	if needsPersist {
		_ = e.store.UpsertSession(cloneSessionRecord(s))
		e.sessionPersisted[s.ID] = s.LastSeenAt
	}
	return s
}

// linkedSessionLocked returns the other half of an agent that has both a hook session and an MCP
// session, or "". They share a host process. A host running several agents (a desktop app) is
// ambiguous, so nothing is linked there.
func (e *Engine) linkedSessionLocked(sessionID string) string {
	self, ok := e.sessions[sessionID]
	if !ok || self.PID <= 0 || self.Ephemeral {
		return ""
	}
	var mcp, hooks []string
	for id, s := range e.sessionsByRepo[self.RepoCommonDir] {
		if s.PID != self.PID || s.PIDStart != self.PIDStart || s.Ephemeral || s.Status != "active" {
			continue
		}
		if s.Client == "mcp" {
			mcp = append(mcp, id)
		} else {
			hooks = append(hooks, id)
		}
	}
	if len(mcp) != 1 || len(hooks) != 1 {
		return ""
	}
	if self.Client == "mcp" {
		return hooks[0]
	}
	return mcp[0]
}

// hasPeerInCheckoutLocked reports whether another active session (excluding self and its linked MCP/hook half)
// shares checkoutRoot (used so two sessions sharing a linked worktree still get shared-checkout Bash protection).
func (e *Engine) hasPeerInCheckoutLocked(repoCommonDir, checkoutRoot, selfID, linkedID string) bool {
	for id, s := range e.sessionsByRepo[repoCommonDir] {
		if id == selfID || (linkedID != "" && id == linkedID) || s.Status != "active" {
			continue
		}
		if s.WorktreePath == checkoutRoot {
			return true
		}
	}
	return false
}

// foldsCaseLocked reports whether the repository is on a filesystem where src/a.go and SRC/A.go
// are one file, as macOS disks are by default.
func (e *Engine) foldsCaseLocked(repoCommonDir string) bool {
	if fold, ok := e.caseFolds[repoCommonDir]; ok {
		return fold
	}
	base := filepath.Base(repoCommonDir)
	other := strings.ToUpper(base)
	if other == base {
		other = strings.ToLower(base)
	}
	a, errA := os.Stat(repoCommonDir)
	b, errB := os.Stat(filepath.Join(filepath.Dir(repoCommonDir), other))
	fold := other != base && errA == nil && errB == nil && os.SameFile(a, b)
	e.caseFolds[repoCommonDir] = fold
	return fold
}

// claimPatterns turns what a caller asked to claim into repo-relative patterns. Absolute paths lose
// their root and directories cover their contents; otherwise such a claim would protect nothing.
func claimPatterns(layout *repo.Layout, raws []string) ([]string, error) {
	out := make([]string, 0, len(raws))
	for _, raw := range raws {
		p, err := claimPattern(layout.CheckoutRoot, strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func claimPattern(root, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if err := glob.Validate(raw); err != nil {
		return "", err
	}
	if file, sym, ok := glob.ParseSymbol(raw); ok {
		if strings.HasPrefix(raw, glob.SymbolPrefix+"/") {
			file = "/" + file
		}
		rel, err := repo.NormalizeRelPath(root, file)
		if err != nil {
			return "", err
		}
		return glob.SymbolPrefix + rel + "#" + sym, nil
	}
	if glob.IsSymbol(raw) {
		return glob.Normalize(raw), nil
	}
	literal := strings.HasPrefix(raw, glob.LiteralPrefix)
	path := strings.TrimPrefix(raw, glob.LiteralPrefix)

	// Split off the glob part; only the fixed directories before it can be resolved on disk.
	segs := strings.Split(path, "/")
	fixed := len(segs)
	for i, s := range segs {
		if !literal && !glob.IsLiteral(s) {
			fixed = i
			break
		}
	}
	rest := strings.Join(segs[fixed:], "/")
	base := strings.Join(segs[:fixed], "/")
	if base == "" && filepath.IsAbs(path) {
		base = "/"
	}
	rel := ""
	if base != "" && filepath.Clean(base) != "." {
		r, err := repo.NormalizeRelPath(root, base)
		if err != nil {
			// The root itself is not a file, but it is a fine directory to claim.
			abs, evalErr := filepath.EvalSymlinks(base)
			if evalErr != nil || abs != root {
				return "", err
			}
		}
		rel = r
	}
	if rest != "" {
		if rel == "" {
			return glob.Normalize(rest), nil
		}
		return glob.Normalize(rel + "/" + rest), nil
	}
	if rel == "" {
		return "**", nil
	}
	if fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); (err == nil && fi.IsDir()) || strings.HasSuffix(raw, "/") {
		return rel + "/**", nil
	}
	return glob.Literal(rel), nil
}

func (e *Engine) countRepoPeersWithLinkedLocked(repoCommonDir, excludeSessionID, linked string) int {
	n := 0
	for id, s := range e.sessionsByRepo[repoCommonDir] {
		if id != excludeSessionID && id != linked && s.Status == "active" {
			n++
		}
	}
	return n
}

func (e *Engine) findConflictingLockLocked(repoCommonDir, callerSessionID, pattern string) *store.LockRecord {
	return e.findConflictingLockWithLinkedLocked(repoCommonDir, callerSessionID, e.linkedSessionLocked(callerSessionID), pattern)
}

func (e *Engine) findConflictingLockWithLinkedLocked(repoCommonDir, callerSessionID, linked, pattern string) *store.LockRecord {
	now := time.Now().UnixMilli()
	fold := e.foldsCaseLocked(repoCommonDir)
	if fold {
		pattern = glob.FoldCase(pattern)
	}
	for _, l := range e.locksByRepo[repoCommonDir] {
		if l.OwnerSessionID == callerSessionID || l.ExpiresAt <= now {
			continue
		}
		if linked != "" && l.OwnerSessionID == linked {
			continue
		}
		held := l.Pattern
		if fold {
			held = glob.FoldCase(held)
		}
		if glob.Overlaps(pattern, held) {
			return l
		}
	}
	return nil
}

func (e *Engine) ensureFileLockInMemLocked(layout *repo.Layout, sess *store.SessionRecord, pattern, reason string) (changed bool, toUpsert *store.LockRecord, newLockType string) {
	now := time.Now().UnixMilli()
	norm := glob.Normalize(pattern)
	ttl := DefaultLeaseTTL
	if sess.Ephemeral {
		ttl = EphemeralLeaseTTL
	}
	for _, l := range e.locksByRepo[layout.CommonGitDir] {
		if l.OwnerSessionID == sess.ID && l.Pattern == norm {
			if l.ExpiresAt > now+LockRenewWindow.Milliseconds() {
				return false, nil, "" // Already held with fresh lease: skip redundant DB write!
			}
			l.ExpiresAt = now + ttl.Milliseconds()
			cp := *l
			return true, &cp, ""
		}
	}
	lockType := "file"
	if glob.IsSymbol(norm) {
		lockType = "symbol"
	} else if !glob.IsLiteral(norm) {
		lockType = "glob"
	}
	l := &store.LockRecord{
		ID:             shortID("lk"),
		RepoCommonDir:  layout.CommonGitDir,
		OwnerSessionID: sess.ID,
		Pattern:        norm,
		LockType:       lockType,
		Reason:         reason,
		AcquiredAt:     now,
		ExpiresAt:      now + ttl.Milliseconds(),
	}
	e.putLockLocked(l)
	cp := *l
	return true, &cp, lockType
}

func (e *Engine) ensureFileLockLocked(layout *repo.Layout, sess *store.SessionRecord, pattern, reason string) bool {
	changed, toUpsert, newLockType := e.ensureFileLockInMemLocked(layout, sess, pattern, reason)
	if toUpsert != nil {
		_ = e.store.UpsertLock(*toUpsert)
		if newLockType != "" {
			_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sess.ID, "lock_acquired", map[string]any{
				"pattern":  toUpsert.Pattern,
				"lockType": newLockType,
			})
		}
	}
	return changed
}

func (e *Engine) activeTaskForSessionLocked(repoCommonDir, sessionID string) *store.TaskRecord {
	for _, t := range e.tasksByRepo[repoCommonDir] {
		if t.OwnerSessionID == sessionID && t.Status == "active" {
			return t
		}
	}
	return nil
}

// findHookSessionLocked returns the live session a hook call belongs to, or nil. Under `kith run`
// and MCP the hook carries a Kith session ID instead of the client's own conversation ID.
func (e *Engine) findHookSessionLocked(layout *repo.Layout, rawID, scope, key string) *store.SessionRecord {
	if strings.TrimSpace(scope) == "" {
		if s, ok := e.sessions[strings.TrimSpace(rawID)]; ok && s.RepoCommonDir == layout.CommonGitDir && s.Status == "active" {
			return s
		}
	}
	return e.sessions[e.sessionKeys[sessionCompositeKey(layout.CommonGitDir, key)]]
}

// hookSessionLocked joins the session a hook call belongs to, creating it on first contact.
func (e *Engine) hookSessionLocked(layout *repo.Layout, client, rawID, scope, key string, pid int, ephemeral bool, worktree string) (*store.SessionRecord, bool, bool) {
	s := e.findHookSessionLocked(layout, rawID, scope, key)
	if s == nil || s.SessionKey == key {
		return e.upsertSessionLocked(layout, client, key, pid, ephemeral, worktree)
	}
	// The session already has an owner process; only refresh what the hook can observe.
	now := time.Now().UnixMilli()
	metaChanged := false
	s.LastSeenAt = now
	s.LeaseExpiresAt = now + DefaultLeaseTTL.Milliseconds()
	headSHA, branch, _ := repo.ReadHead(layout)
	if branch != "" && branch != s.Branch {
		s.Branch = branch
		metaChanged = true
	}
	if worktree != "" && worktree != s.WorktreePath {
		s.WorktreePath = worktree
		metaChanged = true
	}
	if s.LastSeenHead == "" && headSHA != "" {
		s.LastSeenHead = headSHA
		metaChanged = true
	}
	dirty := metaChanged || now-e.sessionPersisted[s.ID] >= SessionPersistInterval.Milliseconds()
	return s, false, dirty
}

// headMove is what Git reported about HEAD since a session last looked.
type headMove struct {
	from, to string
	files    []string
}

// scanHeadMove asks Git what changed since the session last looked. It must run without e.mu held:
// one slow `git diff` under that lock would stall every other session's hooks.
func (e *Engine) scanHeadMove(layout *repo.Layout, rawID, scope, key string) *headMove {
	to, _, ok := repo.ReadHead(layout)
	if !ok || to == "" {
		return nil
	}
	e.mu.RLock()
	from := ""
	if s := e.findHookSessionLocked(layout, rawID, scope, key); s != nil {
		from = s.LastSeenHead
	}
	e.mu.RUnlock()
	if from == "" || from == to {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), headDiffTimeout)
	defer cancel()
	files, err := gitops.ChangedFilesBetweenContext(ctx, layout.CheckoutRoot, from, to, 20)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil // LastSeenHead stays put, so the next hook asks again.
	}
	return &headMove{from: from, to: to, files: files}
}

func (e *Engine) consumeHeadDriftLocked(move *headMove, sess *store.SessionRecord, targetFile string) (notice string, headUpdated bool) {
	// Another hook for this session may have handled the move while Git was running.
	if move == nil || sess.LastSeenHead != move.from {
		return "", false
	}
	headSHA, changed := move.to, move.files
	sess.LastSeenHead = headSHA
	if len(changed) == 0 {
		return "", true
	}
	// Highlight overlap with the file being edited or files this session recently touched.
	relevant := make([]string, 0, 5)
	recentSet := make(map[string]bool, len(sess.RecentFiles)+1)
	for _, f := range sess.RecentFiles {
		recentSet[f] = true
	}
	if targetFile != "" {
		recentSet[targetFile] = true
	}
	for _, f := range changed {
		if recentSet[f] {
			relevant = append(relevant, f)
		}
	}
	if len(relevant) == 0 {
		return "", true
	}
	if len(relevant) > 5 {
		relevant = relevant[:5]
	}
	short := headSHA
	if len(short) > 7 {
		short = short[:7]
	}
	return fmt.Sprintf("[kith] HEAD moved (%s): %s changed since your last turn; re-read before editing.", short, strings.Join(relevant, ", ")), true
}

func recordFileTouch(sess *store.SessionRecord, relFile string) bool {
	changed := false
	if !containsString(sess.TouchedFiles, relFile) {
		sess.TouchedFiles = appendCapped(sess.TouchedFiles, relFile, MaxTouchedFiles)
		changed = true
	}
	if len(sess.RecentFiles) == 0 || sess.RecentFiles[len(sess.RecentFiles)-1] != relFile {
		sess.RecentFiles = moveToEndCapped(sess.RecentFiles, relFile, MaxRecentFiles)
		changed = true
	}
	return changed
}

func containsString(list []string, target string) bool {
	return slices.Contains(list, target)
}

func appendCapped(list []string, item string, max int) []string {
	list = append(list, item)
	if len(list) > max {
		list = list[len(list)-max:]
	}
	return list
}

func moveToEndCapped(list []string, item string, max int) []string {
	out := make([]string, 0, len(list)+1)
	for _, v := range list {
		if v != item {
			out = append(out, v)
		}
	}
	out = append(out, item)
	if len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

func (e *Engine) gitignoreMtime(repoRoot string, now int64) int64 {
	e.ignoreMu.RLock()
	if ent, ok := e.giMtimeCache[repoRoot]; ok && now-ent.checkedAt < giMtimeCacheTTL.Milliseconds() {
		e.ignoreMu.RUnlock()
		return ent.mtime
	}
	e.ignoreMu.RUnlock()

	var mtime int64
	if fi, err := os.Stat(filepath.Join(repoRoot, ".gitignore")); err == nil {
		mtime = fi.ModTime().UnixNano()
	}
	e.ignoreMu.Lock()
	e.giMtimeCache[repoRoot] = giMtimeEntry{mtime: mtime, checkedAt: now}
	e.ignoreMu.Unlock()
	return mtime
}

func (e *Engine) isIgnoredCached(repoRoot, relPath string) bool {
	now := time.Now().UnixMilli()
	giMtime := e.gitignoreMtime(repoRoot, now)
	key := repoRoot + "\x00" + relPath

	e.ignoreMu.RLock()
	ent, ok := e.ignoreCache[key]
	if ok && ent.expiresAt > now && ent.giMtime == giMtime {
		e.ignoreMu.RUnlock()
		return ent.ignored
	}
	prevEnt, prevOK := e.ignorePrev[key]
	e.ignoreMu.RUnlock()
	if prevOK && prevEnt.expiresAt > now && prevEnt.giMtime == giMtime {
		// Promote warm entry from previous generation without spawning git.
		e.ignoreMu.Lock()
		e.ignoreCache[key] = prevEnt
		e.ignoreMu.Unlock()
		return prevEnt.ignored
	}

	ignored := repo.IsIgnored(repoRoot, relPath)
	e.ignoreMu.Lock()
	if len(e.ignoreCache) >= ignoreCacheCap {
		// Rotate two generations instead of wiping every cached entry at once.
		e.ignorePrev = e.ignoreCache
		e.ignoreCache = make(map[string]ignoreEntry, ignoreCacheCap/2)
	}
	e.ignoreCache[key] = ignoreEntry{
		ignored:   ignored,
		expiresAt: now + int64((5*time.Minute)/time.Millisecond),
		giMtime:   giMtime,
	}
	e.ignoreMu.Unlock()
	return ignored
}

func formatLockConflict(file string, lock *store.LockRecord, owner *store.SessionRecord, task *store.TaskRecord) string {
	who := lock.OwnerSessionID
	ownerID := lock.OwnerSessionID
	if owner != nil {
		ownerID = owner.ID
		if owner.Branch != "" {
			who = fmt.Sprintf("%s (%s, branch %s)", owner.ID, owner.Client, owner.Branch)
		} else {
			who = fmt.Sprintf("%s (%s)", owner.ID, owner.Client)
		}
	}
	extra := ""
	if task != nil && task.Title != "" {
		extra = fmt.Sprintf(" working on %q", task.Title)
	} else if lock.Reason != "" {
		extra = fmt.Sprintf(" (%s)", lock.Reason)
	}
	displayPat := strings.TrimPrefix(lock.Pattern, glob.LiteralPrefix)
	return fmt.Sprintf("[KITH LOCK GUARD] Write to %q conflicts with %s%s (claim: %s). Edit an uncontested file, inspect peers with `kith brief`, or clear a stale session with `kith session clear %s`.", file, who, extra, displayPat, ownerID)
}
