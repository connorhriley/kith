import crypto from 'node:crypto';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import type { DatabaseSync as SqliteDatabaseSync } from 'node:sqlite';
import { KithEngine } from '../core/engine.js';
import { transferWorktreeRegistration } from '../core/worktree-adopt.js';
import { FencingAndAgentManager, idleSessionThresholdMs } from '../core/fencing.js';
import { presenceLastSeenByAgent } from '../core/presence-activity.js';
import { isWithin, physicalPath, type RepositoryLayout } from '../core/repository.js';

/** How long a presence row is kept after that session's own last hook. This is not a coordination lease. */
const PRESENCE_TTL_MS = 12 * 60 * 60 * 1000;
const require = createRequire(import.meta.url);

function openSqlite(filePath: string): SqliteDatabaseSync {
  const { DatabaseSync } = require('node:sqlite') as typeof import('node:sqlite');
  let db: SqliteDatabaseSync;
  try {
    db = new DatabaseSync(filePath, { timeout: 3000 });
  } catch {
    db = new DatabaseSync(filePath);
  }
  db.exec('PRAGMA busy_timeout = 3000;');
  const userVersion = Number(
    (db.prepare('PRAGMA user_version').get() as { user_version?: number } | undefined)?.user_version ?? 0
  );
  if (userVersion >= 2) {
    return db;
  }
  const mode = (db.prepare('PRAGMA journal_mode').get() as { journal_mode?: string } | undefined)?.journal_mode;
  if (mode?.toLowerCase() !== 'wal') {
    db.exec('PRAGMA journal_mode = WAL;');
  }
  const existingCols = db.prepare('PRAGMA table_info(presence)').all() as Array<{ name: string; pk: number }>;
  const pkCount = existingCols.filter((c) => c.pk > 0).length;
  if (existingCols.length > 0 && pkCount < 2) {
    db.exec(`
      BEGIN IMMEDIATE;
      CREATE TABLE presence_v2 (
        session_key TEXT NOT NULL,
        repo_common_dir TEXT NOT NULL,
        checkout_root TEXT NOT NULL,
        client TEXT NOT NULL,
        pid INTEGER NOT NULL,
        touched_files_json TEXT NOT NULL DEFAULT '[]',
        created_at INTEGER NOT NULL,
        last_seen_at INTEGER NOT NULL,
        PRIMARY KEY (repo_common_dir, session_key)
      );
      INSERT OR REPLACE INTO presence_v2 (session_key, repo_common_dir, checkout_root, client, pid, touched_files_json, created_at, last_seen_at)
      SELECT session_key, repo_common_dir, checkout_root, client, pid, touched_files_json, created_at, last_seen_at FROM presence;
      DROP TABLE presence;
      ALTER TABLE presence_v2 RENAME TO presence;
      COMMIT;
    `);
  }
  db.exec(`
    CREATE TABLE IF NOT EXISTS presence (
      session_key TEXT NOT NULL,
      repo_common_dir TEXT NOT NULL,
      checkout_root TEXT NOT NULL,
      client TEXT NOT NULL,
      pid INTEGER NOT NULL,
      touched_files_json TEXT NOT NULL DEFAULT '[]',
      recent_files_json TEXT NOT NULL DEFAULT '[]',
      created_at INTEGER NOT NULL,
      last_seen_at INTEGER NOT NULL,
      PRIMARY KEY (repo_common_dir, session_key)
    );
    CREATE INDEX IF NOT EXISTS idx_presence_repo ON presence(repo_common_dir, last_seen_at);
    CREATE TABLE IF NOT EXISTS capabilities (
      repo_common_dir TEXT NOT NULL,
      session_key TEXT NOT NULL,
      agent_id TEXT NOT NULL,
      session_token TEXT NOT NULL,
      updated_at INTEGER NOT NULL,
      PRIMARY KEY (repo_common_dir, session_key)
    );
  `);
  const colsAfter = db.prepare('PRAGMA table_info(presence)').all() as Array<{ name: string }>;
  if (!colsAfter.some((c) => c.name === 'recent_files_json')) {
    db.exec(`
      ALTER TABLE presence ADD COLUMN recent_files_json TEXT NOT NULL DEFAULT '[]';
      UPDATE presence SET recent_files_json = touched_files_json WHERE recent_files_json = '[]';
    `);
  }
  db.exec('PRAGMA user_version = 2;');
  return db;
}

export interface ActivePresence {
  sessionKey: string;
  agentId: string;
  repoCommonDir: string;
  checkoutRoot: string;
  client: string;
  pid: number;
  touchedFiles: string[];
  recentFiles: string[];
  createdAt: number;
  lastSeenAt: number;
}

export function resolveHomeDir(explicitHome?: string): string {
  const raw = explicitHome || process.env.KITH_HOME || process.env.HOME || os.homedir();
  return physicalPath(raw);
}

export function presenceDbPath(home?: string): string {
  return path.join(resolveHomeDir(home), '.local/share/kith/presence.db');
}

/**
 * Optional child scope for subagent fan-out. When a hook payload (or KITH_AGENT_SCOPE)
 * identifies a subagent/task scope, the session key becomes `client:session_id::scope`,
 * giving each child its own agent identity, capability, presence row, and file leases,
 * so two subagents editing the same file under one parent session conflict like any
 * other pair of writers instead of sharing the parent's identity.
 */
export function extractHookScope(payload?: Record<string, any>): string | null {
  const payloadAgentId =
    typeof payload?.agent_id === 'string' &&
    payload.agent_id.trim() &&
    payload.agent_id.trim() !== (typeof payload?.session_id === 'string' ? payload.session_id.trim() : '')
      ? payload.agent_id.trim()
      : null;
  const raw =
    (typeof process.env.KITH_AGENT_SCOPE === 'string' && process.env.KITH_AGENT_SCOPE.trim()) ||
    (typeof payload?.subagent_id === 'string' && payload.subagent_id.trim()) ||
    (typeof payload?.agent_scope === 'string' && payload.agent_scope.trim()) ||
    payloadAgentId ||
    null;
  if (!raw) return null;
  // Readable slug plus a digest of the raw scope: sanitisation and truncation alone would let
  // distinct scopes ('Sub One!', 'sub-one', a 60-char prefix-sharing id) collapse to one key.
  const rawSlug = raw.trim().toLowerCase().replace(/[^a-z0-9._-]+/g, '-');
  let start = 0;
  let end = rawSlug.length;
  while (start < end && rawSlug.charCodeAt(start) === 45) start++;
  while (end > start && rawSlug.charCodeAt(end - 1) === 45) end--;
  const slug = rawSlug.slice(start, end).slice(0, 32);
  const digest = crypto.createHash('sha256').update(raw.trim()).digest('hex').slice(0, 8);
  return `${slug || 'scope'}-${digest}`;
}

