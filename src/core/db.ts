import type { DatabaseSync as DatabaseSyncType } from 'node:sqlite';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { discoverRepository, isWithin, physicalPath } from './repository.js';
import { columnCheckError, CoordinationStateError, isDatabaseLockError } from './state-error.js';

function normalizeRemoteUrl(raw: string): string {
  const trimmed = raw.trim().replace(/\/+$/, '').replace(/\.git$/i, '');
  // SCP-style git@host:org/repo -> host/org/repo
  const scp = /^(?:[^@/\s]+@)?([^:/\s]+):(.+)$/.exec(trimmed);
  if (scp && !trimmed.includes('://')) {
    return `${scp[1].toLowerCase()}/${scp[2].replace(/^\/+/, '')}`;
  }
  try {
    const parsed = new URL(trimmed);
    const host = parsed.host.toLowerCase();
    const pathname = parsed.pathname.replace(/^\/+/, '');
    return `${host}/${pathname}`;
  } catch {
    return trimmed;
  }
}

function readOriginUrlFromConfig(commonGitDir: string | null): string | null {
  if (!commonGitDir) return null;
  try {
    const text = fs.readFileSync(path.join(commonGitDir, 'config'), 'utf8');
    let inOrigin = false;
    for (const rawLine of text.split(/\r?\n/)) {
      const line = rawLine.trim();
      if (!line || line.startsWith('#') || line.startsWith(';')) continue;
      if (line.startsWith('[')) {
        inOrigin = /^\[\s*remote\s+"origin"\s*\]$/i.test(line);
        continue;
      }
      if (inOrigin) {
        const match = /^url\s*=\s*(.+)$/.exec(line);
        if (match?.[1]?.trim()) return match[1].trim();
      }
    }
  } catch { /* unreadable or missing git config */ }
  return null;
}

function readPersistedMachineId(): string | null {
  try {
    const home = process.env.KITH_HOME || process.env.HOME || os.homedir();
    const kithDir = path.join(physicalPath(home), '.local/share/kith');
    const idPath = path.join(kithDir, 'machine-id');
    if (fs.existsSync(idPath) && physicalPath(idPath) === idPath) {
      const existing = fs.readFileSync(idPath, 'utf8').trim();
      if (/^m-[0-9a-f]{16}$/.test(existing)) return existing;
    }
    // Only persist to the global data dir when it already exists, keeping isolated temp homes untouched.
    if (fs.existsSync(kithDir) && physicalPath(kithDir) === kithDir) {
      const generated = `m-${crypto.randomBytes(8).toString('hex')}`;
      try {
        fs.writeFileSync(idPath, `${generated}\n`, { mode: 0o600, flag: 'wx' });
        return generated;
      } catch {
        const raced = fs.readFileSync(idPath, 'utf8').trim();
        if (/^m-[0-9a-f]{16}$/.test(raced)) return raced;
      }
    }
  } catch { /* fall back to per-database meta */ }
  return null;
}

const require = createRequire(import.meta.url);
let sqlite: { DatabaseSync: typeof DatabaseSyncType } | undefined;
/**
 * Load node:sqlite on first use. A process that never opens a database (a pass-through hook, `kith help`)
 * then neither pays for the module nor prints Node's experimental-feature warning.
 */
export function sqliteDatabase(): typeof DatabaseSyncType {
  return (sqlite ??= require('node:sqlite') as { DatabaseSync: typeof DatabaseSyncType }).DatabaseSync;
}

const BUSY_TIMEOUT_MS = 10_000;
const RETRY_BUSY_TIMEOUT_MS = 50;

/**
 * Node 22.16+ honors `timeout` and installs the busy handler before the database
 * is opened. Node 22.13 ignores the unknown key. A build that rejects it throws
 * a TypeError naming `options.timeout` before creating or opening the file.
 * Cannot-open, lock, and corruption errors are not that case and must surface
 * from the first attempt.
 */
function isUnsupportedTimeoutOption(error: unknown): boolean {
  if (!(error instanceof TypeError)) return false;
  const message = error.message;
  if (!/options\.timeout/i.test(message)) return false;
  if (/must be (?:an integer|a number)/i.test(message)) return false;
  return /not supported|unsupported|unknown option|is not a valid/i.test(message);
}

/**
 * Open SQLite with a busy handler installed before the first lock.
 * Without a handler, macOS can block in fcntl until the other connection commits.
 */
