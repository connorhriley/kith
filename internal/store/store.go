package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const (
	MaxRetainedEventsPerRepo = 10_000
	EventPruneInterval       = 250
)

// RepoRecord stores per-repository metadata.
type RepoRecord struct {
	CommonGitDir string `json:"commonGitDir"`
	RepoID       string `json:"repoId"`
	CheckoutRoot string `json:"checkoutRoot"`
	WorkflowMode string `json:"workflowMode"`
	UpdatedAt    int64  `json:"updatedAt"`
}

// SessionRecord stores a unified agent or hook session.
type SessionRecord struct {
	ID             string   `json:"id"`
	RepoCommonDir  string   `json:"repoCommonDir"`
	SessionKey     string   `json:"sessionKey"`
	Client         string   `json:"client"`
	PID            int      `json:"pid"`
	PIDStart       string   `json:"pidStart"`
	WorktreePath   string   `json:"worktreePath,omitempty"`
	Branch         string   `json:"branch,omitempty"`
	Status         string   `json:"status"`
	Ephemeral      bool     `json:"ephemeral,omitempty"`
	TouchedFiles   []string `json:"touchedFiles,omitempty"`
	RecentFiles    []string `json:"recentFiles,omitempty"`
	LastSeenHead   string   `json:"lastSeenHead,omitempty"`
	CreatedAt      int64    `json:"createdAt"`
	LastSeenAt     int64    `json:"lastSeenAt"`
	LeaseExpiresAt int64    `json:"leaseExpiresAt"`

	// Rev orders copies of a session taken from memory. Copies are written after the engine lets go of its
	// lock, so a later one can arrive first. Zero means unordered.
	Rev uint64 `json:"-"`
}

// LockRecord stores an active file, glob, or symbol claim.
type LockRecord struct {
	ID             string `json:"id"`
	RepoCommonDir  string `json:"repoCommonDir"`
	OwnerSessionID string `json:"ownerSessionId"`
	Pattern        string `json:"pattern"`
	LockType       string `json:"lockType"`
	Reason         string `json:"reason,omitempty"`
	AcquiredAt     int64  `json:"acquiredAt"`
	ExpiresAt      int64  `json:"expiresAt"`
}

// TaskRecord stores a declared unit of work.
type TaskRecord struct {
	ID             string   `json:"id"`
	RepoCommonDir  string   `json:"repoCommonDir"`
	Title          string   `json:"title"`
	IntentSummary  string   `json:"intentSummary,omitempty"`
	Status         string   `json:"status"`
	OwnerSessionID string   `json:"ownerSessionId,omitempty"`
	ScopeGlobs     []string `json:"scopeGlobs,omitempty"`
	CreatedAt      int64    `json:"createdAt"`
	UpdatedAt      int64    `json:"updatedAt"`
}

// HandoffRecord stores a structured note passed to the next agent.
type HandoffRecord struct {
	ID            string         `json:"id"`
	RepoCommonDir string         `json:"repoCommonDir"`
	SessionID     string         `json:"sessionId"`
	TaskID        string         `json:"taskId,omitempty"`
	Kind          string         `json:"kind"`
	Summary       string         `json:"summary"`
	Details       map[string]any `json:"details,omitempty"`
	Files         []string       `json:"files,omitempty"`
	Branch        string         `json:"branch,omitempty"`
	CreatedAt     int64          `json:"createdAt"`
}

// EventRecord stores an append-only event log entry with cloud/sync cursor identity.
type EventRecord struct {
	ID            int64          `json:"id"`
	RepoCommonDir string         `json:"repoCommonDir"`
	RepoID        string         `json:"repoId"`
	MachineID     string         `json:"machineId"`
	SessionID     string         `json:"sessionId,omitempty"`
	EventType     string         `json:"eventType"`
	Payload       map[string]any `json:"payload"`
	Timestamp     int64          `json:"timestamp"`
}