export function extractHookSessionKey(
  client: string | boolean | undefined,
  payload?: Record<string, any>
): string | null {
  if (!payload || typeof payload !== 'object') return null;
  const rawId = typeof payload.session_id === 'string' && payload.session_id.trim()
    ? payload.session_id.trim()
    : typeof payload.conversation_id === 'string' && payload.conversation_id.trim()
      ? payload.conversation_id.trim()
      : null;
  if (!rawId || rawId.length > 200) return null;
  const prefix = typeof client === 'string' && /^[a-z0-9_-]{1,20}$/i.test(client) ? client.toLowerCase() : 'auto';
  // '%' and '::' are escaped so an unscoped id can never contain the '::' scope marker:
  // 'sess::a' and (session 'sess', scope 'a') must not alias the same agent.
  const safeRawId = rawId.replace(/%/g, '%25').replace(/::/g, '%3A%3A');
  const scope = extractHookScope(payload);
  if (!scope) {
    const key = `${prefix}:${safeRawId}`;
    if (key.length <= 200) return key;
    return `${prefix}:${crypto.createHash('sha256').update(safeRawId).digest('hex').slice(0, 24)}`;
  }
  let scopedId = safeRawId;
  if (`${prefix}:${scopedId}::${scope}`.length > 200) {
    scopedId = crypto.createHash('sha256').update(safeRawId).digest('hex').slice(0, 24);
  }
  return `${prefix}:${scopedId}::${scope}`;
}

/** Scoped children are ephemeral: they get the short default lease, not the idle-window lease. */
export function isScopedSessionKey(sessionKey: string): boolean {
  return sessionKey.includes('::');
}

/**
 * Lease written by a session's own hook. Scoped subagents get the short default lease (5 minutes);
 * unscoped sessions cover the idle window (20 minutes by default), not twelve hours.
 * Another session's command does not call this.
 */
export function autoSessionLeaseMs(sessionKey?: string): number {
  if (sessionKey && isScopedSessionKey(sessionKey)) {
    return FencingAndAgentManager.DEFAULT_LEASE_MS;
  }
  return idleSessionThresholdMs();
}

function existingParentDir(targetPath: string): string | null {
  let cur = targetPath;
  while (true) {
    try {
      const stat = fs.statSync(cur);
      return stat.isDirectory() ? cur : path.dirname(cur);
    } catch {
      const next = path.dirname(cur);
      if (next === cur) return null;
      cur = next;
    }
  }
}

function hasGitAncestor(dir: string): boolean {
  let cur = dir;
  while (true) {
    if (fs.existsSync(path.join(cur, '.git'))) return true;
    const next = path.dirname(cur);
    if (next === cur) return false;
    cur = next;
  }
}