function openSqlite(file: string, readOnly: boolean): DatabaseSyncType {
  const DatabaseSync = sqliteDatabase();
  const common = readOnly ? { readOnly: true as const } : {};
  try {
    return new DatabaseSync(file, { ...common, timeout: BUSY_TIMEOUT_MS });
  } catch (error) {
    if (!isUnsupportedTimeoutOption(error)) throw error;
    return new DatabaseSync(file, common);
  }
}

export interface CoordEvent {
  id: number;
  timestamp: number;
  agent_id: string | null;
  event_type: string;
  payload: Record<string, unknown>;
}

export class CoordDatabase {
  public readonly db: DatabaseSyncType;
  public readonly repoRoot: string;
  public readonly commonGitDir: string | null;
  public readonly isLinkedWorktree: boolean;
  public readonly coordDir: string;
  public readonly dbPath: string;
  private inTransaction = false;
  /**
   * Stable origin identity stamped on every event payload. The events table is the append-only
   * seam a future sync layer (Kith Cloud/Enterprise) replays across machines: monotonic `id`
   * gives causal order within this database, `machine_id`/`repo_id` disambiguate origins, and
   * `event_v` versions the payload envelope without a schema migration.
   */
  private readonly machineId: string;
  private readonly repoId: string;

  constructor(repoRoot: string, customDbPath?: string) {
    const layout = discoverRepository(repoRoot);
    this.repoRoot = layout.checkoutRoot;
    this.commonGitDir = layout.commonGitDir;
    this.isLinkedWorktree = layout.isLinkedWorktree;
    if (!layout.externalState) {
      for (let current = fs.realpathSync.native(repoRoot); isWithin(this.repoRoot, current); current = path.dirname(current)) {
        const local = path.join(current, '.coord');
        if (local !== layout.coordDir && fs.existsSync(path.join(local, 'state.db'))) {
          throw new Error(`Legacy checkout-local coordination state found at ${local}. Stop clients and preserve that directory before consolidating shared state.`);
        }
        if (current === this.repoRoot) break;
      }
    }
    this.coordDir = layout.coordDir;
    this.machineId = '';
    this.repoId = '';
    if (physicalPath(this.coordDir) !== this.coordDir) throw new Error('Coordination directory must not be a symlink');
    this.dbPath = customDbPath ?? path.join(this.coordDir, 'state.db');
    if (!customDbPath && physicalPath(this.dbPath) !== this.dbPath) throw new Error('Coordination database must not be a symlink');
    const recoveryFiles = !customDbPath && (fs.existsSync(path.join(this.coordDir, 'merge-train.lock')) || fs.existsSync(path.join(this.coordDir, 'setup.lock')) ||
      ['shadow-index', 'quarantine', 'snapshots', 'worktrees', 'setup'].some(name => {
        const dir = path.join(this.coordDir, name);
        return fs.existsSync(dir) && (!fs.lstatSync(dir).isDirectory() || fs.readdirSync(dir).length > 0);
      }));
    const sidecars = ['-wal', '-shm', '-journal'].some(suffix => fs.existsSync(this.dbPath + suffix));
    if (!fs.existsSync(this.dbPath) && (recoveryFiles || sidecars)) {
      throw new Error('Missing coordination database with existing recovery state. Stop clients and preserve the database, sidecars and worktrees before repair.');
    }
    // Reject unknown state through a read-only connection before pragmas, checkpoints or setup writes.
    const existed = fs.existsSync(this.dbPath);
    let schemaReady = false;
    if (existed) {
      const dbFileSize = (() => { try { return fs.statSync(this.dbPath).size; } catch { return 0; } })();
      const probe = openSqlite(this.dbPath, true);
      try {
        probe.exec('PRAGMA busy_timeout=10000; BEGIN');
        const version = CoordDatabase.schemaVersion(probe, !recoveryFiles);
        // Full B-tree quick_check scans every page in the database (~2s on a 355 MB DB).
        // Keep it on normal-sized DBs (<= 4 MB, <5ms); larger DBs rely on schema/fencing
        // validation on hot open and reserve full quick_check for doctor/repair.
        if (dbFileSize <= CoordDatabase.QUICK_CHECK_MAX_BYTES) {
          const check = probe.prepare('PRAGMA quick_check(1)').get() as { quick_check: string };
          if (check.quick_check !== 'ok') throw new CoordinationStateError('Damaged coordination database. Preserve all state before repair.', 'corrupt');
        }
        if (version === 3) {
          const optionalCount = Number(
            (probe.prepare("SELECT COUNT(*) AS n FROM sqlite_master WHERE type='table' AND name IN ('handoffs', 'worktree_registrations')").get() as { n?: number } | undefined)?.n ?? 0
          );
          if (optionalCount === 2) schemaReady = true;
        }
      } finally { probe.close(); }
    }
    fs.mkdirSync(this.coordDir, { recursive: true, mode: 0o700 });
    for (const name of ['shadow-index', 'quarantine', 'snapshots', 'worktrees']) {
      const target = path.join(this.coordDir, name);
      if (!isWithin(this.coordDir, physicalPath(target)) || physicalPath(target) !== target) {
        throw new Error(`Coordination subdirectory must not be a symlink: ${name}`);
      }
      fs.mkdirSync(target, { recursive: true });
    }

    this.db = openSqlite(this.dbPath, false);

    try {
      this.configurePragmas(!existed);
      if (!schemaReady) this.migrate(!recoveryFiles);
      this.machineId = this.resolveMachineId();
      this.repoId = this.resolveRepoId();
    }
    catch (err) { this.db.close(); throw err; }
  }

