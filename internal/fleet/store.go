package fleet

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	RunQueued       = "queued"
	RunRunning      = "running"
	RunReadyToMerge = "ready_to_merge"
	RunMerged       = "merged"
	RunBlocked      = "blocked"
	RunNeedsReview  = "needs_review"
	RunFailed       = "failed"
	RunCancelled    = "cancelled"
	RunDiscarded    = "discarded"
)

// RunRecord persists one Kith Dispatch task in ~/.local/share/kith/modules/fleet.db.
type RunRecord struct {
	ID            string   `json:"id"`
	RepoCommonDir string   `json:"repoCommonDir"`
	RepoRoot      string   `json:"repoRoot"`
	Title         string   `json:"title"`
	Prompt        string   `json:"prompt"`
	Runner        string   `json:"runner"` // claude | codex | gemini | cmd
	CustomCmd     string   `json:"customCmd,omitempty"`
	ScopeGlobs    []string `json:"scopeGlobs,omitempty"`
	VerifyCmd     string   `json:"verifyCmd,omitempty"`
	LandingMode   string   `json:"landingMode"` // hold | auto_merge
	Strategy      string   `json:"strategy"`    // squash | merge | rebase
	Yolo          bool     `json:"yolo,omitempty"`
	Parallel      bool     `json:"parallel,omitempty"`
	Status        string   `json:"status"`
	StatusDetail  string   `json:"statusDetail,omitempty"`
	SessionID     string   `json:"sessionId,omitempty"`
	WorktreePath  string   `json:"worktreePath,omitempty"`
	Branch        string   `json:"branch,omitempty"`
	PID           int      `json:"pid,omitempty"`
	ResultCommit  string   `json:"resultCommit,omitempty"`
	ExitCode      int      `json:"exitCode,omitempty"`
	LogPath       string   `json:"logPath,omitempty"`
	Diagnostics   string   `json:"diagnostics,omitempty"`
	CreatedAt     int64    `json:"createdAt"`
	StartedAt     int64    `json:"startedAt,omitempty"`
	FinishedAt    int64    `json:"finishedAt,omitempty"`
	UpdatedAt     int64    `json:"updatedAt"`

	FollowUp     string `json:"followUp,omitempty"`     // the latest thing the user asked for after the first turn
	Turns        int    `json:"turns,omitempty"`        // follow-ups so far
	BaseSHA      string `json:"baseSha,omitempty"`      // where the branch started
	AgentSession string `json:"agentSession,omitempty"` // the runner's own session id, for resuming it
	CatchUp      bool   `json:"catchUp,omitempty"`      // merge the target branch in before the next turn
	PRURL        string `json:"prUrl,omitempty"`        // its open pull request
	PRSHA        string `json:"prSha,omitempty"`        // the last commit pushed to it
}

// RepoPrefs persists remembered Fleet settings per repository (default runner, verify command, concurrency).
type RepoPrefs struct {
	RepoCommonDir    string `json:"repoCommonDir"`
	DefaultRunner    string `json:"defaultRunner,omitempty"`
	DefaultVerifyCmd string `json:"defaultVerifyCmd,omitempty"`
	MaxConcurrent    int    `json:"maxConcurrent,omitempty"`
}

// Store owns ~/.local/share/kith/modules/fleet.db completely separate from Core's state.db.
type Store struct {
	db   *sql.DB
	path string
}