// WorktreeRecord tracks Kith-created and adopted linked worktrees.
type WorktreeRecord struct {
	Path          string `json:"path"`
	RepoCommonDir string `json:"repoCommonDir"`
	SessionID     string `json:"sessionId,omitempty"`
	Branch        string `json:"branch,omitempty"`
	Provenance    string `json:"provenance"` // created | adopted
	BaseSHA       string `json:"baseSha,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
}

// IntegrationRecord stores a verified merge queue entry and its outcome.
type IntegrationRecord struct {
	ID            string   `json:"id"`
	RepoCommonDir string   `json:"repoCommonDir"`
	SessionID     string   `json:"sessionId,omitempty"`
	SourceBranch  string   `json:"sourceBranch"`
	TargetBranch  string   `json:"targetBranch"`
	Status        string   `json:"status"` // queued | verifying | merged | failed
	VerifyCmd     string   `json:"verifyCmd,omitempty"`
	ResultCommit  string   `json:"resultCommit,omitempty"`
	ChangedFiles  []string `json:"changedFiles,omitempty"`
	Diagnostics   string   `json:"diagnostics,omitempty"`
	CreatedAt     int64    `json:"createdAt"`
	UpdatedAt     int64    `json:"updatedAt"`
}

// Store is the single-writer durable SQLite store owned exclusively by kithd.
type Store struct {
	db         *sql.DB
	path       string
	machineID  string
	eventCount atomic.Int64

	sessionMu  sync.Mutex
	sessionRev map[string]uint64 // newest Rev written, by repository and session key
}

// Open opens or initializes the single machine-local SQLite state store.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single-writer daemon: keep one pooled connection so WAL writes never contend internally.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA auto_vacuum = INCREMENTAL",
		"PRAGMA journal_mode = WAL",
		"PRAGMA journal_size_limit = 2097152",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA temp_store = MEMORY",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	s := &Store{db: db, path: dbPath}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	mid, err := s.ensureMachineID()
	if err != nil {
		db.Close()
		return nil, err
	}
	s.machineID = mid
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec("PRAGMA incremental_vacuum(64)")
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return s.db.Close()
}

func (s *Store) MachineID() string { return s.machineID }
func (s *Store) Path() string      { return s.path }

func (s *Store) migrate() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS repos (
	common_git_dir TEXT PRIMARY KEY,
	repo_id TEXT NOT NULL,
	checkout_root TEXT NOT NULL,
	workflow_mode TEXT NOT NULL DEFAULT 'main',
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	session_key TEXT NOT NULL,
	client TEXT NOT NULL,
	pid INTEGER NOT NULL,
	pid_start TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	ephemeral INTEGER NOT NULL DEFAULT 0,
	touched_files_json TEXT NOT NULL DEFAULT '[]',
	recent_files_json TEXT NOT NULL DEFAULT '[]',
	last_seen_head TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	lease_expires_at INTEGER NOT NULL,
	UNIQUE(repo_common_dir, session_key)
);
CREATE INDEX IF NOT EXISTS idx_sessions_repo_status ON sessions(repo_common_dir, status);
CREATE TABLE IF NOT EXISTS locks (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	owner_session_id TEXT NOT NULL,
	pattern TEXT NOT NULL,
	lock_type TEXT NOT NULL DEFAULT 'file',
	reason TEXT NOT NULL DEFAULT '',
	acquired_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_locks_repo ON locks(repo_common_dir);
CREATE INDEX IF NOT EXISTS idx_locks_owner ON locks(owner_session_id);
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	title TEXT NOT NULL,
	intent_summary TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	owner_session_id TEXT NOT NULL DEFAULT '',
	scope_globs_json TEXT NOT NULL DEFAULT '[]',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tasks_repo_status ON tasks(repo_common_dir, status);
CREATE TABLE IF NOT EXISTS handoffs (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	session_id TEXT NOT NULL,
	task_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	summary TEXT NOT NULL,
	details_json TEXT NOT NULL DEFAULT '{}',
	files_json TEXT NOT NULL DEFAULT '[]',
	branch TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_handoffs_repo_created ON handoffs(repo_common_dir, created_at DESC);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo_common_dir TEXT NOT NULL,
	repo_id TEXT NOT NULL,
	machine_id TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT '',
	event_type TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	timestamp INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_repo_id ON events(repo_common_dir, id);
CREATE TABLE IF NOT EXISTS worktrees (
	path TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	provenance TEXT NOT NULL,
	base_sha TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_worktrees_repo ON worktrees(repo_common_dir);
CREATE TABLE IF NOT EXISTS integrations (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT '',
	source_branch TEXT NOT NULL,
	target_branch TEXT NOT NULL,
	status TEXT NOT NULL,
	verify_cmd TEXT NOT NULL DEFAULT '',
	result_commit TEXT NOT NULL DEFAULT '',
	changed_files_json TEXT NOT NULL DEFAULT '[]',
	diagnostics TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_integrations_repo ON integrations(repo_common_dir, updated_at DESC);
INSERT OR REPLACE INTO meta(key, value) VALUES ('schema_version', '1');
`
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	return nil
}