  private resolveMachineId(): string {
    const persisted = readPersistedMachineId();
    if (persisted) return persisted;
    try {
      const existing = (this.db.prepare("SELECT value FROM meta WHERE key = 'machine_id'").get() as { value: string } | undefined)?.value;
      if (existing && /^m-[0-9a-f]{16}$/.test(existing)) return existing;
    } catch { /* ignore */ }
    const originSeed = `${os.hostname()}:${(() => { try { return os.userInfo().username; } catch { return ''; } })()}`;
    const derived = `m-${crypto.createHash('sha256').update(originSeed).digest('hex').slice(0, 16)}`;
    try {
      this.db.prepare("INSERT OR IGNORE INTO meta (key, value) VALUES ('machine_id', ?)").run(derived);
      const stored = (this.db.prepare("SELECT value FROM meta WHERE key = 'machine_id'").get() as { value: string } | undefined)?.value;
      if (stored && /^m-[0-9a-f]{16}$/.test(stored)) return stored;
    } catch { /* ignore */ }
    return derived;
  }

  private resolveRepoId(): string {
    const originUrl = readOriginUrlFromConfig(this.commonGitDir);
    if (originUrl) {
      return `r-${crypto.createHash('sha256').update(`origin:${normalizeRemoteUrl(originUrl)}`).digest('hex').slice(0, 16)}`;
    }
    try {
      const existing = (this.db.prepare("SELECT value FROM meta WHERE key = 'repo_id'").get() as { value: string } | undefined)?.value;
      if (existing && /^r-[0-9a-f]{16}$/.test(existing)) return existing;
    } catch { /* ignore */ }
    let seed = this.commonGitDir ?? this.repoRoot;
    if (this.commonGitDir) {
      try {
        const roots = execFileSync('git', ['rev-list', '--max-parents=0', 'HEAD'], {
          cwd: this.repoRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 500,
        }).split('\n').map(s => s.trim()).filter(Boolean).sort();
        if (roots[0]) seed = `root-commit:${roots[0]}`;
      } catch { /* unborn HEAD or git unavailable */ }
    }
    const derived = `r-${crypto.createHash('sha256').update(seed).digest('hex').slice(0, 16)}`;
    try {
      this.db.prepare("INSERT OR IGNORE INTO meta (key, value) VALUES ('repo_id', ?)").run(derived);
    } catch { /* ignore */ }
    return derived;
  }

  /** Validate an existing snapshot without migration or ownership changes. */
  public static inspectSchema(
    db: DatabaseSyncType,
    options: { fullCheck?: boolean; fileSizeBytes?: number } = {}
  ): number {
    const version = this.schemaVersion(db, false);
    const shouldCheck = options.fullCheck === true || (() => {
      if (typeof options.fileSizeBytes === 'number') {
        return options.fileSizeBytes <= CoordDatabase.QUICK_CHECK_MAX_BYTES;
      }
      try {
        const pageCount = Number((db.prepare('PRAGMA page_count').get() as { page_count?: number } | undefined)?.page_count ?? 0);
        const pageSize = Number((db.prepare('PRAGMA page_size').get() as { page_size?: number } | undefined)?.page_size ?? 4096);
        return pageCount * pageSize <= CoordDatabase.QUICK_CHECK_MAX_BYTES;
      } catch {
        return true;
      }
    })();
    if (shouldCheck) {
      const check = db.prepare('PRAGMA quick_check(1)').get() as { quick_check: string };
      if (check.quick_check !== 'ok') throw new CoordinationStateError('Damaged coordination database. Preserve all state before repair.', 'corrupt');
    }
    return version;
  }