export function resolveHookStartDir(
  explicitRepo: string | boolean | undefined,
  payload?: Record<string, any>,
  fallbackCwd = process.cwd()
): string {
  if (typeof explicitRepo === 'string' && explicitRepo.trim()) return path.resolve(explicitRepo);
  let baseCwd = fallbackCwd;
  if (typeof payload?.cwd === 'string' && path.isAbsolute(payload.cwd) && fs.existsSync(payload.cwd)) {
    baseCwd = payload.cwd;
  } else if (Array.isArray(payload?.workspace_roots)) {
    const first = payload.workspace_roots.find((p: unknown) => typeof p === 'string' && path.isAbsolute(p) && fs.existsSync(p));
    if (first) baseCwd = first;
  }

  const input = payload?.tool_input;
  if (input && typeof input === 'object') {
    const rawFile =
      input.file_path ??
      input.notebook_path ??
      input.target_file ??
      input.path ??
      (Array.isArray(input.edits) ? input.edits[0]?.file_path : undefined);
    if (typeof rawFile === 'string' && rawFile.trim()) {
      const resolvedFile = path.isAbsolute(rawFile) ? rawFile : path.resolve(baseCwd, rawFile);
      const dir = existingParentDir(resolvedFile);
      if (dir && hasGitAncestor(dir)) return dir;
    }
    if (typeof input.command === 'string' && input.command.trim()) {
      const cdMatch = /(?:^|[;&|]\s*|\bgit\s+-C\s+|\bcd\s+)(?:['"]([^'"]+)['"]|([^\s;&|'"`]+))/.exec(input.command);
      const rawTarget = cdMatch?.[1] ?? cdMatch?.[2];
      if (rawTarget && !rawTarget.startsWith('-')) {
        const resolvedDir = path.isAbsolute(rawTarget) ? rawTarget : path.resolve(baseCwd, rawTarget);
        const dir = existingParentDir(resolvedDir);
        if (dir && hasGitAncestor(dir)) return dir;
      }
    }
  }

  return baseCwd;
}

interface ProcessEntry {
  ppid: number;
  comm: string;
}

let cachedProcTable: { at: number; map: Map<number, ProcessEntry> } | null = null;
const PROC_TABLE_TTL_MS = 1500;

function readLinuxProcEntry(pid: number): ProcessEntry | null {
  try {
    const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
    const open = stat.indexOf('(');
    const close = stat.lastIndexOf(')');
    if (open < 0 || close <= open) return null;
    const comm = stat.slice(open + 1, close);
    const fields = stat.slice(close + 2).trim().split(/\s+/);
    const ppid = Number(fields[1]);
    return Number.isSafeInteger(ppid) ? { ppid, comm } : null;
  } catch {
    return null;
  }
}

function readPosixProcTable(force = false): Map<number, ProcessEntry> {
  const now = Date.now();
  if (!force && cachedProcTable && now - cachedProcTable.at < PROC_TABLE_TTL_MS) {
    return cachedProcTable.map;
  }
  const map = new Map<number, ProcessEntry>();
  try {
    const out = execFileSync('ps', ['-eo', 'pid=,ppid=,comm='], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
      timeout: 1500,
    });
    for (const rawLine of out.split('\n')) {
      const match = /^\s*(\d+)\s+(\d+)\s+(.+)$/.exec(rawLine);
      if (!match) continue;
      const pid = Number(match[1]);
      const ppid = Number(match[2]);
      if (Number.isSafeInteger(pid) && Number.isSafeInteger(ppid)) {
        map.set(pid, { ppid, comm: match[3].trim() });
      }
    }
  } catch { /* process inspection unavailable */ }
  cachedProcTable = { at: now, map };
  return map;
}

function readProcessEntry(pid: number): ProcessEntry | null {
  if (process.platform === 'win32' || !Number.isSafeInteger(pid) || pid <= 0) return null;
  if (process.platform === 'linux') return readLinuxProcEntry(pid);
  const table = readPosixProcTable(false);
  const found = table.get(pid);
  if (found) return found;
  // Refresh once on miss in case a child process spawned since the last snapshot.
  return readPosixProcTable(true).get(pid) ?? null;
}

/**
 * Hooks are often spawned inside transient `/bin/sh -c` subshells that exit as soon as the
 * hook finishes. Walk past shell wrappers on POSIX so fencing binds to the persistent host PID.
 */
export function resolvePersistentOwnerPid(startPid = process.ppid || process.pid): number {
  if (process.platform === 'win32' || !Number.isSafeInteger(startPid) || startPid <= 1) {
    return startPid > 0 ? startPid : process.pid;
  }
  let current = startPid;
  for (let hop = 0; hop < 4; hop++) {
    const entry = readProcessEntry(current);
    if (!entry) break;
    const base = path.basename(entry.comm).replace(/^-/, '').toLowerCase();
    if (!['sh', 'dash', 'bash', 'zsh', 'ash', 'ksh'].includes(base)) break;
    if (!Number.isSafeInteger(entry.ppid) || entry.ppid <= 1) break;
    current = entry.ppid;
  }
  return current > 0 ? current : process.pid;
}

function withPresenceDb<T>(home: string | undefined, create: boolean, fn: (db: SqliteDatabaseSync) => T): T | null {
  const file = presenceDbPath(home);
  if (!create && !fs.existsSync(file)) return null;
  const dir = path.dirname(file);
  if (create) {
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  }
  if (physicalPath(dir) !== dir) return null;
  if (fs.existsSync(file) && physicalPath(file) !== file) return null;
  const db = openSqlite(file);
  try {
    return fn(db);
  } finally {
    db.close();
  }
}

function rowToPresence(row: Record<string, any>): ActivePresence {
  let touchedFiles: string[] = [];
  let recentFiles: string[] = [];
  try {
    const parsed = JSON.parse(String(row.touched_files_json ?? '[]'));
    if (Array.isArray(parsed)) touchedFiles = parsed.filter((x): x is string => typeof x === 'string');
  } catch { /* ignore malformed json */ }
  try {
    const parsedRecent = JSON.parse(String(row.recent_files_json ?? '[]'));
    if (Array.isArray(parsedRecent)) recentFiles = parsedRecent.filter((x): x is string => typeof x === 'string');
  } catch { /* ignore malformed json */ }
  if (recentFiles.length === 0 && touchedFiles.length > 0) {
    recentFiles = [...touchedFiles];
  }
  const sessionKey = String(row.session_key);
  const client = String(row.client);
  const agentId = typeof row.agent_id === 'string' && row.agent_id
    ? row.agent_id
    : deterministicAgentId(client, sessionKey);
  return {
    sessionKey,
    agentId,
    repoCommonDir: String(row.repo_common_dir),
    checkoutRoot: String(row.checkout_root),
    client,
    pid: Number(row.pid),
    touchedFiles,
    recentFiles,
    createdAt: Number(row.created_at),
    lastSeenAt: Number(row.last_seen_at),
  };
}

function isPidAlive(pid: number): boolean {
  if (!Number.isSafeInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return (err as NodeJS.ErrnoException).code !== 'ESRCH';
  }
}

function pruneDeadPresence(db: SqliteDatabaseSync, now: number, inTransaction = false): void {
  const rows = db.prepare('SELECT session_key, repo_common_dir, pid, last_seen_at FROM presence').all() as Array<{
    session_key: string;
    repo_common_dir: string;
    pid: number;
    last_seen_at: number;
  }>;
  const deadKeys: string[] = [];
  const expiredPairs: Array<{ repoCommonDir: string; sessionKey: string }> = [];
  for (const row of rows) {
    if (!isPidAlive(row.pid)) {
      deadKeys.push(row.session_key);
    } else {
      const ttl = isScopedSessionKey(row.session_key) ? FencingAndAgentManager.DEFAULT_LEASE_MS : PRESENCE_TTL_MS;
      if (row.last_seen_at < now - ttl) {
        expiredPairs.push({ repoCommonDir: row.repo_common_dir, sessionKey: row.session_key });
      }
    }
  }
  const hasOrphanCap = Boolean(db.prepare(`
    SELECT 1 FROM capabilities
    WHERE updated_at < CASE WHEN session_key LIKE '%::%' THEN ? ELSE ? END
      AND NOT EXISTS (
        SELECT 1 FROM presence p
        WHERE p.repo_common_dir = capabilities.repo_common_dir
          AND p.session_key = capabilities.session_key
      )
    LIMIT 1
  `).get(now - FencingAndAgentManager.DEFAULT_LEASE_MS, now - PRESENCE_TTL_MS));
  if (!deadKeys.length && !expiredPairs.length && !hasOrphanCap) return;
  const runDeletes = () => {
    for (const key of deadKeys) {
      db.prepare('DELETE FROM presence WHERE session_key = ?').run(key);
      db.prepare('DELETE FROM capabilities WHERE session_key = ?').run(key);
    }
    for (const pair of expiredPairs) {
      db.prepare('DELETE FROM presence WHERE repo_common_dir = ? AND session_key = ?').run(pair.repoCommonDir, pair.sessionKey);
      db.prepare('DELETE FROM capabilities WHERE repo_common_dir = ? AND session_key = ?').run(pair.repoCommonDir, pair.sessionKey);
    }
    if (hasOrphanCap) {
      db.prepare(`
        DELETE FROM capabilities
        WHERE updated_at < CASE WHEN session_key LIKE '%::%' THEN ? ELSE ? END
          AND NOT EXISTS (
            SELECT 1 FROM presence p
            WHERE p.repo_common_dir = capabilities.repo_common_dir
              AND p.session_key = capabilities.session_key
          )
      `).run(now - FencingAndAgentManager.DEFAULT_LEASE_MS, now - PRESENCE_TTL_MS);
    }
  };
  if (inTransaction) {
    runDeletes();
    return;
  }
  db.exec('BEGIN IMMEDIATE');
  try {
    runDeletes();
    db.exec('COMMIT');
  } catch (err) {
    try { db.exec('ROLLBACK'); } catch { /* ignore */ }
    throw err;
  }
}

export function recordPresence(
  home: string | undefined,
  params: {
    sessionKey: string;
    repoCommonDir: string;
    checkoutRoot: string;
    client: string;
    pid: number;
    filePath?: string;
    clearTouchedFiles?: boolean;
  }
): ActivePresence[] {
  const now = Date.now();
  return withPresenceDb(home, true, (db) => {
    db.exec('BEGIN IMMEDIATE');
    try {
      pruneDeadPresence(db, now, true);
      const existing = db.prepare('SELECT touched_files_json, recent_files_json, created_at FROM presence WHERE repo_common_dir = ? AND session_key = ?')
        .get(params.repoCommonDir, params.sessionKey) as { touched_files_json?: string; recent_files_json?: string; created_at?: number } | undefined;
      let touched: string[] = [];
      let recent: string[] = [];
      if (!params.clearTouchedFiles && existing?.touched_files_json) {
        try {
          const parsed = JSON.parse(existing.touched_files_json);
          if (Array.isArray(parsed)) touched = parsed.filter((x): x is string => typeof x === 'string');
        } catch { /* ignore */ }
      }
      const rawRecent = existing?.recent_files_json && existing.recent_files_json !== '[]'
        ? existing.recent_files_json
        : existing?.touched_files_json;
      if (rawRecent) {
        try {
          const parsedRecent = JSON.parse(rawRecent);
          if (Array.isArray(parsedRecent)) recent = parsedRecent.filter((x): x is string => typeof x === 'string');
        } catch { /* ignore */ }
      }
      if (params.filePath) {
        touched = [params.filePath, ...touched.filter(f => f !== params.filePath)].slice(0, 50);
        recent = [params.filePath, ...recent.filter(f => f !== params.filePath)].slice(0, 10);
      }
      db.prepare(`
        INSERT INTO presence (session_key, repo_common_dir, checkout_root, client, pid, touched_files_json, recent_files_json, created_at, last_seen_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(repo_common_dir, session_key) DO UPDATE SET
          checkout_root = excluded.checkout_root,
          client = excluded.client,
          pid = excluded.pid,
          touched_files_json = excluded.touched_files_json,
          recent_files_json = excluded.recent_files_json,
          last_seen_at = excluded.last_seen_at
      `).run(
        params.sessionKey,
        params.repoCommonDir,
        params.checkoutRoot,
        params.client,
        params.pid,
        JSON.stringify(touched),
        JSON.stringify(recent),
        existing?.created_at ?? now,
        now
      );
      db.exec('COMMIT');
    } catch (err) {
      try { db.exec('ROLLBACK'); } catch { /* ignore */ }
      throw err;
    }
    const rows = db.prepare(`
      SELECT p.*, c.agent_id
      FROM presence p
      LEFT JOIN capabilities c
        ON c.repo_common_dir = p.repo_common_dir AND c.session_key = p.session_key
      WHERE p.repo_common_dir = ?
      ORDER BY p.created_at
    `).all(params.repoCommonDir) as Array<Record<string, any>>;
    return rows.map(rowToPresence);
  }) ?? [];
}

export { presenceLastSeenByAgent };

export function listRepoPresence(home: string | undefined, repoCommonDir: string): ActivePresence[] {
  const now = Date.now();
  return withPresenceDb(home, false, (db) => {
    pruneDeadPresence(db, now);
    const rows = db.prepare(`
      SELECT p.*, c.agent_id
      FROM presence p
      LEFT JOIN capabilities c
        ON c.repo_common_dir = p.repo_common_dir AND c.session_key = p.session_key
      WHERE p.repo_common_dir = ?
      ORDER BY p.created_at
    `).all(repoCommonDir) as Array<Record<string, any>>;
    return rows.map(rowToPresence);
  }) ?? [];
}

export function listSessionPresence(home: string | undefined, sessionKey: string): ActivePresence[] {
  const now = Date.now();
  return withPresenceDb(home, false, (db) => {
    pruneDeadPresence(db, now);
    const rows = db.prepare(`
      SELECT p.*, c.agent_id
      FROM presence p
      LEFT JOIN capabilities c
        ON c.repo_common_dir = p.repo_common_dir AND c.session_key = p.session_key
      WHERE p.session_key = ?
      ORDER BY p.last_seen_at DESC
    `).all(sessionKey) as Array<Record<string, any>>;
    return rows.map(rowToPresence);
  }) ?? [];
}

export function getAutoCapability(
  home: string | undefined,
  repoCommonDir: string,
  sessionKey: string
): { agentId: string; sessionToken: string } | null {
  return withPresenceDb(home, false, (db) => {
    const row = db.prepare('SELECT agent_id, session_token FROM capabilities WHERE repo_common_dir = ? AND session_key = ?')
      .get(repoCommonDir, sessionKey) as { agent_id: string; session_token: string } | undefined;
    return row ? { agentId: row.agent_id, sessionToken: row.session_token } : null;
  });
}

export function clearPresenceAndCapability(
  home: string | undefined,
  sessionKey: string,
  repoCommonDir?: string
): void {
  withPresenceDb(home, false, (db) => {
    if (repoCommonDir) {
      db.prepare('DELETE FROM presence WHERE repo_common_dir = ? AND session_key = ?').run(repoCommonDir, sessionKey);
      db.prepare('DELETE FROM capabilities WHERE repo_common_dir = ? AND session_key = ?').run(repoCommonDir, sessionKey);
    } else {
      db.prepare('DELETE FROM presence WHERE session_key = ?').run(sessionKey);
      db.prepare('DELETE FROM capabilities WHERE session_key = ?').run(sessionKey);
    }
  });
}

/**
 * Scoped children (`client:session_id::scope`) share the parent session's checkout. Inherit the
 * parent's worktree binding so file paths normalize identically for lock comparison; the child
 * keeps its own agent row, session, and leases but never takes over the worktree registration.
 */
function scopedKeyBelongsToParent(childKey: string, parentKey: string): boolean {
  if (!isScopedSessionKey(childKey)) return false;
  if (childKey.startsWith(`${parentKey}::`)) return true;
  const colon = parentKey.indexOf(':');
  if (colon <= 0) return false;
  const prefix = parentKey.slice(0, colon);
  const rawParentId = parentKey.slice(colon + 1);
  const hashed = `${prefix}:${crypto.createHash('sha256').update(rawParentId).digest('hex').slice(0, 24)}`;
  return childKey.startsWith(`${hashed}::`);
}

function inheritScopedWorktree(
  home: string | undefined,
  engine: KithEngine,
  repoCommonDir: string,
  sessionKey: string,
  childAgentId: string
): void {
  const cut = sessionKey.indexOf('::');
  if (cut <= 0) return;
  const directParentKey = sessionKey.slice(0, cut);
  let parentCap = getAutoCapability(home, repoCommonDir, directParentKey);
  if (!parentCap) {
    // Handle long parent session IDs (160-200 chars) whose scoped child hashed the id portion.
    const caps = loadCapMap(home, repoCommonDir);
    for (const [key, cap] of caps) {
      if (!isScopedSessionKey(key) && scopedKeyBelongsToParent(sessionKey, key)) {
        parentCap = cap;
        break;
      }
    }
  }
  if (!parentCap || parentCap.agentId === childAgentId) return;
  const parent = engine.fencing.getAgent(parentCap.agentId);
  const child = engine.fencing.getAgent(childAgentId);
  if (!parent?.worktree_path || child?.worktree_path) return;
  engine.coordDb.db.prepare('UPDATE agents SET worktree_path = ?, branch = ? WHERE id = ?')
    .run(parent.worktree_path, parent.branch, childAgentId);
}

function deterministicAgentId(client: string, sessionKey: string): string {
  const cleanClient = client.replace(/[^a-zA-Z0-9_-]/g, '').toLowerCase() || 'agent';
  const hash = crypto.createHash('sha1').update(sessionKey).digest('hex').slice(0, 8);
  return `auto-${cleanClient}-${hash}`;
}

function loadCapMap(home: string | undefined, repoCommonDir: string): Map<string, { agentId: string; sessionToken: string }> {
  return withPresenceDb(home, false, (db) => {
    const rows = db.prepare('SELECT session_key, agent_id, session_token FROM capabilities WHERE repo_common_dir = ?')
      .all(repoCommonDir) as Array<{ session_key: string; agent_id: string; session_token: string }>;
    return new Map(rows.map(r => [r.session_key, { agentId: r.agent_id, sessionToken: r.session_token }]));
  }) ?? new Map();
}

function saveCap(home: string | undefined, repoCommonDir: string, sessionKey: string, agentId: string, sessionToken: string): void {
  withPresenceDb(home, true, (db) => {
    db.prepare(`
      INSERT OR REPLACE INTO capabilities (repo_common_dir, session_key, agent_id, session_token, updated_at)
      VALUES (?, ?, ?, ?, ?)
    `).run(repoCommonDir, sessionKey, agentId, sessionToken, Date.now());
  });
}

/**
 * Hide `.coord/` in Git's repository-local `.git/info/exclude` before auto-promotion
 * creates `.coord/state.db`, so working trees stay clean in `git status`.
 */
export function ensureMachineLocalExclude(layout: RepositoryLayout): void {
  if (!layout.commonGitDir) return;
  try {
    const exclude = path.join(layout.commonGitDir, 'info/exclude');
    const safeDir = physicalPath(path.dirname(exclude));
    if (!isWithin(layout.commonGitDir, safeDir)) return;
    try {
      execFileSync('git', ['check-ignore', '-q', '--', '.coord/state.db'], {
        cwd: layout.checkoutRoot,
        stdio: 'ignore',
      });
      return;
    } catch { /* Not yet ignored by .gitignore or info/exclude. */ }
    const existing = fs.existsSync(exclude) ? fs.readFileSync(exclude, 'utf8') : '';
    if (existing.split(/\r?\n/).some(line => ['.coord/', '/.coord/', '.coord'].includes(line.trim()))) return;
    fs.mkdirSync(path.dirname(exclude), { recursive: true });
    const next = existing + (existing && !existing.endsWith('\n') ? '\n' : '') + '# Kith local state (auto-joined)\n/.coord/\n';
    fs.writeFileSync(exclude, next, 'utf8');
  } catch { /* Non-fatal if Git exclude cannot be updated. */ }
}

export class AutoSessionConflictError extends Error {
  constructor(public readonly sessionKey: string) {
    super(`Auto-session capability conflict for ${sessionKey}`);
    this.name = 'AutoSessionConflictError';
  }
}

export function ancestorChain(pid: number): Set<number> {
  const chain = new Set<number>([pid]);
  if (process.platform === 'win32') return chain;
  let current = pid;
  for (let hop = 0; hop < 16; hop++) {
    const entry = readProcessEntry(current);
    if (!entry) break;
    const parentPid = entry.ppid;
    if (!Number.isSafeInteger(parentPid) || parentPid <= 1 || chain.has(parentPid)) break;
    chain.add(parentPid);
    current = parentPid;
  }
  return chain;
}

export function ownedByCaller(agentPid: number, callerPid: number): boolean {
  if (agentPid === callerPid) return true;
  if (process.platform === 'win32' || agentPid <= 1 || callerPid <= 1) return false;
  return ancestorChain(callerPid).has(agentPid) || ancestorChain(agentPid).has(callerPid);
}

/**
 * Pair a live agent with its presence row by exact `agentId` first.
 * Falls back to PID/process-tree matching only when the match is strictly 1-to-1
 * (one unscoped agent and one unscoped presence row sharing that process), so
 * multi-session hosts like Claude Desktop never cross-contaminate sibling files.
 */
export function matchPresenceForAgent<
  P extends { agentId?: string | null; sessionKey?: string; pid?: number | null }
>(
  agent: { id: string; pid?: number | null; ephemeral?: boolean },
  peers: P[],
  allUnscopedAgents: Array<{ id: string; pid?: number | null }>
): P | undefined {
  const exact = peers.find((p) => p.agentId && p.agentId === agent.id);
  if (exact) return exact;
  if (agent.ephemeral || typeof agent.pid !== 'number') return undefined;
  const agentPid = agent.pid;
  const matchingPeers = peers.filter(
    (p) =>
      !(typeof p.sessionKey === 'string' && isScopedSessionKey(p.sessionKey)) &&
      typeof p.pid === 'number' &&
      (p.pid === agentPid || ownedByCaller(agentPid, p.pid))
  );
  if (matchingPeers.length !== 1) return undefined;
  const matchingPeer = matchingPeers[0]!;
  if (matchingPeer.agentId && matchingPeer.agentId !== agent.id) return undefined;
  const matchingPeerPid = matchingPeer.pid!;
  const matchingAgents = allUnscopedAgents.filter(
    (a) => typeof a.pid === 'number' && (a.pid === matchingPeerPid || ownedByCaller(a.pid, matchingPeerPid))
  );
  return matchingAgents.length === 1 ? matchingPeer : undefined;
}

/**
 * True when an unpromoted presence row is unambiguously already represented by an active agent.
 * Exact `agentId` / `autoId` match always wins; PID fallback only applies when both sides
 * are strictly 1-to-1 unscoped on that process, so sibling sessions sharing a host PID stay visible.
 */
export function isPresenceRepresentedByAgent(
  peer: { agentId?: string | null; sessionKey?: string; client?: string; pid?: number | null },
  activeAgentIds: ReadonlySet<string>,
  unscopedActiveAgents: Array<{ id: string; pid?: number | null }>,
  allPeers: Array<{ agentId?: string | null; sessionKey?: string; pid?: number | null }>
): boolean {
  if (peer.agentId && activeAgentIds.has(peer.agentId)) return true;
  if (peer.client && peer.sessionKey) {
    const autoId = deterministicAgentId(peer.client, peer.sessionKey);
    if (activeAgentIds.has(autoId)) return true;
  }
  const scoped = typeof peer.sessionKey === 'string' && isScopedSessionKey(peer.sessionKey);
  if (scoped || typeof peer.pid !== 'number' || peer.agentId) return false;
  const peerPid = peer.pid;
  const matchingPeers = allPeers.filter(
    (p) =>
      !(typeof p.sessionKey === 'string' && isScopedSessionKey(p.sessionKey)) &&
      typeof p.pid === 'number' &&
      (p.pid === peerPid || ownedByCaller(p.pid, peerPid))
  );
  if (matchingPeers.length !== 1) return false;
  const matchingAgents = unscopedActiveAgents.filter(
    (a) => typeof a.pid === 'number' && (a.pid === peerPid || ownedByCaller(a.pid, peerPid))
  );
  return matchingAgents.length === 1;
}

/** A concurrent hook of the same session may have registered since our capability read. */
function resumeFresh(
  home: string | undefined,
  engine: KithEngine,
  repoCommonDir: string,
  sessionKey: string,
  renewLease: boolean,
) {
  const cap = loadCapMap(home, repoCommonDir).get(sessionKey);
  if (!cap) return null;
  try {
    engine.fencing.resumeSession(cap.agentId, cap.sessionToken);
    // Heartbeat is this session's own activity. A peer sweep must not renew it.
    if (renewLease) engine.fencing.heartbeat(cap.agentId, autoSessionLeaseMs(sessionKey));
    return { ...cap, newlyJoined: false };
  } catch { return null; }
}

function registerOrResumeAgent(
  home: string | undefined,
  engine: KithEngine,
  existingCaps: Map<string, { agentId: string; sessionToken: string }>,
  params: { repoCommonDir: string; sessionKey: string; client: string; pid: number },
  options: { renewLease?: boolean; activityAt?: number } = {},
): { agentId: string; sessionToken: string; newlyJoined: boolean } | null {
  const renewLease = options.renewLease !== false;
  const existingCap = existingCaps.get(params.sessionKey);
  const leaseMs = autoSessionLeaseMs(params.sessionKey);
  if (existingCap) {
    try {
      engine.fencing.resumeSession(existingCap.agentId, existingCap.sessionToken);
      if (renewLease) engine.fencing.heartbeat(existingCap.agentId, leaseMs);
      return { ...existingCap, newlyJoined: false };
    } catch {
      const current = engine.fencing.getAgent(existingCap.agentId);
      if (current?.status === 'active' && current.lease_expires_at > Date.now() &&
          FencingAndAgentManager.isProcessAlive(current.pid, current.pid_start_time)) {
        const fresh = resumeFresh(home, engine, params.repoCommonDir, params.sessionKey, renewLease);
        if (fresh) return fresh;
        if (!ownedByCaller(current.pid, params.pid)) return null;
        engine.fencing.forceReclaimAgent(current.id, 'auto_session_token_lost');
      }
    }
  }
  const agentId = deterministicAgentId(params.client, params.sessionKey);
  const current = engine.fencing.getAgent(agentId);
  if (current?.status === 'active' && current.lease_expires_at > Date.now() &&
      FencingAndAgentManager.isProcessAlive(current.pid, current.pid_start_time)) {
    // Same owner process tree, token unknown to us: the session is ours, so take it over rather
    // than blocking every command it runs. A different live owner still stays a conflict.
    const fresh = resumeFresh(home, engine, params.repoCommonDir, params.sessionKey, renewLease);
    if (fresh) return fresh;
    if (!ownedByCaller(current.pid, params.pid)) return null;
    engine.fencing.forceReclaimAgent(agentId, 'auto_session_token_lost');
  }
  const reg = engine.fencing.registerAgent({
    id: agentId,
    client: params.client,
    pid: params.pid,
    leaseDurationMs: leaseMs,
    ephemeral: isScopedSessionKey(params.sessionKey),
  });
  // A peer registered from someone else's hook keeps the peer's own last-seen time.
  if (!renewLease && options.activityAt != null) {
    const at = options.activityAt;
    engine.coordDb.db.prepare('UPDATE agents SET last_heartbeat_at=?, lease_expires_at=? WHERE id=?')
      .run(at, at + leaseMs, reg.agent.id);
  }
  saveCap(home, params.repoCommonDir, params.sessionKey, agentId, reg.sessionToken);
  return { agentId, sessionToken: reg.sessionToken, newlyJoined: true };
}

/**
 * When an agent registers via MCP (`kith_begin_work` / `kith_work`), bind its capability to
 * the parent client's auto-hook session in `presence.db` (if present) and reclaim any stale
 * `auto-*` agent for that session so hooks and MCP share one identity and conflict state is cleared.
 */
export function bindMcpSessionToAutoPresence(
  home: string | undefined,
  engine: KithEngine,
  params: { repoCommonDir: string | null; mcpPid?: number; agentId: string; sessionToken: string }
): void {
  if (!params.repoCommonDir) return;
  try {
    const ancestors = ancestorChain(params.mcpPid ?? process.pid);
    const peers = listRepoPresence(home, params.repoCommonDir).filter(p => ancestors.has(p.pid));
    // Scoped subagent rows share the parent's owner pid; only the unscoped parent session is a
    // valid MCP bind target. Never hijack a scoped subagent's locks/capability onto the parent.
    const unscoped = peers.filter(p => !isScopedSessionKey(p.sessionKey));
    if (unscoped.length !== 1) return;
    const match = unscoped[0];
    const caps = loadCapMap(home, params.repoCommonDir);
    const prevCap = caps.get(match.sessionKey);
    const autoId = deterministicAgentId(match.client, match.sessionKey);
    for (const staleId of new Set([prevCap?.agentId, autoId])) {
      if (!staleId || staleId === params.agentId) continue;
      const staleAgent = engine.fencing.getAgent(staleId);
      if (!staleAgent || staleAgent.status !== 'active') continue;
      if (!ownedByCaller(staleAgent.pid, match.pid)) continue;
      engine.coordDb.withTransaction(() => {
        engine.coordDb.db.prepare('DELETE FROM locks WHERE owner_agent_id = ? AND pattern IN (SELECT pattern FROM locks WHERE owner_agent_id = ?)').run(staleId, params.agentId);
        engine.coordDb.db.prepare('UPDATE locks SET owner_agent_id = ? WHERE owner_agent_id = ?').run(params.agentId, staleId);
        // The Claude Code plugin hook adopts onto the auto-session. The MCP agent is the same session afterwards.
        transferWorktreeRegistration(engine.coordDb, staleId, params.agentId);
      });
      engine.fencing.forceReclaimAgent(staleId, 'promoted_to_mcp_session');
    }
    saveCap(home, params.repoCommonDir, match.sessionKey, params.agentId, params.sessionToken);
  } catch { /* Non-fatal if presence.db is not in use. */ }
}

/**
 * Ensure the active hook session (and any unpromoted live peers in `presence.db`)
 * hold real Kith capabilities and retrospective file locks on files already touched solo.
 */
export function promoteAutoSession(
  home: string | undefined,
  engine: KithEngine,
  params: {
    repoCommonDir: string;
    sessionKey: string;
    client: string;
    pid: number;
    peers: ActivePresence[];
    pendingFile?: string;
  }
): { agentId: string; sessionToken: string; newlyJoined: boolean } {
  engine.fencing.reapDeadAgents();
  const existingCaps = loadCapMap(home, params.repoCommonDir);
  const self = registerOrResumeAgent(home, engine, existingCaps, {
    repoCommonDir: params.repoCommonDir,
    sessionKey: params.sessionKey,
    client: params.client,
    pid: params.pid,
  });
  if (!self) {
    throw new AutoSessionConflictError(params.sessionKey);
  }
  inheritScopedWorktree(home, engine, params.repoCommonDir, params.sessionKey, self.agentId);

  const now = Date.now();
  for (const peer of params.peers) {
    if (peer.sessionKey === params.sessionKey) continue;
    if (!Number.isSafeInteger(peer.pid) || peer.pid <= 0) continue;
    // A desktop process can sit idle for hours. Its pid being alive is not a reason to
    // register it or refresh its heartbeat from this hook.
    if (now - peer.lastSeenAt >= idleSessionThresholdMs()) continue;
    try {
      process.kill(peer.pid, 0);
    } catch {
      continue;
    }
    try {
      const peerSession = registerOrResumeAgent(home, engine, existingCaps, {
        repoCommonDir: params.repoCommonDir,
        sessionKey: peer.sessionKey,
        client: peer.client,
        pid: peer.pid,
      }, { renewLease: false, activityAt: peer.lastSeenAt });
      if (peerSession) {
        inheritScopedWorktree(home, engine, params.repoCommonDir, peer.sessionKey, peerSession.agentId);
      }
      if (peerSession && peer.touchedFiles.length) {
        // Only lock solo-touched files that the peer does not already actively hold.
        // Re-locking every peer's touched files on every hook call turns N active sessions
        // into O(N^2) serialized SQLite write locks and tens of thousands of duplicate events.
        const heldRows = engine.coordDb.db
          .prepare('SELECT pattern FROM locks WHERE owner_agent_id = ? AND expires_at > ?')
          .all(peerSession.agentId, now + 60_000) as Array<{ pattern: string }>;
        const heldPatterns = new Set(heldRows.map((r) => (r.pattern.startsWith('file:') ? r.pattern.slice(5) : r.pattern)));
        const missingFiles = peer.touchedFiles.filter((file) => !heldPatterns.has(file));
        if (missingFiles.length) {
          engine.locks.acquireLocks({
            agentId: peerSession.agentId,
            patterns: missingFiles,
            lockType: 'file',
            reason: `Auto-locked from earlier solo edit (${peer.client})`,
          });
        }
      }
    } catch { /* Best effort for sibling peers whose PID may not be inspectable. */ }
  }
  // Re-check worktree inheritance in case the parent session was promoted from `params.peers`.
  inheritScopedWorktree(home, engine, params.repoCommonDir, params.sessionKey, self.agentId);

  const selfPresence = params.peers.find(p => p.sessionKey === params.sessionKey);
  const earlierSelfFiles = (selfPresence?.touchedFiles ?? []).filter(f => f !== params.pendingFile);
  if (self.newlyJoined && earlierSelfFiles.length) {
    try {
      engine.locks.acquireLocks({
        agentId: self.agentId,
        patterns: earlierSelfFiles,
        lockType: 'file',
        reason: `Auto-locked from earlier solo edit (${params.client})`,
      });
    } catch { /* Best effort if a peer already claimed one of the files. */ }
  }

  // Switch default capabilities back to caller before exiting helper.
  engine.fencing.resumeSession(self.agentId, self.sessionToken);
  return self;
}

export class SessionClearError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'SessionClearError';
  }
}