// OpenStore initializes Fleet's dedicated SQLite WAL database.
func OpenStore(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("create fleet db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, p := range []string{
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA busy_timeout = 5000",
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	const ddl = `
CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY,
	repo_common_dir TEXT NOT NULL,
	repo_root TEXT NOT NULL,
	title TEXT NOT NULL,
	prompt TEXT NOT NULL,
	runner TEXT NOT NULL,
	custom_cmd TEXT NOT NULL DEFAULT '',
	scope_globs_json TEXT NOT NULL DEFAULT '[]',
	verify_cmd TEXT NOT NULL DEFAULT '',
	landing_mode TEXT NOT NULL DEFAULT 'hold',
	strategy TEXT NOT NULL DEFAULT 'squash',
	yolo INTEGER NOT NULL DEFAULT 0,
	parallel INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	status_detail TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	pid INTEGER NOT NULL DEFAULT 0,
	result_commit TEXT NOT NULL DEFAULT '',
	exit_code INTEGER NOT NULL DEFAULT 0,
	log_path TEXT NOT NULL DEFAULT '',
	diagnostics TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	started_at INTEGER NOT NULL DEFAULT 0,
	finished_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status, created_at);
CREATE TABLE IF NOT EXISTS repo_prefs (
	repo_common_dir TEXT PRIMARY KEY,
	default_runner TEXT NOT NULL DEFAULT '',
	default_verify_cmd TEXT NOT NULL DEFAULT '',
	max_concurrent INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS fleet_config (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`
	if _, err := db.Exec(ddl); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Idempotent migration for existing fleet.db created before yolo column existed.
	_, _ = db.Exec(`ALTER TABLE runs ADD COLUMN yolo INTEGER NOT NULL DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE runs ADD COLUMN parallel INTEGER NOT NULL DEFAULT 0`)
	for _, col := range []string{"follow_up TEXT NOT NULL DEFAULT ''", "turns INTEGER NOT NULL DEFAULT 0", "base_sha TEXT NOT NULL DEFAULT ''", "agent_session TEXT NOT NULL DEFAULT ''",
		"catch_up INTEGER NOT NULL DEFAULT 0", "pr_url TEXT NOT NULL DEFAULT ''", "pr_sha TEXT NOT NULL DEFAULT ''"} {
		_, _ = db.Exec("ALTER TABLE runs ADD COLUMN " + col)
	}
	return &Store{db: db, path: dbPath}, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return s.db.Close()
}

func (s *Store) UpsertRun(r RunRecord) error {
	r.UpdatedAt = time.Now().UnixMilli()
	globs := r.ScopeGlobs
	if globs == nil {
		globs = []string{}
	}
	globsJSON, _ := json.Marshal(globs)
	yoloInt := 0
	if r.Yolo {
		yoloInt = 1
	}
	_, err := s.db.Exec(`
INSERT INTO runs(
	id, repo_common_dir, repo_root, title, prompt, runner, custom_cmd, scope_globs_json,
	verify_cmd, landing_mode, strategy, yolo, parallel, status, status_detail, session_id, worktree_path,
	branch, pid, result_commit, exit_code, log_path, diagnostics, created_at, started_at,
	finished_at, updated_at, follow_up, turns, base_sha, agent_session, catch_up, pr_url, pr_sha
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	status = excluded.status,
	status_detail = excluded.status_detail,
	session_id = excluded.session_id,
	worktree_path = excluded.worktree_path,
	branch = excluded.branch,
	pid = excluded.pid,
	result_commit = excluded.result_commit,
	exit_code = excluded.exit_code,
	log_path = excluded.log_path,
	diagnostics = excluded.diagnostics,
	started_at = excluded.started_at,
	finished_at = excluded.finished_at,
	updated_at = excluded.updated_at,
	follow_up = excluded.follow_up,
	turns = excluded.turns,
	base_sha = excluded.base_sha,
	agent_session = excluded.agent_session,
	catch_up = excluded.catch_up,
	pr_url = excluded.pr_url,
	pr_sha = excluded.pr_sha
`, r.ID, r.RepoCommonDir, r.RepoRoot, r.Title, r.Prompt, r.Runner, r.CustomCmd, string(globsJSON),
		r.VerifyCmd, r.LandingMode, r.Strategy, yoloInt, r.Parallel, r.Status, r.StatusDetail, r.SessionID, r.WorktreePath,
		r.Branch, r.PID, r.ResultCommit, r.ExitCode, r.LogPath, r.Diagnostics, r.CreatedAt, r.StartedAt,
		r.FinishedAt, r.UpdatedAt, r.FollowUp, r.Turns, r.BaseSHA, r.AgentSession, r.CatchUp, r.PRURL, r.PRSHA)
	return err
}

func (s *Store) GetRun(id string) (*RunRecord, error) {
	row := s.db.QueryRow(`
SELECT id, repo_common_dir, repo_root, title, prompt, runner, custom_cmd, scope_globs_json,
       verify_cmd, landing_mode, strategy, yolo, parallel, status, status_detail, session_id, worktree_path,
       branch, pid, result_commit, exit_code, log_path, diagnostics, created_at, started_at,
       finished_at, updated_at, follow_up, turns, base_sha, agent_session, catch_up, pr_url, pr_sha
FROM runs WHERE id = ?`, id)
	r, err := scanRun(row)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListRuns(limit int) ([]RunRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, repo_root, title, prompt, runner, custom_cmd, scope_globs_json,
       verify_cmd, landing_mode, strategy, yolo, parallel, status, status_detail, session_id, worktree_path,
       branch, pid, result_commit, exit_code, log_path, diagnostics, created_at, started_at,
       finished_at, updated_at, follow_up, turns, base_sha, agent_session, catch_up, pr_url, pr_sha
FROM runs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListQueuedFIFO() ([]RunRecord, error) {
	rows, err := s.db.Query(`
SELECT id, repo_common_dir, repo_root, title, prompt, runner, custom_cmd, scope_globs_json,
       verify_cmd, landing_mode, strategy, yolo, parallel, status, status_detail, session_id, worktree_path,
       branch, pid, result_commit, exit_code, log_path, diagnostics, created_at, started_at,
       finished_at, updated_at, follow_up, turns, base_sha, agent_session, catch_up, pr_url, pr_sha
FROM runs WHERE status = ? ORDER BY created_at ASC`, RunQueued)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetConfig(key string) string {
	var v string
	_ = s.db.QueryRow(`SELECT value FROM fleet_config WHERE key = ?`, key).Scan(&v)
	return v
}

func (s *Store) SetConfig(key, value string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO fleet_config(key, value) VALUES(?, ?)`, key, value)
	return err
}

func (s *Store) GetRepoPrefs(repoCommonDir string) RepoPrefs {
	var p RepoPrefs
	p.RepoCommonDir = repoCommonDir
	_ = s.db.QueryRow(`SELECT default_runner, default_verify_cmd, max_concurrent FROM repo_prefs WHERE repo_common_dir = ?`, repoCommonDir).
		Scan(&p.DefaultRunner, &p.DefaultVerifyCmd, &p.MaxConcurrent)
	return p
}

func (s *Store) SaveRepoPrefs(p RepoPrefs) error {
	_, err := s.db.Exec(`
INSERT INTO repo_prefs(repo_common_dir, default_runner, default_verify_cmd, max_concurrent)
VALUES(?, ?, ?, ?)
ON CONFLICT(repo_common_dir) DO UPDATE SET
	default_runner = excluded.default_runner,
	default_verify_cmd = excluded.default_verify_cmd,
	max_concurrent = excluded.max_concurrent
`, p.RepoCommonDir, p.DefaultRunner, p.DefaultVerifyCmd, p.MaxConcurrent)
	return err
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRun(sc scanner) (RunRecord, error) {
	var r RunRecord
	var globsJSON string
	var yoloInt int
	err := sc.Scan(
		&r.ID, &r.RepoCommonDir, &r.RepoRoot, &r.Title, &r.Prompt, &r.Runner, &r.CustomCmd, &globsJSON,
		&r.VerifyCmd, &r.LandingMode, &r.Strategy, &yoloInt, &r.Parallel, &r.Status, &r.StatusDetail, &r.SessionID, &r.WorktreePath,
		&r.Branch, &r.PID, &r.ResultCommit, &r.ExitCode, &r.LogPath, &r.Diagnostics, &r.CreatedAt, &r.StartedAt,
		&r.FinishedAt, &r.UpdatedAt, &r.FollowUp, &r.Turns, &r.BaseSHA, &r.AgentSession, &r.CatchUp, &r.PRURL, &r.PRSHA,
	)
	if err != nil {
		return r, err
	}
	r.Yolo = yoloInt != 0
	_ = json.Unmarshal([]byte(globsJSON), &r.ScopeGlobs)
	return r, nil
}