  private configurePragmas(isNewDb = false): void {
    this.db.exec('PRAGMA busy_timeout = 10000;');
    if (isNewDb) {
      this.db.exec('PRAGMA auto_vacuum = INCREMENTAL;');
    }
    const mode = (this.db.prepare('PRAGMA journal_mode').get() as { journal_mode?: string } | undefined)?.journal_mode;
    if (mode?.toLowerCase() !== 'wal') {
      this.db.exec('PRAGMA journal_mode = WAL;');
    }
    this.db.exec(`
      PRAGMA synchronous = NORMAL;
      PRAGMA foreign_keys = ON;
      PRAGMA temp_store = MEMORY;
    `);
  }

  private static schemaVersion(db: DatabaseSyncType, allowEmpty: boolean): number {
    const tables = db.prepare("SELECT name FROM sqlite_master WHERE type='table' AND name NOT GLOB 'sqlite_*'").all() as Array<{ name: string }>;
    if (!tables.length) {
      if (!allowEmpty) throw new CoordinationStateError('Empty coordination database with existing recovery files. Preserve all state before repair.', 'schema');
      return 1; // Fresh or interrupted first initialization, with no recovery files.
    }
    if (!tables.some(table => table.name === 'meta')) throw new CoordinationStateError('Missing coordination schema metadata. Preserve the database before repair.', 'schema');
    const row = db.prepare("SELECT value FROM meta WHERE key='schema_version'").get() as { value: string } | undefined;
    if (row?.value !== '1' && row?.value !== '2' && row?.value !== '3') {
      throw new CoordinationStateError(`Unsupported coordination schema version: ${String(row?.value)}. Preserve the database before upgrading or repairing it.`, 'schema');
    }
    const version = Number(row.value);
    const required = ['agents', 'tasks', 'locks', 'file_deps', 'contracts', 'conflicts', 'merge_queue', 'resources', 'quarantine', 'events',
      ...(version >= 2 ? ['agent_sessions', 'mutex_waiters', 'mutex_runs'] : []),
      ...(version >= 3 ? ['mcp_operations'] : [])];
    if (required.some(name => !tables.some(table => table.name === name))) {
      throw new CoordinationStateError('Incomplete coordination schema. Preserve the database before repair.', 'schema');
    }
    // Check ownership fields that could otherwise make live owners or guards appear absent.
    const columns: Record<string, string> = {
      agents: 'id,pid,pid_start_time,status,registered_at,lease_expires_at,worktree_path,branch',
      tasks: 'status,owner_agent_id,fencing_token,scope_globs_json,depends_on_json',
      locks: 'owner_agent_id,pattern,mode,fencing_token,expires_at',
      resources: 'type,name,owner_agent_id,fencing_token,expires_at',
      ...(version >= 2 ? {
        agent_sessions: 'agent_id,token_hash,epoch',
        mutex_waiters: 'ticket,mutex_name,request_id,owner_agent_id,session_epoch,waiter_pid,waiter_start,expires_at',
        mutex_runs: 'mutex_name,run_id,owner_agent_id,session_epoch,fencing_token,supervisor_pid,supervisor_start,worker_pid,worker_start',
      } : {}),
      ...(version >= 3 ? { mcp_operations: 'operation_key,request_hash,agent_id,session_epoch,capability_hash,owner_pid,owner_start,result_json,created_at' } : {}),
    };
    for (const [table, fields] of Object.entries(columns)) {
      try { db.prepare(`SELECT ${fields} FROM ${table} LIMIT 0`); }
      catch (err) { throw columnCheckError(table, err); }
    }
    const epoch = CoordDatabase.fencingEpoch(db);
    const tokens = ['SELECT fencing_token AS token FROM locks', 'SELECT fencing_token FROM tasks',
      'SELECT fencing_token FROM resources', 'SELECT fencing_token FROM merge_queue',
      ...(version >= 2 ? ['SELECT epoch FROM agent_sessions', 'SELECT session_epoch FROM mutex_waiters', 'SELECT fencing_token FROM mutex_runs'] : []),
      ...(version >= 3 ? ['SELECT session_epoch FROM mcp_operations'] : [])];
    if (db.prepare(`SELECT 1 FROM (${tokens.join(' UNION ALL ')}) WHERE token IS NOT NULL AND (typeof(token)!='integer' OR token<0 OR token>?) LIMIT 1`).get(epoch)) {
      throw new CoordinationStateError('Invalid or regressed fencing counter. Preserve the database before repair.', 'fencing');
    }
    return version;
  }