func (s *Store) ensureMachineID() (string, error) {
	var existing string
	err := s.db.QueryRow("SELECT value FROM meta WHERE key = 'machine_id'").Scan(&existing)
	if err == nil && existing != "" {
		return existing, nil
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	mid := "m_" + hex.EncodeToString(b[:])
	if _, err := s.db.Exec("INSERT OR REPLACE INTO meta(key, value) VALUES ('machine_id', ?)", mid); err != nil {
		return "", err
	}
	return mid, nil
}

func (s *Store) UpsertRepo(r RepoRecord) error {
	_, err := s.db.Exec(`
INSERT INTO repos(common_git_dir, repo_id, checkout_root, workflow_mode, updated_at)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(common_git_dir) DO UPDATE SET
	repo_id = excluded.repo_id,
	checkout_root = excluded.checkout_root,
	workflow_mode = COALESCE(NULLIF(excluded.workflow_mode, ''), repos.workflow_mode),
	updated_at = excluded.updated_at
`, r.CommonGitDir, r.RepoID, r.CheckoutRoot, r.WorkflowMode, r.UpdatedAt)
	return err
}

func (s *Store) LoadRepos() ([]RepoRecord, error) {
	rows, err := s.db.Query(`SELECT common_git_dir, repo_id, checkout_root, workflow_mode, updated_at FROM repos`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RepoRecord
	for rows.Next() {
		var r RepoRecord
		if err := rows.Scan(&r.CommonGitDir, &r.RepoID, &r.CheckoutRoot, &r.WorkflowMode, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertSession saves a session, unless a newer copy of it was saved already.
func (s *Store) UpsertSession(sess SessionRecord) error {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if sess.Rev > 0 {
		key := sess.RepoCommonDir + "\x00" + sess.SessionKey
		if sess.Rev < s.sessionRev[key] {
			return nil
		}
		if s.sessionRev == nil {
			s.sessionRev = make(map[string]uint64)
		}
		s.sessionRev[key] = sess.Rev
	}
	touched, _ := json.Marshal(nonNilSlice(sess.TouchedFiles))
	recent, _ := json.Marshal(nonNilSlice(sess.RecentFiles))
	eph := 0
	if sess.Ephemeral {
		eph = 1
	}
	// Clear any retired row sharing the same (repo_common_dir, session_key) with a different ID
	// so re-joining with a fresh ID never trips the UNIQUE(repo_common_dir, session_key) constraint.
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE repo_common_dir = ? AND session_key = ? AND id != ?`,
		sess.RepoCommonDir, sess.SessionKey, sess.ID)
	_, err := s.db.Exec(`
INSERT INTO sessions(
	id, repo_common_dir, session_key, client, pid, pid_start, worktree_path, branch,
	status, ephemeral, touched_files_json, recent_files_json, last_seen_head,
	created_at, last_seen_at, lease_expires_at
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	client = excluded.client,
	pid = excluded.pid,
	pid_start = excluded.pid_start,
	worktree_path = excluded.worktree_path,
	branch = excluded.branch,
	status = excluded.status,
	ephemeral = excluded.ephemeral,
	touched_files_json = excluded.touched_files_json,
	recent_files_json = excluded.recent_files_json,
	last_seen_head = excluded.last_seen_head,
	last_seen_at = excluded.last_seen_at,
	lease_expires_at = excluded.lease_expires_at
`, sess.ID, sess.RepoCommonDir, sess.SessionKey, sess.Client, sess.PID, sess.PIDStart,
		sess.WorktreePath, sess.Branch, sess.Status, eph, string(touched), string(recent),
		sess.LastSeenHead, sess.CreatedAt, sess.LastSeenAt, sess.LeaseExpiresAt)
	return err
}

func (s *Store) LoadActiveSessions() ([]SessionRecord, error) {
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, session_key, client, pid, pid_start, worktree_path, branch,
       status, ephemeral, touched_files_json, recent_files_json, last_seen_head,
       created_at, last_seen_at, lease_expires_at
FROM sessions WHERE status = 'active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRecord
	for rows.Next() {
		var r SessionRecord
		var eph int
		var touchedJSON, recentJSON string
		if err := rows.Scan(
			&r.ID, &r.RepoCommonDir, &r.SessionKey, &r.Client, &r.PID, &r.PIDStart,
			&r.WorktreePath, &r.Branch, &r.Status, &eph, &touchedJSON, &recentJSON,
			&r.LastSeenHead, &r.CreatedAt, &r.LastSeenAt, &r.LeaseExpiresAt,
		); err != nil {
			return nil, err
		}
		r.Ephemeral = eph != 0
		_ = json.Unmarshal([]byte(touchedJSON), &r.TouchedFiles)
		_ = json.Unmarshal([]byte(recentJSON), &r.RecentFiles)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpsertLock(l LockRecord) error {
	_, err := s.db.Exec(`
INSERT INTO locks(id, repo_common_dir, owner_session_id, pattern, lock_type, reason, acquired_at, expires_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	reason = excluded.reason,
	acquired_at = excluded.acquired_at,
	expires_at = excluded.expires_at
`, l.ID, l.RepoCommonDir, l.OwnerSessionID, l.Pattern, l.LockType, l.Reason, l.AcquiredAt, l.ExpiresAt)
	return err
}

func (s *Store) DeleteLock(id string) error {
	_, err := s.db.Exec(`DELETE FROM locks WHERE id = ?`, id)
	return err
}

func (s *Store) DeleteLocksForSession(sessionID string) error {
	_, err := s.db.Exec(`DELETE FROM locks WHERE owner_session_id = ?`, sessionID)
	return err
}

func (s *Store) LoadActiveLocks(nowMs int64) ([]LockRecord, error) {
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, owner_session_id, pattern, lock_type, reason, acquired_at, expires_at
FROM locks WHERE expires_at > ?`, nowMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LockRecord
	for rows.Next() {
		var l LockRecord
		if err := rows.Scan(&l.ID, &l.RepoCommonDir, &l.OwnerSessionID, &l.Pattern, &l.LockType, &l.Reason, &l.AcquiredAt, &l.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) UpsertTask(t TaskRecord) error {
	globs, _ := json.Marshal(nonNilSlice(t.ScopeGlobs))
	_, err := s.db.Exec(`
INSERT INTO tasks(id, repo_common_dir, title, intent_summary, status, owner_session_id, scope_globs_json, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	title = excluded.title,
	intent_summary = excluded.intent_summary,
	status = excluded.status,
	owner_session_id = excluded.owner_session_id,
	scope_globs_json = excluded.scope_globs_json,
	updated_at = excluded.updated_at
`, t.ID, t.RepoCommonDir, t.Title, t.IntentSummary, t.Status, t.OwnerSessionID, string(globs), t.CreatedAt, t.UpdatedAt)
	return err
}

func (s *Store) LoadOpenTasks() ([]TaskRecord, error) {
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, title, intent_summary, status, owner_session_id, scope_globs_json, created_at, updated_at
FROM tasks WHERE status IN ('active', 'queued') ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskRecord
	for rows.Next() {
		var t TaskRecord
		var globsJSON string
		if err := rows.Scan(&t.ID, &t.RepoCommonDir, &t.Title, &t.IntentSummary, &t.Status, &t.OwnerSessionID, &globsJSON, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(globsJSON), &t.ScopeGlobs)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) InsertHandoff(h HandoffRecord) error {
	details, _ := json.Marshal(h.Details)
	if h.Details == nil {
		details = []byte("{}")
	}
	files, _ := json.Marshal(nonNilSlice(h.Files))
	_, err := s.db.Exec(`
INSERT INTO handoffs(id, repo_common_dir, session_id, task_id, kind, summary, details_json, files_json, branch, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, h.ID, h.RepoCommonDir, h.SessionID, h.TaskID, h.Kind, h.Summary, string(details), string(files), h.Branch, h.CreatedAt)
	return err
}

func (s *Store) ListHandoffs(repoCommonDir string, limit int) ([]HandoffRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, session_id, task_id, kind, summary, details_json, files_json, branch, created_at
FROM handoffs WHERE repo_common_dir = ? ORDER BY created_at DESC LIMIT ?`, repoCommonDir, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HandoffRecord
	for rows.Next() {
		var h HandoffRecord
		var detailsJSON, filesJSON string
		if err := rows.Scan(&h.ID, &h.RepoCommonDir, &h.SessionID, &h.TaskID, &h.Kind, &h.Summary, &detailsJSON, &filesJSON, &h.Branch, &h.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(detailsJSON), &h.Details)
		_ = json.Unmarshal([]byte(filesJSON), &h.Files)
		out = append(out, h)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func stringArgs(vals []string) []any {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return args
}

// ListHandoffsBatch loads up to limitPerRepo recent handoffs per repository in a single query.
func (s *Store) ListHandoffsBatch(repoCommonDirs []string, limitPerRepo int) (map[string][]HandoffRecord, error) {
	out := make(map[string][]HandoffRecord, len(repoCommonDirs))
	if len(repoCommonDirs) == 0 {
		return out, nil
	}
	if limitPerRepo <= 0 || limitPerRepo > 200 {
		limitPerRepo = 20
	}
	args := append(stringArgs(repoCommonDirs), limitPerRepo)
	q := fmt.Sprintf(`
SELECT id, repo_common_dir, session_id, task_id, kind, summary, details_json, files_json, branch, created_at
FROM (
	SELECT id, repo_common_dir, session_id, task_id, kind, summary, details_json, files_json, branch, created_at,
	       ROW_NUMBER() OVER (PARTITION BY repo_common_dir ORDER BY created_at DESC) AS rn
	FROM handoffs
	WHERE repo_common_dir IN (%s)
)
WHERE rn <= ?
ORDER BY repo_common_dir, created_at DESC`, placeholders(len(repoCommonDirs)))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h HandoffRecord
		var detailsJSON, filesJSON string
		if err := rows.Scan(&h.ID, &h.RepoCommonDir, &h.SessionID, &h.TaskID, &h.Kind, &h.Summary, &detailsJSON, &filesJSON, &h.Branch, &h.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(detailsJSON), &h.Details)
		_ = json.Unmarshal([]byte(filesJSON), &h.Files)
		out[h.RepoCommonDir] = append(out[h.RepoCommonDir], h)
	}
	return out, rows.Err()
}

// QueryRecentEventsBatch returns the newest limit events across repoCommonDirs in a single query.
func (s *Store) QueryRecentEventsBatch(repoCommonDirs []string, limit int) ([]EventRecord, error) {
	if len(repoCommonDirs) == 0 {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 16
	}
	args := append(stringArgs(repoCommonDirs), limit)
	q := fmt.Sprintf(`
SELECT id, repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp
FROM events
WHERE repo_common_dir IN (%s)
ORDER BY timestamp DESC, id DESC
LIMIT ?`, placeholders(len(repoCommonDirs)))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRecord
	for rows.Next() {
		var e EventRecord
		var payloadJSON string
		if err := rows.Scan(&e.ID, &e.RepoCommonDir, &e.RepoID, &e.MachineID, &e.SessionID, &e.EventType, &payloadJSON, &e.Timestamp); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(payloadJSON), &e.Payload)
		out = append(out, e)
	}
	return out, rows.Err()
}

// LoadWorktreesBatch loads worktree records for all requested repositories in a single query.
func (s *Store) LoadWorktreesBatch(repoCommonDirs []string) (map[string][]WorktreeRecord, error) {
	out := make(map[string][]WorktreeRecord, len(repoCommonDirs))
	if len(repoCommonDirs) == 0 {
		return out, nil
	}
	q := fmt.Sprintf(`
SELECT path, repo_common_dir, session_id, branch, provenance, base_sha, created_at
FROM worktrees
WHERE repo_common_dir IN (%s)
ORDER BY created_at DESC`, placeholders(len(repoCommonDirs)))
	rows, err := s.db.Query(q, stringArgs(repoCommonDirs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var w WorktreeRecord
		if err := rows.Scan(&w.Path, &w.RepoCommonDir, &w.SessionID, &w.Branch, &w.Provenance, &w.BaseSHA, &w.CreatedAt); err != nil {
			return nil, err
		}
		out[w.RepoCommonDir] = append(out[w.RepoCommonDir], w)
	}
	return out, rows.Err()
}

// ListIntegrationsBatch loads up to limitPerRepo recent integrations per repository in a single query.
func (s *Store) ListIntegrationsBatch(repoCommonDirs []string, limitPerRepo int) (map[string][]IntegrationRecord, error) {
	out := make(map[string][]IntegrationRecord, len(repoCommonDirs))
	if len(repoCommonDirs) == 0 {
		return out, nil
	}
	if limitPerRepo <= 0 || limitPerRepo > 100 {
		limitPerRepo = 10
	}
	args := append(stringArgs(repoCommonDirs), limitPerRepo)
	q := fmt.Sprintf(`
SELECT id, repo_common_dir, session_id, source_branch, target_branch, status, verify_cmd, result_commit, changed_files_json, diagnostics, created_at, updated_at
FROM (
	SELECT id, repo_common_dir, session_id, source_branch, target_branch, status, verify_cmd, result_commit, changed_files_json, diagnostics, created_at, updated_at,
	       ROW_NUMBER() OVER (PARTITION BY repo_common_dir ORDER BY updated_at DESC) AS rn
	FROM integrations
	WHERE repo_common_dir IN (%s)
)
WHERE rn <= ?
ORDER BY repo_common_dir, updated_at DESC`, placeholders(len(repoCommonDirs)))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r IntegrationRecord
		var filesJSON string
		if err := rows.Scan(&r.ID, &r.RepoCommonDir, &r.SessionID, &r.SourceBranch, &r.TargetBranch, &r.Status, &r.VerifyCmd, &r.ResultCommit, &filesJSON, &r.Diagnostics, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(filesJSON), &r.ChangedFiles)
		out[r.RepoCommonDir] = append(out[r.RepoCommonDir], r)
	}
	return out, rows.Err()
}

func (s *Store) AppendEvent(repoCommonDir, repoID, sessionID, eventType string, payload map[string]any) (int64, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte("{}")
	}
	if len(raw) > 16*1024 {
		raw = []byte(`{"truncated":true}`)
	}
	now := time.Now().UnixMilli()
	res, err := s.db.Exec(`
INSERT INTO events(repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp)
VALUES(?, ?, ?, ?, ?, ?, ?)`,
		repoCommonDir, repoID, s.machineID, sessionID, eventType, string(raw), now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if s.eventCount.Add(1)%EventPruneInterval == 0 {
		// Retain the newest MaxRetainedEventsPerRepo rows for this repo using a per-repo OFFSET cutoff
		// rather than MAX(id) - N, so busy repos never wipe a quiet repo's events.
		_, _ = s.db.Exec(`
DELETE FROM events WHERE repo_common_dir = ? AND id <= COALESCE((
	SELECT id FROM events WHERE repo_common_dir = ? ORDER BY id DESC LIMIT 1 OFFSET ?
), 0)`, repoCommonDir, repoCommonDir, MaxRetainedEventsPerRepo)
		_, _ = s.db.Exec("PRAGMA incremental_vacuum(64)")
	}
	return id, nil
}

func (s *Store) QueryEvents(repoCommonDir string, sinceID int64, eventPrefix string, limit int) ([]EventRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if sinceID > 0 {
		if eventPrefix != "" {
			rows, err = s.db.Query(`
SELECT id, repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp
FROM events WHERE repo_common_dir = ? AND id > ? AND event_type LIKE ? ORDER BY id ASC LIMIT ?`,
				repoCommonDir, sinceID, eventPrefix+"%", limit)
		} else {
			rows, err = s.db.Query(`
SELECT id, repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp
FROM events WHERE repo_common_dir = ? AND id > ? ORDER BY id ASC LIMIT ?`,
				repoCommonDir, sinceID, limit)
		}
	} else {
		if eventPrefix != "" {
			rows, err = s.db.Query(`
SELECT id, repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp
FROM events WHERE repo_common_dir = ? AND event_type LIKE ? ORDER BY id DESC LIMIT ?`,
				repoCommonDir, eventPrefix+"%", limit)
		} else {
			rows, err = s.db.Query(`
SELECT id, repo_common_dir, repo_id, machine_id, session_id, event_type, payload_json, timestamp
FROM events WHERE repo_common_dir = ? ORDER BY id DESC LIMIT ?`,
				repoCommonDir, limit)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventRecord
	for rows.Next() {
		var e EventRecord
		var payloadJSON string
		if err := rows.Scan(&e.ID, &e.RepoCommonDir, &e.RepoID, &e.MachineID, &e.SessionID, &e.EventType, &payloadJSON, &e.Timestamp); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(payloadJSON), &e.Payload)
		out = append(out, e)
	}
	if sinceID == 0 {
		// Reverse DESC tail into chronological order.
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, rows.Err()
}

// GC prunes stale sessions, expired locks, old done tasks, old handoffs (>30d), and events above cap.
func (s *Store) GC(repoCommonDir string, staleBeforeMs int64) (GCStats, error) {
	var stats GCStats
	now := time.Now().UnixMilli()
	handoffCutoff := now - 30*24*3600*1000

	res, err := s.db.Exec(`DELETE FROM locks WHERE (? = '' OR repo_common_dir = ?) AND expires_at <= ?`, repoCommonDir, repoCommonDir, now)
	if err != nil {
		return stats, err
	}
	stats.PrunedLocks, _ = res.RowsAffected()

	res, err = s.db.Exec(`DELETE FROM sessions WHERE (? = '' OR repo_common_dir = ?) AND status != 'active' AND last_seen_at < ?`, repoCommonDir, repoCommonDir, staleBeforeMs)
	if err != nil {
		return stats, err
	}
	stats.PrunedSessions, _ = res.RowsAffected()

	res, err = s.db.Exec(`DELETE FROM tasks WHERE (? = '' OR repo_common_dir = ?) AND status = 'done' AND updated_at < ?`, repoCommonDir, repoCommonDir, staleBeforeMs)
	if err != nil {
		return stats, err
	}
	stats.PrunedTasks, _ = res.RowsAffected()

	res, err = s.db.Exec(`DELETE FROM handoffs WHERE (? = '' OR repo_common_dir = ?) AND created_at < ?`, repoCommonDir, repoCommonDir, handoffCutoff)
	if err != nil {
		return stats, err
	}
	stats.PrunedHandoffs, _ = res.RowsAffected()

	if repoCommonDir != "" {
		res, err = s.db.Exec(`
DELETE FROM events WHERE repo_common_dir = ? AND (timestamp < ? OR id <= (
	SELECT COALESCE(MAX(id), 0) - ? FROM events WHERE repo_common_dir = ?
))`, repoCommonDir, staleBeforeMs, MaxRetainedEventsPerRepo, repoCommonDir)
	} else {
		res, err = s.db.Exec(`DELETE FROM events WHERE timestamp < ?`, staleBeforeMs)
	}
	if err != nil {
		return stats, err
	}
	stats.PrunedEvents, _ = res.RowsAffected()

	_, _ = s.db.Exec("PRAGMA incremental_vacuum(256)")
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return stats, nil
}

// GCPreview counts rows that GC would prune without deleting or compacting anything.
func (s *Store) GCPreview(repoCommonDir string, staleBeforeMs int64) (GCStats, error) {
	var stats GCStats
	now := time.Now().UnixMilli()
	handoffCutoff := now - 30*24*3600*1000

	if err := s.db.QueryRow(`SELECT COUNT(*) FROM locks WHERE (? = '' OR repo_common_dir = ?) AND expires_at <= ?`, repoCommonDir, repoCommonDir, now).Scan(&stats.PrunedLocks); err != nil {
		return stats, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE (? = '' OR repo_common_dir = ?) AND status != 'active' AND last_seen_at < ?`, repoCommonDir, repoCommonDir, staleBeforeMs).Scan(&stats.PrunedSessions); err != nil {
		return stats, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE (? = '' OR repo_common_dir = ?) AND status = 'done' AND updated_at < ?`, repoCommonDir, repoCommonDir, staleBeforeMs).Scan(&stats.PrunedTasks); err != nil {
		return stats, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM handoffs WHERE (? = '' OR repo_common_dir = ?) AND created_at < ?`, repoCommonDir, repoCommonDir, handoffCutoff).Scan(&stats.PrunedHandoffs); err != nil {
		return stats, err
	}
	var err error
	if repoCommonDir != "" {
		err = s.db.QueryRow(`
SELECT COUNT(*) FROM events WHERE repo_common_dir = ? AND (timestamp < ? OR id <= (
	SELECT COALESCE(MAX(id), 0) - ? FROM events WHERE repo_common_dir = ?
))`, repoCommonDir, staleBeforeMs, MaxRetainedEventsPerRepo, repoCommonDir).Scan(&stats.PrunedEvents)
	} else {
		err = s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE timestamp < ?`, staleBeforeMs).Scan(&stats.PrunedEvents)
	}
	return stats, err
}

// GCStats summarizes rows reclaimed during garbage collection.
type GCStats struct {
	PrunedLocks    int64 `json:"prunedLocks"`
	PrunedSessions int64 `json:"prunedSessions"`
	PrunedTasks    int64 `json:"prunedTasks"`
	PrunedHandoffs int64 `json:"prunedHandoffs"`
	PrunedEvents   int64 `json:"prunedEvents"`
}

func (s *Store) UpsertWorktree(w WorktreeRecord) error {
	_, err := s.db.Exec(`
INSERT INTO worktrees(path, repo_common_dir, session_id, branch, provenance, base_sha, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	session_id = excluded.session_id,
	branch = excluded.branch,
	provenance = excluded.provenance,
	base_sha = excluded.base_sha
`, w.Path, w.RepoCommonDir, w.SessionID, w.Branch, w.Provenance, w.BaseSHA, w.CreatedAt)
	return err
}

func (s *Store) DeleteWorktree(wtPath string) error {
	_, err := s.db.Exec(`DELETE FROM worktrees WHERE path = ?`, wtPath)
	return err
}

func (s *Store) LoadWorktrees(repoCommonDir string) ([]WorktreeRecord, error) {
	var rows *sql.Rows
	var err error
	if repoCommonDir != "" {
		rows, err = s.db.Query(`SELECT path, repo_common_dir, session_id, branch, provenance, base_sha, created_at FROM worktrees WHERE repo_common_dir = ? ORDER BY created_at DESC`, repoCommonDir)
	} else {
		rows, err = s.db.Query(`SELECT path, repo_common_dir, session_id, branch, provenance, base_sha, created_at FROM worktrees ORDER BY created_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorktreeRecord
	for rows.Next() {
		var w WorktreeRecord
		if err := rows.Scan(&w.Path, &w.RepoCommonDir, &w.SessionID, &w.Branch, &w.Provenance, &w.BaseSHA, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) UpsertIntegration(in IntegrationRecord) error {
	files, _ := json.Marshal(nonNilSlice(in.ChangedFiles))
	_, err := s.db.Exec(`
INSERT INTO integrations(id, repo_common_dir, session_id, source_branch, target_branch, status, verify_cmd, result_commit, changed_files_json, diagnostics, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	status = excluded.status,
	result_commit = excluded.result_commit,
	changed_files_json = excluded.changed_files_json,
	diagnostics = excluded.diagnostics,
	updated_at = excluded.updated_at
`, in.ID, in.RepoCommonDir, in.SessionID, in.SourceBranch, in.TargetBranch, in.Status, in.VerifyCmd, in.ResultCommit, string(files), in.Diagnostics, in.CreatedAt, in.UpdatedAt)
	return err
}

func (s *Store) ListIntegrations(repoCommonDir string, limit int) ([]IntegrationRecord, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, session_id, source_branch, target_branch, status, verify_cmd, result_commit, changed_files_json, diagnostics, created_at, updated_at
FROM integrations WHERE repo_common_dir = ? ORDER BY updated_at DESC LIMIT ?`, repoCommonDir, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IntegrationRecord
	for rows.Next() {
		var r IntegrationRecord
		var filesJSON string
		if err := rows.Scan(&r.ID, &r.RepoCommonDir, &r.SessionID, &r.SourceBranch, &r.TargetBranch, &r.Status, &r.VerifyCmd, &r.ResultCommit, &filesJSON, &r.Diagnostics, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(filesJSON), &r.ChangedFiles)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetMeta(key string) (string, bool) {
	var val string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&val); err != nil {
		return "", false
	}
	return val, true
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, key, value)
	return err
}

// CheckpointPassive runs a non-blocking WAL checkpoint and light incremental vacuum so
// long-lived daemons keep state.db-wal small without stalling active hook writers.
func (s *Store) CheckpointPassive() error {
	if s.db == nil {
		return nil
	}
	if _, err := s.db.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		return err
	}
	if fi, err := os.Stat(s.path + "-wal"); err == nil && fi.Size() > 1024*1024 {
		_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	_, _ = s.db.Exec("PRAGMA incremental_vacuum(64)")
	return nil
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