/**
 * Operator escape hatch behind `kith session clear`: forget an auto-session's capability and
 * presence, release its claims, and delete conflicts recorded against it (or every conflict).
 * `target` is a session key (`claude:<id>`), an agent id (`auto-claude-1a2b3c4d`), or omitted
 * to clear conflicts only.
 *
 * Another agent may reap a session that is idle (no claims, locks, resources, or worktree, and
 * no recent activity of its own). A session that still holds live work is refused. `--force`
 * is the person override.
 */
export function clearAutoSession(
  home: string | undefined,
  engine: KithEngine,
  params: { repoCommonDir: string; target?: string; conflictsOnly?: boolean; force?: boolean; callerAgentId?: string }
): { agentId: string | null; reclaimed: boolean; conflictsCleared: number } {
  let agentId: string | null = null;
  let idle = false;
  let agentIdsToReclaim: string[] = [];
  if (params.target) {
    const caps = loadCapMap(home, params.repoCommonDir);
    const presenceRows = listRepoPresence(home, params.repoCommonDir);
    const bySession = caps.get(params.target);
    const byPresence = presenceRows.find(p => p.sessionKey === params.target);
    agentId = bySession?.agentId
      ?? byPresence?.agentId
      ?? (engine.fencing.getAgent(params.target) ? params.target : null);
    if (!agentId) {
      const m = /^([a-z0-9_-]+):/i.exec(params.target);
      if (m) agentId = deterministicAgentId(m[1], params.target);
    }
    const targetBefore = agentId ? engine.fencing.getAgent(agentId) : null;
    // Read idleness before presence is deleted. A stale presence row is what shows that a
    // fresh heartbeat was not this session's own activity.
    idle = targetBefore ? engine.fencing.isIdleSession(targetBefore) : false;
    const clearingAnother = Boolean(params.callerAgentId && agentId && params.callerAgentId !== agentId);
    if (clearingAnother && !params.conflictsOnly && !params.force && targetBefore?.status === 'active') {
      const refusal = engine.fencing.sessionClearRefusal(targetBefore);
      if (refusal) throw new SessionClearError(refusal);
    }
    // Resolve canonical parent session key(s) whether the user passed a session key OR an agent id.
    const matchedKeys = new Set<string>([params.target]);
    for (const [key, cap] of caps) {
      if (key === params.target || (agentId && cap.agentId === agentId)) matchedKeys.add(key);
    }
    for (const row of presenceRows) {
      if (row.sessionKey === params.target || (agentId && row.agentId === agentId)) matchedKeys.add(row.sessionKey);
    }
    const familyKeys = new Set<string>(matchedKeys);
    const familyAgentIds = new Set<string>(agentId ? [agentId] : []);
    for (const [key, cap] of caps) {
      if (familyKeys.has(key) || [...matchedKeys].some(parent => scopedKeyBelongsToParent(key, parent))) {
        familyKeys.add(key);
        familyAgentIds.add(cap.agentId);
      }
    }
    for (const row of presenceRows) {
      if (familyKeys.has(row.sessionKey) || [...matchedKeys].some(parent => scopedKeyBelongsToParent(row.sessionKey, parent))) {
        familyKeys.add(row.sessionKey);
        familyAgentIds.add(row.agentId);
      }
    }
    for (const key of familyKeys) {
      clearPresenceAndCapability(home, key, params.repoCommonDir);
    }
    agentIdsToReclaim = [...familyAgentIds];
  }

  let conflictsCleared = 0;
  if (!params.target || params.conflictsOnly) {
    conflictsCleared = engine.fencing.clearConflicts(undefined);
  } else if (agentIdsToReclaim.length) {
    for (const id of agentIdsToReclaim) {
      conflictsCleared += engine.fencing.clearConflicts(id);
    }
  }
  let reclaimed = false;
  if (!params.conflictsOnly && agentIdsToReclaim.length) {
    const reason = params.force ? 'forced_clear' : idle ? 'idle_session_reaped' : 'manual_clear';
    reclaimed = agentIdsToReclaim.map(id => engine.fencing.forceReclaimAgent(id, reason)).some(Boolean);
    if (reclaimed && agentId) {
      engine.coordDb.logEvent(params.callerAgentId ?? null, 'session_reaped', {
        target: agentId,
        reason: params.force ? 'forced' : idle ? 'idle' : 'manual',
        caller: params.callerAgentId ?? null,
      });
    }
  }
  return { agentId, reclaimed, conflictsCleared };
}