  private static fencingEpoch(db: DatabaseSyncType): number {
    const row = db.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string } | undefined;
    const epoch = Number(row?.value);
    if (!row || typeof row.value !== 'string' || !/^(0|[1-9][0-9]*)$/.test(row.value) || !Number.isSafeInteger(epoch)) {
      throw new CoordinationStateError('Missing or invalid fencing counter. Preserve the database before repair.', 'fencing');
    }
    return epoch;
  }

  private migrate(allowEmpty: boolean): void {
    this.withTransaction(() => {
      const version = CoordDatabase.schemaVersion(this.db, allowEmpty);
      this.db.exec(`
        CREATE TABLE IF NOT EXISTS meta (
          key TEXT PRIMARY KEY,
          value TEXT NOT NULL
        );

        INSERT OR IGNORE INTO meta (key, value) VALUES ('fencing_epoch', '1000');
        INSERT OR IGNORE INTO meta (key, value) VALUES ('schema_version', '1');

        CREATE TABLE IF NOT EXISTS agents (
          id TEXT PRIMARY KEY,
          name TEXT NOT NULL,
          client TEXT NOT NULL,
          pid INTEGER NOT NULL,
          pid_start_time TEXT NOT NULL,
          pgid INTEGER NOT NULL,
          worktree_path TEXT,
          branch TEXT,
          shadow_tree_sha TEXT,
          status TEXT NOT NULL DEFAULT 'active',
          last_seen_event_id INTEGER NOT NULL DEFAULT 0,
          registered_at INTEGER NOT NULL,
          last_heartbeat_at INTEGER NOT NULL,
          lease_expires_at INTEGER NOT NULL
        );

        CREATE INDEX IF NOT EXISTS idx_agents_status ON agents(status);

        CREATE TABLE IF NOT EXISTS tasks (
          id TEXT PRIMARY KEY,
          title TEXT NOT NULL,
          intent_summary TEXT NOT NULL,
          status TEXT NOT NULL DEFAULT 'queued',
          priority INTEGER NOT NULL DEFAULT 0,
          owner_agent_id TEXT,
          fencing_token INTEGER,
          depends_on_json TEXT NOT NULL DEFAULT '[]',
          scope_globs_json TEXT NOT NULL DEFAULT '[]',
          created_at INTEGER NOT NULL,
          updated_at INTEGER NOT NULL
        );

        CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status, priority DESC);
        CREATE INDEX IF NOT EXISTS idx_tasks_owner ON tasks(owner_agent_id);

        CREATE TABLE IF NOT EXISTS locks (
          id TEXT PRIMARY KEY,
          pattern TEXT NOT NULL,
          lock_type TEXT NOT NULL DEFAULT 'glob',
          mode TEXT NOT NULL DEFAULT 'exclusive',
          owner_agent_id TEXT NOT NULL,
          task_id TEXT,
          fencing_token INTEGER NOT NULL,
          reason TEXT NOT NULL DEFAULT '',
          acquired_at INTEGER NOT NULL,
          expires_at INTEGER NOT NULL
        );

        CREATE INDEX IF NOT EXISTS idx_locks_owner ON locks(owner_agent_id);
        CREATE INDEX IF NOT EXISTS idx_locks_pattern ON locks(pattern);

        CREATE TABLE IF NOT EXISTS file_deps (
          source_file TEXT NOT NULL,
          target_file TEXT NOT NULL,
          imported_symbols_json TEXT NOT NULL DEFAULT '[]',
          file_hash TEXT NOT NULL,
          updated_at INTEGER NOT NULL,
          PRIMARY KEY (source_file, target_file)
        );

        CREATE INDEX IF NOT EXISTS idx_file_deps_target ON file_deps(target_file);

        CREATE TABLE IF NOT EXISTS contracts (
          id TEXT PRIMARY KEY,
          file_path TEXT NOT NULL,
          symbol_name TEXT NOT NULL,
          kind TEXT NOT NULL,
          signature TEXT NOT NULL,
          ast_hash TEXT NOT NULL,
          params_fingerprint TEXT NOT NULL,
          doc_comment TEXT NOT NULL DEFAULT '',
          owner_agent_id TEXT,
          version INTEGER NOT NULL DEFAULT 1,
          is_breaking INTEGER NOT NULL DEFAULT 0,
          updated_at INTEGER NOT NULL,
          UNIQUE(file_path, symbol_name)
        );

        CREATE TABLE IF NOT EXISTS conflicts (
          id TEXT PRIMARY KEY,
          agent_a TEXT NOT NULL,
          agent_b TEXT NOT NULL,
          file_path TEXT NOT NULL,
          severity TEXT NOT NULL,
          details_json TEXT NOT NULL,
          detected_at INTEGER NOT NULL,
          UNIQUE(agent_a, agent_b, file_path)
        );

        CREATE TABLE IF NOT EXISTS merge_queue (
          id TEXT PRIMARY KEY,
          agent_id TEXT NOT NULL,
          branch TEXT NOT NULL,
          worktree_path TEXT,
          status TEXT NOT NULL DEFAULT 'queued',
          fencing_token INTEGER NOT NULL,
          verification_cmd TEXT,
          diagnostics_output TEXT,
          created_at INTEGER NOT NULL,
          updated_at INTEGER NOT NULL
        );

        CREATE TABLE IF NOT EXISTS resources (
          id TEXT PRIMARY KEY,
          type TEXT NOT NULL,
          name TEXT NOT NULL,
          value TEXT NOT NULL,
          owner_agent_id TEXT NOT NULL,
          fencing_token INTEGER NOT NULL,
          queue_json TEXT NOT NULL DEFAULT '[]',
          acquired_at INTEGER NOT NULL,
          expires_at INTEGER NOT NULL,
          UNIQUE(type, name)
        );

        CREATE TABLE IF NOT EXISTS quarantine (
          id TEXT PRIMARY KEY,
          agent_id TEXT NOT NULL,
          command TEXT NOT NULL,
          file_path TEXT NOT NULL,
          patch_path TEXT NOT NULL,
          reason TEXT NOT NULL,
          created_at INTEGER NOT NULL
        );

        CREATE TABLE IF NOT EXISTS events (
          id INTEGER PRIMARY KEY AUTOINCREMENT,
          timestamp INTEGER NOT NULL,
          agent_id TEXT,
          event_type TEXT NOT NULL,
          payload_json TEXT NOT NULL
        );
      `);
      this.db.exec(`
        CREATE TABLE IF NOT EXISTS agent_sessions (
          agent_id TEXT PRIMARY KEY, token_hash TEXT NOT NULL, epoch INTEGER NOT NULL
        );
        CREATE TABLE IF NOT EXISTS mutex_waiters (
          ticket INTEGER PRIMARY KEY AUTOINCREMENT, mutex_name TEXT NOT NULL,
          request_id TEXT NOT NULL, owner_agent_id TEXT NOT NULL, session_epoch INTEGER NOT NULL,
          waiter_pid INTEGER NOT NULL, waiter_start TEXT NOT NULL, expires_at INTEGER NOT NULL,
          UNIQUE(mutex_name, request_id)
        );
        CREATE TABLE IF NOT EXISTS mutex_runs (
          mutex_name TEXT PRIMARY KEY, run_id TEXT NOT NULL UNIQUE, owner_agent_id TEXT NOT NULL,
          session_epoch INTEGER NOT NULL, fencing_token INTEGER NOT NULL,
          supervisor_pid INTEGER NOT NULL, supervisor_start TEXT NOT NULL,
          worker_pid INTEGER, worker_start TEXT
        );
      `);
      this.db.exec(`
        CREATE TABLE IF NOT EXISTS mcp_operations (
          operation_key TEXT PRIMARY KEY, request_hash TEXT NOT NULL,
          agent_id TEXT NOT NULL, session_epoch INTEGER NOT NULL, capability_hash TEXT NOT NULL,
          owner_pid INTEGER NOT NULL, owner_start TEXT NOT NULL,
          result_json TEXT, created_at INTEGER NOT NULL
        );
      `);
      // Optional and additive: older binaries ignore the table and schema stays 3, so mixed-version clients
      // sharing one repository keep working. Readers must tolerate its absence in older snapshots.
      this.db.exec(`
        CREATE TABLE IF NOT EXISTS handoffs (
          id TEXT PRIMARY KEY, task_id TEXT, agent_id TEXT NOT NULL, client TEXT NOT NULL DEFAULT '',
          kind TEXT NOT NULL, source TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '',
          done_json TEXT NOT NULL DEFAULT '[]', remaining_json TEXT NOT NULL DEFAULT '[]',
          learned_json TEXT NOT NULL DEFAULT '[]', failed_json TEXT NOT NULL DEFAULT '[]',
          files_json TEXT NOT NULL DEFAULT '[]', scope_json TEXT NOT NULL DEFAULT '[]',
          branch TEXT, worktree_path TEXT, transcript_ref TEXT, created_at INTEGER NOT NULL
        );
        CREATE INDEX IF NOT EXISTS idx_handoffs_task ON handoffs(task_id);
        CREATE INDEX IF NOT EXISTS idx_handoffs_created ON handoffs(created_at DESC);
      `);
      // Optional and additive, same as handoffs: older binaries ignore the table and schema stays 3.
      // Rows record whether Kith created a worktree or adopted one it must not delete on its own.
      this.db.exec(`
        CREATE TABLE IF NOT EXISTS worktree_registrations (
          agent_id TEXT PRIMARY KEY,
          worktree_path TEXT NOT NULL,
          provenance TEXT NOT NULL,
          source TEXT NOT NULL,
          branch TEXT,
          head TEXT,
          detached INTEGER NOT NULL DEFAULT 0,
          dirty INTEGER NOT NULL DEFAULT 0,
          branch_elsewhere INTEGER NOT NULL DEFAULT 0,
          registered_at INTEGER NOT NULL
        );
      `);
      if (version < 2) {
        // Legacy sessions have no capability. Invalidate coordination ownership, never files.
        this.db.exec(`
          UPDATE tasks SET status='queued', owner_agent_id=NULL, fencing_token=NULL
            WHERE status='active' AND owner_agent_id IN (SELECT id FROM agents);
          DELETE FROM locks;
          DELETE FROM resources;
          DELETE FROM conflicts;
          UPDATE agents SET status='dead' WHERE status='active';
          UPDATE meta SET value='2' WHERE key='schema_version';
        `);
      }
      this.db.exec("UPDATE meta SET value='3' WHERE key='schema_version'");
    });
  }

  /**
   * Executes a synchronous callback inside a `BEGIN IMMEDIATE` transaction
   * with automatic jittered backoff retries if another process temporarily holds the WAL write lock.
   */
  public withTransaction<T>(fn: () => T, maxRetries = 12): T {
    if (this.inTransaction) {
      return fn();
    }

    let attempt = 0;
    let shortenedBusyTimeout = false;
    try {
      while (true) {
        try {
          this.db.exec('BEGIN IMMEDIATE');
          this.inTransaction = true;
          try {
            const result = fn();
            this.db.exec('COMMIT');
            this.inTransaction = false;
            return result;
          } catch (innerErr) {
            try {
              this.db.exec('ROLLBACK');
            } catch {
              // Ignore rollback errors if connection already rolled back
            }
            this.inTransaction = false;
            throw innerErr;
          }
        } catch (err: unknown) {
          this.inTransaction = false;
          if (attempt < maxRetries && isDatabaseLockError(err)) {
            attempt++;
            // BEGIN IMMEDIATE already waited busy_timeout. Further attempts must not
            // each wait that long again: twelve full waits run past three minutes on
            // macOS and the hook never returns. A short retry still catches a lock
            // released as the first wait ended. The short value lasts only for those
            // retries; the connection returns to its normal timeout afterwards.
            if (attempt === 1) {
              try {
                this.db.exec(`PRAGMA busy_timeout = ${RETRY_BUSY_TIMEOUT_MS}`);
                shortenedBusyTimeout = true;
              } catch { /* Keep the previous timeout. */ }
            }
            const sleepMs = Math.min(250, 5 * Math.pow(1.5, attempt) + Math.random() * 10);
            Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, Math.round(sleepMs));
            continue;
          }
          throw err;
        }
      }
    } finally {
      if (shortenedBusyTimeout) {
        try { this.db.exec(`PRAGMA busy_timeout = ${BUSY_TIMEOUT_MS}`); }
        catch { /* Prefer the transaction result when the connection is already unusable. */ }
      }
    }
  }

  /**
   * Atomically increments and returns the next monotonic fencing token.
   */
  public nextFencingToken(): number {
    return this.withTransaction(() => {
      const next = this.currentFencingEpoch() + 1;
      if (!Number.isSafeInteger(next)) throw new Error('Fencing counter exhausted; preserve state before recovery.');
      this.db.prepare("UPDATE meta SET value=? WHERE key='fencing_epoch'").run(String(next));
      return next;
    });
  }

  public currentFencingEpoch(): number {
    return CoordDatabase.fencingEpoch(this.db);
  }

  public static readonly MAX_RETAINED_EVENTS = 10_000;
  private static readonly EVENT_PRUNE_INTERVAL = 250;
  private static readonly MAX_EVENT_PAYLOAD_BYTES = 16_384;
  public static readonly QUICK_CHECK_MAX_BYTES = 4 * 1024 * 1024;
  private prunedEventsThisSession = false;

  public logEvent(
    agentId: string | null,
    eventType: string,
    payload: Record<string, unknown> = {}
  ): number {
    // Envelope fields win over caller payload so events cannot spoof their origin identity.
    const envelope = { event_v: 1, machine_id: this.machineId, repo_id: this.repoId };
    let serialized = JSON.stringify({ ...payload, ...envelope });
    if (serialized.length > CoordDatabase.MAX_EVENT_PAYLOAD_BYTES) {
      serialized = JSON.stringify({
        ...(typeof payload.filePath === 'string' ? { filePath: payload.filePath } : {}),
        truncated: true,
        originalBytes: serialized.length,
        preview: serialized.slice(0, 1024),
        ...envelope,
      });
    }
    const res = this.db
      .prepare(`
        INSERT INTO events (timestamp, agent_id, event_type, payload_json)
        VALUES (?, ?, ?, ?)
      `)
      .run(Date.now(), agentId, eventType, serialized);
    const id = Number(res.lastInsertRowid);
    // Trigger retention statelessly by row id so short-lived CLI hook processes actually prune.
    if (id > CoordDatabase.MAX_RETAINED_EVENTS && id % CoordDatabase.EVENT_PRUNE_INTERVAL === 0) {
      const keepAbove = id - CoordDatabase.MAX_RETAINED_EVENTS;
      try {
        const deleted = this.db.prepare('DELETE FROM events WHERE id <= ?').run(keepAbove);
        if (Number(deleted.changes) > 0) this.prunedEventsThisSession = true;
      } catch { /* best-effort retention */ }
    }
    return id;
  }

  public getEventsSince(sinceId: number, limit = 100): CoordEvent[] {
    const rows = this.db
      .prepare(`
        SELECT id, timestamp, agent_id, event_type, payload_json
        FROM events
        WHERE id > ?
        ORDER BY id ASC
        LIMIT ?
      `)
      .all(sinceId, limit) as Array<{
      id: number;
      timestamp: number;
      agent_id: string | null;
      event_type: string;
      payload_json: string;
    }>;

    return rows.map((r) => {
      let payload: Record<string, unknown> = {};
      try {
        const parsed = JSON.parse(r.payload_json);
        if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
          payload = parsed as Record<string, unknown>;
        }
      } catch { /* corrupt row: preserve event shell */ }
      return {
        id: r.id,
        timestamp: r.timestamp,
        agent_id: r.agent_id,
        event_type: r.event_type,
        payload,
      };
    });
  }

  public close(): void {
    try {
      // Checkpoint and truncate the WAL when no active sessions remain so stale WAL sidecars
      // do not linger on disk between coding sessions.
      if (!this.inTransaction) {
        if (this.prunedEventsThisSession) {
          try {
            this.db.exec('PRAGMA incremental_vacuum(64)');
          } catch {
            // Best-effort freelist reclamation for incremental auto_vacuum databases.
          }
        }
        try {
          const active = this.db
            .prepare("SELECT COUNT(*) AS n FROM agents WHERE status = 'active' AND lease_expires_at > ?")
            .get(Date.now()) as { n?: number } | undefined;
          if ((active?.n ?? 0) === 0) {
            this.db.exec('PRAGMA wal_checkpoint(TRUNCATE)');
          }
        } catch {
          // Best-effort checkpoint; another connection may hold a read lock.
        }
      }
      this.db.close();
    } catch {
      // Ignore already closed
    }
  }
}
