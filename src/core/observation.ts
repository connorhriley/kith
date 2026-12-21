import { KITH_PROTOCOL_VERSION } from '../version.js';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import type { DatabaseSync as Database } from 'node:sqlite';
import { isScopedSessionKey, listRepoPresence, ownedByCaller } from '../cli/auto-session.js';
import { CoordDatabase, sqliteDatabase, type CoordEvent } from './db.js';
import { detectCloudSyncProvider, discoverRepository, isWithin, physicalPath, type RepositoryLayout } from './repository.js';
import { findCloudSyncConflictSidecars } from './repair.js';
import { FencingAndAgentManager, type AgentRecord } from './fencing.js';
import { observeWorkspaces } from './workspace-observation.js';
import { LockEngine } from './locks.js';
import { HANDOFF_SELECT, rowToHandoff, type HandoffRecord } from './handoff-store.js';
import { workflowModeFrom, type WorkflowMode } from './mode.js';
import { registrationFromRow, type WorktreeRegistration } from './worktree-adopt.js';
import { buildBrief, type Brief } from './brief.js';
import { createOwnedTempDir, removeOwnedTempDir, snapshotCoordinationDatabase, sweepStaleKithTempDirsOnce } from './temp-dirs.js';

export function extractRecentAgentFiles(
  rows: Array<{ agent_id: string; event_type: string; payload_json: string }>
): Record<string, string[]> {
  const result: Record<string, string[]> = {};
  for (const row of rows) {
    const agentId = row.agent_id;
    if (!agentId) continue;
    let payload: Record<string, any>;
    try {
      payload = JSON.parse(String(row.payload_json ?? '{}')) as Record<string, any>;
    } catch {
      continue;
    }
    const candidates: string[] = [];
    if (typeof payload.filePath === 'string' && payload.filePath) {
      candidates.push(payload.filePath);
    }
    if (Array.isArray(payload.patterns)) {
      for (const p of payload.patterns) {
        if (typeof p === 'string' && p) candidates.push(p);
      }
    }
    const current = result[agentId] ?? (result[agentId] = []);
    for (const raw of candidates) {
      const cleaned = raw.startsWith('file:') ? raw.slice(5) : raw;
      if (!cleaned || cleaned.includes('*') || current.includes(cleaned)) continue;
      current.push(cleaned);
      if (current.length >= 5) break;
    }
  }
  return result;
}

/** Bound single event payloads so one verbose merge/verification record cannot dominate a status snapshot. */
function capEventPayloadStrings(value: unknown, depth = 0): unknown {
  if (typeof value === 'string') {
    return value.length > 1200 ? `${value.slice(0, 1200)}…[${value.length - 1200} more chars]` : value;
  }
  if (depth > 4 || value === null || typeof value !== 'object') return value;
  if (Array.isArray(value)) return value.map(item => capEventPayloadStrings(item, depth + 1));
  return Object.fromEntries(Object.entries(value as Record<string, unknown>).map(([k, v]) => [k, capEventPayloadStrings(v, depth + 1)]));
}

function safeParseJsonObject(raw: unknown): Record<string, unknown> {
  try {
    const parsed = JSON.parse(String(raw ?? '{}'));
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
  } catch { /* corrupt row: keep the shell */ }
  return {};
}

type SnapshotOutcome<T> =
  | { state: 'missing'; layout: RepositoryLayout; observedAt: number }
  | { state: 'ready'; layout: RepositoryLayout; observedAt: number; schemaVersion: number; value: T }
  | { state: 'unavailable'; layout: RepositoryLayout; observedAt: number; error: string };

/**
 * Copies a consistent stopped-state set (`state.db` + WAL/SHM/journal sidecars) into a private
 * scratch directory before opening SQLite read-only, so even SHM reconstruction cannot touch
 * original recovery files.
 */
function withReadOnlySnapshot<T>(
  directory: string,
  reader: (ctx: { db: Database; layout: RepositoryLayout; observedAt: number; schemaVersion: number }) => T
): SnapshotOutcome<T> {
  sweepStaleKithTempDirsOnce();
  const layout = discoverRepository(directory);
  const observedAt = Date.now();
  let scratch: string | undefined;
  let db: Database | undefined;
  try {
    const file = path.join(layout.coordDir, 'state.db');
    if (physicalPath(layout.coordDir) !== layout.coordDir || physicalPath(file) !== file) {
      throw new Error('Coordination state must not be a symlink');
    }
    if (!layout.externalState) {
      for (let current = fs.realpathSync.native(directory); isWithin(layout.checkoutRoot, current); current = path.dirname(current)) {
        const local = path.join(current, '.coord');
        if (local !== layout.coordDir && fs.existsSync(path.join(local, 'state.db'))) {
          throw new Error(`Legacy independent state at ${local}; preserve it before consolidation`);
        }
        if (current === layout.checkoutRoot) break;
      }
    }
    if (!fs.existsSync(file)) {
      if (
        ['setup.lock', 'merge-train.lock'].some(name => fs.existsSync(path.join(layout.coordDir, name))) ||
        ['-wal', '-shm', '-journal'].some(s => fs.existsSync(file + s)) ||
        ['worktrees', 'quarantine', 'snapshots', 'shadow-index', 'setup'].some(name => {
          const p = path.join(layout.coordDir, name);
          return fs.existsSync(p) && (!fs.lstatSync(p).isDirectory() || fs.readdirSync(p).length > 0);
        })
      ) {
        throw new Error('Missing database with retained sidecars; preserve the recovery set');
      }
      return { state: 'missing', layout, observedAt };
    }
    const files = ['', '-wal', '-shm', '-journal'].map(s => file + s);
    const identity = (f: string) => {
      if (!fs.existsSync(f)) return null;
      if (physicalPath(f) !== f || !fs.lstatSync(f).isFile()) {
        throw new Error('Database or sidecar is redirected or not a regular file');
      }
      const s = fs.statSync(f, { bigint: true });
      return [s.dev, s.ino, s.size, s.mtimeNs, s.ctimeNs].join(':');
    };
    const sleepSync = (ms: number) => {
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
    };
    const maxAttempts = 4;
    let consistent = false;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
      const before = files.map(identity);
      const attemptDir = createOwnedTempDir('kith-observe-');
      scratch = attemptDir;
      // Do not VACUUM INTO before checking consistency: on large repos with active writers,
      // copying via APFS reflink takes ~1ms while VACUUM INTO takes seconds and widens the race.
      snapshotCoordinationDatabase(file, attemptDir, { compactWal: false });
      if (JSON.stringify(before) === JSON.stringify(files.map(identity))) {
        consistent = true;
        break;
      }
      removeOwnedTempDir(attemptDir);
      scratch = undefined;
      if (attempt + 1 < maxAttempts) {
        sleepSync(15 * (attempt + 1));
      }
    }
    if (!consistent || !scratch) {
      throw new Error('Coordination state changed during snapshot; stop writers or retry');
    }
    db = new (sqliteDatabase())(path.join(scratch, 'state.db'), { readOnly: true });
    db.exec('PRAGMA query_only=ON; PRAGMA busy_timeout=1000; BEGIN');
    const schemaVersion = CoordDatabase.inspectSchema(db);
    if (schemaVersion < 2) {
      throw new Error('Offline observation requires schema 2 or newer; preserve state and upgrade with clients stopped');
    }
    const value = reader({ db, layout, observedAt, schemaVersion });
    db.exec('COMMIT');
    return { state: 'ready', layout, observedAt, schemaVersion, value };
  } catch (error) {
    try { db?.exec('ROLLBACK'); } catch { /* The snapshot may have no open transaction. */ }
    try { db?.close(); } catch { /* Closing the snapshot must not keep the directory. */ }
    db = undefined;
    if (scratch) {
      removeOwnedTempDir(scratch);
      scratch = undefined;
    }
    return {
      state: 'unavailable',
      layout,
      observedAt,
      error: error instanceof Error ? error.message : String(error),
    };
  } finally {
    try { db?.close(); } catch { /* Closing the snapshot must not keep the directory. */ }
    if (scratch) removeOwnedTempDir(scratch);
  }
}

export interface EventLogSnapshot {
  ok: boolean;
  state: 'ready' | 'missing' | 'unavailable';
  error?: string;
  events: CoordEvent[];
  nextSince: number;
}

/**
 * Offline read-only query against the append-only coordination event log, using the same private
 * snapshot contract as `readCoordinationState`.
 */
export function readCoordinationEvents(
  directory = process.cwd(),
  options: { since?: number; limit?: number; typePrefix?: string } = {}
): EventLogSnapshot {
  const hasSince = options.since !== undefined;
  const since = hasSince && Number.isFinite(options.since) ? Math.max(0, Math.floor(options.since!)) : 0;
  const limit = Number.isFinite(options.limit) ? Math.min(Math.max(Math.floor(options.limit!), 1), 500) : 50;
  const typeFilter = typeof options.typePrefix === 'string' && options.typePrefix ? options.typePrefix : null;

  const snap = withReadOnlySnapshot(directory, ({ db }) => {
    type EventRow = { id: number; timestamp: number; agent_id: string | null; event_type: string; payload_json: string };
    let rows: EventRow[];
    if (hasSince) {
      rows = typeFilter
        ? db.prepare(`SELECT id, timestamp, agent_id, event_type, payload_json FROM events
            WHERE id > ? AND substr(event_type, 1, length(?)) = ? ORDER BY id ASC LIMIT ?`)
            .all(since, typeFilter, typeFilter, limit) as EventRow[]
        : db.prepare(`SELECT id, timestamp, agent_id, event_type, payload_json FROM events
            WHERE id > ? ORDER BY id ASC LIMIT ?`).all(since, limit) as EventRow[];
    } else {
      rows = (typeFilter
        ? db.prepare(`SELECT id, timestamp, agent_id, event_type, payload_json FROM events
            WHERE substr(event_type, 1, length(?)) = ? ORDER BY id DESC LIMIT ?`)
            .all(typeFilter, typeFilter, limit) as EventRow[]
        : db.prepare(`SELECT id, timestamp, agent_id, event_type, payload_json FROM events
            ORDER BY id DESC LIMIT ?`).all(limit) as EventRow[]).reverse();
    }
    return rows.map((r): CoordEvent => ({
      id: r.id,
      timestamp: r.timestamp,
      agent_id: r.agent_id,
      event_type: r.event_type,
      payload: safeParseJsonObject(r.payload_json),
    }));
  });

  if (snap.state === 'unavailable') {
    return { ok: false, state: 'unavailable', error: snap.error, events: [], nextSince: since };
  }
  if (snap.state === 'missing') {
    return { ok: true, state: 'missing', events: [], nextSince: since };
  }
  const events = snap.value;
  const nextSince = events.length ? events[events.length - 1].id : since;
  return { ok: true, state: 'ready', events, nextSince };
}

export interface HealthAdvisory {
  code: 'cloud_sync_conflict' | 'cloud_sync_path' | 'large_database';
  message: string;
  action: 'repair' | 'gc' | 'external_state';
}

const LARGE_DB_ADVISORY_BYTES = 25 * 1024 * 1024;

export function inspectStorageHealth(coordDir: string): HealthAdvisory[] {
  const advisories: HealthAdvisory[] = [];
  const conflictSidecars = findCloudSyncConflictSidecars(coordDir);
  if (conflictSidecars.length > 0) {
    advisories.push({
      code: 'cloud_sync_conflict',
      message: `Cloud-sync conflict sidecar(s) found (${conflictSidecars.slice(0, 2).join(', ')}). Run kith repair before WAL skew corrupts state.db.`,
      action: 'repair',
    });
  } else {
    const provider = detectCloudSyncProvider(coordDir);
    if (provider) {
      advisories.push({
        code: 'cloud_sync_path',
        message: `Coordination state is inside ${provider}. Exclude .coord from sync or set KITH_EXTERNAL_STATE=1.`,
        action: 'external_state',
      });
    }
  }
  const dbPath = path.join(coordDir, 'state.db');
  try {
    const size = fs.statSync(dbPath).size;
    if (size >= LARGE_DB_ADVISORY_BYTES) {
      advisories.push({
        code: 'large_database',
        message: `state.db is ${(size / (1024 * 1024)).toFixed(0)} MB. Run kith gc to prune old events and compact disk space.`,
        action: 'gc',
      });
    }
  } catch { /* missing or inaccessible */ }
  return advisories;
}

/** Copies a consistent stopped-state set before opening SQLite, so even SHM reconstruction cannot touch original recovery files. */
export function readCoordinationState(directory = process.cwd(), options: { ownersOnly?: boolean; coordinationOnly?: boolean; eventWindowMs?: number; eventLimit?: number; slim?: boolean } = {}) {
  const layout = discoverRepository(directory), observedAt = Date.now();
  const healthAdvisories = inspectStorageHealth(layout.coordDir);
  const empty = { protocolVersion: KITH_PROTOCOL_VERSION, observedAt, repository: { root: layout.checkoutRoot, commonGitDir: layout.commonGitDir, coordDir: layout.coordDir },
    runtime: { node: process.version }, state: 'missing' as 'ready'|'missing'|'unavailable', error: undefined as string|undefined,
    sessionEpochs: {} as Record<string, number>, truncated: false, schemaVersion: 0, fencingEpoch: 0, agents: [] as AgentRecord[], ephemeralAgentIds: [] as string[], tasks: [] as Record<string,unknown>[], locks: [] as Record<string,unknown>[],
    conflicts: [] as Record<string,unknown>[], contracts: [] as Record<string,unknown>[], resources: [] as Record<string,unknown>[],
    mergeQueue: [] as Record<string,unknown>[], quarantined: [] as Record<string,unknown>[], mutexWaiters: [] as Record<string,unknown>[],
    commandGuards: [] as Record<string,unknown>[], events: [] as Record<string,unknown>[], recentAgentFiles: {} as Record<string, string[]>, workspaces: [] as ReturnType<typeof observeWorkspaces>,
    detailOmitted: [] as string[],
    omittedCounts: {} as Record<string, number>,
    healthAdvisories,
    handoffs: [] as HandoffRecord[], workflowMode: 'worktrees' as WorkflowMode, workflowModeConfigured: false,
    worktreeRegistrations: [] as WorktreeRegistration[] };

  const snap = withReadOnlySnapshot(directory, ({ db, observedAt: snapTime, schemaVersion }) => {
    const all = <T = Record<string, unknown>>(sql: string, ...params: Array<string | number | null>) =>
      db.prepare(sql).all(...params) as unknown as T[];
    // The handoffs table is optional (older binaries never created it), and the mode may never have been set.
    const hasTable = (name: string) => Boolean(db.prepare("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?").get(name));
    const handoffs = hasTable('handoffs')
      ? all(`${HANDOFF_SELECT} WHERE h.created_at > ? ORDER BY h.created_at DESC, h.id DESC LIMIT 300`, snapTime - 30 * 24 * 3600 * 1000).map(rowToHandoff) : [];
    const rawMode = (db.prepare("SELECT value FROM meta WHERE key='workflow_mode'").get() as { value: string } | undefined)?.value;
    const workflowModeConfigured = rawMode === 'main' || rawMode === 'worktrees';
    const workflowMode = workflowModeFrom(rawMode);
    const ephemeralAgentIds = all<{ key: string }>("SELECT key FROM meta WHERE key LIKE 'ephemeral_agent:%' AND value = '1'")
      .map(r => r.key.slice('ephemeral_agent:'.length));
    const worktreeRegistrations = hasTable('worktree_registrations')
      ? all<Parameters<typeof registrationFromRow>[0]>('SELECT agent_id, worktree_path, provenance, source, branch, head, detached, dirty, branch_elsewhere, registered_at FROM worktree_registrations ORDER BY registered_at').map(registrationFromRow)
      : [];
    const agents = all<AgentRecord>('SELECT * FROM agents ORDER BY registered_at DESC' + (options.coordinationOnly ? ' LIMIT 201' : ''));
    const recentAgentFiles = !options.ownersOnly
      ? extractRecentAgentFiles(all<{ agent_id: string; event_type: string; payload_json: string }>("SELECT agent_id, event_type, payload_json FROM events WHERE event_type IN ('locks_acquired','contracts_updated','contract_breaking_change') ORDER BY id DESC LIMIT 200"))
      : {};
    if (options.coordinationOnly) {
      const tasks = all("SELECT * FROM tasks WHERE status IN ('active','blocked','queued') ORDER BY priority DESC, updated_at DESC LIMIT 201").map(({ depends_on_json, scope_globs_json, ...r }) => ({ ...r, depends_on: JSON.parse(String(depends_on_json)), scope_globs: JSON.parse(String(scope_globs_json)) }));
      const locks = all('SELECT * FROM locks WHERE expires_at > ? ORDER BY acquired_at DESC LIMIT 501', snapTime);
      const resources = all('SELECT * FROM resources ORDER BY acquired_at DESC LIMIT 201');
      const mutexWaiters = all('SELECT ticket,mutex_name,owner_agent_id,session_epoch,expires_at FROM mutex_waiters ORDER BY ticket LIMIT 201');
      const commandGuards = all('SELECT mutex_name,owner_agent_id,session_epoch,fencing_token FROM mutex_runs LIMIT 201');
      const mergeQueue = all('SELECT agent_id,branch,worktree_path,status,fencing_token,created_at,updated_at FROM merge_queue WHERE rowid IN (SELECT MAX(rowid) FROM merge_queue GROUP BY agent_id,branch) ORDER BY created_at DESC LIMIT 201');
      const sessionEpochs = Object.fromEntries(all<{ agent_id: string; epoch: number }>('SELECT s.agent_id,s.epoch FROM agent_sessions s JOIN agents a ON s.agent_id=a.id ORDER BY a.registered_at DESC LIMIT 201').map(r => [r.agent_id, r.epoch]));
      const conflicts = all('SELECT * FROM conflicts ORDER BY detected_at DESC LIMIT 51').map(({ details_json, ...r }) => ({ ...r, details: safeParseJsonObject(details_json) }));
      return {
        ...empty, observedAt: snapTime, state: 'ready' as const, schemaVersion, agents, ephemeralAgentIds, sessionEpochs, tasks, locks, conflicts, handoffs, workflowMode, workflowModeConfigured, resources, mutexWaiters, commandGuards, mergeQueue, recentAgentFiles, worktreeRegistrations,
        truncated: [agents, tasks, resources, mutexWaiters, commandGuards, mergeQueue].some(rows => rows.length > 200) || locks.length > 500,
      };
    }
    if (options.ownersOnly) {
      return { ...empty, observedAt: snapTime, state: 'ready' as const, schemaVersion, agents, ephemeralAgentIds, worktreeRegistrations };
    }
    // `slim` serves glanceable status surfaces (CLI status JSON, editor fleet view): expired locks,
    // the contract registry, and quarantine detail are omitted, and event payloads are size-capped.
    // `kith recover`, doctor and audit keep the full-fidelity read.
    const slim = options.slim === true;
    const eventLimit = Number.isFinite(options.eventLimit)
      ? Math.min(Math.max(Math.floor(options.eventLimit!), 1), 10_000)
      : (slim ? 25 : 100);
    const hasEventWindow = typeof options.eventWindowMs === 'number' && Number.isFinite(options.eventWindowMs) && options.eventWindowMs > 0;
    const rawEvents = hasEventWindow
      ? all('SELECT * FROM events WHERE timestamp > ? ORDER BY id DESC LIMIT ?', snapTime - Math.floor(options.eventWindowMs!), eventLimit)
      : all('SELECT * FROM events ORDER BY id DESC LIMIT ?', eventLimit);

    const omittedCounts: Record<string, number> = {};
    let visibleAgents = agents;
    if (slim) {
      const liveAgents = agents.filter(a => a.status === 'active');
      const historicalAgents = agents.filter(a => a.status !== 'active');
      visibleAgents = [...liveAgents, ...historicalAgents.slice(0, 5)];
      if (historicalAgents.length > 5) omittedCounts.agents = historicalAgents.length - 5;
    }

    const allTasks = all('SELECT * FROM tasks ORDER BY priority DESC,created_at').map(({ depends_on_json, scope_globs_json, ...r }) => {
      const task = { ...r, depends_on: JSON.parse(String(depends_on_json)), scope_globs: JSON.parse(String(scope_globs_json)) } as Record<string, unknown>;
      if (slim && typeof task.intent_summary === 'string' && task.intent_summary.length > 500) {
        task.intent_summary = `${task.intent_summary.slice(0, 500)}…[${task.intent_summary.length - 500} more chars]`;
      }
      return task;
    });
    let visibleTasks = allTasks;
    if (slim) {
      const openTasks = allTasks.filter(t => t.status !== 'done');
      const doneTasks = allTasks.filter(t => t.status === 'done');
      visibleTasks = [...openTasks, ...doneTasks.slice(0, 5)];
      if (doneTasks.length > 5) omittedCounts.tasks = doneTasks.length - 5;
    }

    const allMergeQueue = all('SELECT * FROM merge_queue ORDER BY created_at DESC').map(row =>
      slim && typeof row.diagnostics_output === 'string' && row.diagnostics_output.length > 500
        ? { ...row, diagnostics_output: `${row.diagnostics_output.slice(0, 500)}…[${row.diagnostics_output.length - 500} more chars]` }
        : row);
    let visibleMergeQueue = allMergeQueue;
    if (slim) {
      const pendingMerges = allMergeQueue.filter(m => m.status !== 'merged');
      const mergedEntries = allMergeQueue.filter(m => m.status === 'merged');
      visibleMergeQueue = [...pendingMerges, ...mergedEntries.slice(0, 5)];
      if (mergedEntries.length > 5) omittedCounts.mergeQueue = mergedEntries.length - 5;
    }

    const visibleRecentFiles = slim
      ? Object.fromEntries(
          Object.entries(recentAgentFiles).filter(([id]) => visibleAgents.some(a => a.id === id))
        )
      : recentAgentFiles;

    return {
      ...empty, observedAt: snapTime, state: 'ready' as const, schemaVersion, handoffs, workflowMode, workflowModeConfigured, worktreeRegistrations,
      fencingEpoch: Number((db.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value),
      agents: visibleAgents,
      ephemeralAgentIds,
      tasks: visibleTasks,
      locks: slim
        ? all('SELECT * FROM locks WHERE expires_at > ? ORDER BY acquired_at', snapTime)
        : all('SELECT * FROM locks ORDER BY acquired_at'),
      conflicts: all('SELECT * FROM conflicts ORDER BY detected_at DESC').map(({ details_json, ...r }) => ({ ...r, details: safeParseJsonObject(details_json) })),
      contracts: slim ? [] : all('SELECT * FROM contracts ORDER BY updated_at DESC').map(r => ({ ...r, is_breaking: Boolean(r.is_breaking) })),
      resources: all('SELECT * FROM resources ORDER BY acquired_at'),
      mergeQueue: visibleMergeQueue,
      quarantined: slim ? [] : all('SELECT * FROM quarantine ORDER BY created_at DESC'),
      mutexWaiters: all('SELECT ticket,mutex_name,owner_agent_id,session_epoch,expires_at FROM mutex_waiters ORDER BY ticket'),
      commandGuards: all('SELECT mutex_name,owner_agent_id,worker_pid,supervisor_pid FROM mutex_runs ORDER BY mutex_name'),
      events: rawEvents.map(({ payload_json, ...r }) => {
        const parsed = safeParseJsonObject(payload_json);
        return { ...r, payload: slim ? capEventPayloadStrings(parsed) : parsed };
      }),
      detailOmitted: slim ? ['contracts', 'quarantined'] : [],
      omittedCounts,
      recentAgentFiles: visibleRecentFiles,
      workspaces: options.coordinationOnly ? [] : observeWorkspaces(layout.checkoutRoot, agents, snapTime),
    };
  });

  if (snap.state === 'ready') return snap.value;
  if (snap.state === 'missing') return { ...empty, observedAt: snap.observedAt, state: 'missing' as const };
  return { ...empty, observedAt: snap.observedAt, state: 'unavailable' as const, error: snap.error };
}

/**
 * The brief, read from a private snapshot: it never creates state, migrates, reaps or writes, so it is safe to run from
 * any shell, hook or agent whether or not that process ever joined Kith.
 */
export function readBrief(directory = process.cwd(), options: { scopeGlobs?: string[]; handoffLimit?: number } = {}): Brief {
  const state = readCoordinationState(directory, { coordinationOnly: true });
  const scopeGlobs = options.scopeGlobs?.map(glob => { try { return LockEngine.normalizePattern(state.repository.root, glob); } catch { return glob; } });
  const tasks = (state.tasks as Array<Record<string, any>>).map(task => ({ id: String(task.id), title: String(task.title), status: String(task.status),
    owner_agent_id: (task.owner_agent_id as string | null) ?? null, scope_globs: (task.scope_globs as string[]) ?? [], priority: Number(task.priority), updated_at: Number(task.updated_at) }));
  const locks = (state.locks as Array<Record<string, any>>).map(lock => ({ owner_agent_id: String(lock.owner_agent_id), pattern: String(lock.pattern), mode: String(lock.mode), expires_at: Number(lock.expires_at) }));
  const ephemeralSet = new Set(state.ephemeralAgentIds ?? []);
  const agents: Array<Pick<AgentRecord, 'id' | 'client' | 'status' | 'lease_expires_at' | 'last_heartbeat_at'> & { recentFiles?: string[] }> = [];
  const peers = state.state === 'ready' && state.repository.commonGitDir
    ? listRepoPresence(undefined, state.repository.commonGitDir)
    : [];
  const seenAgentIds = new Set<string>();
  const seenUnscopedPids = new Set<number>();
  for (const agent of state.agents) {
    const isEphemeral = ephemeralSet.has(agent.id);
    const matchPeer =
      peers.find(p => p.agentId === agent.id) ??
      (!isEphemeral
        ? peers.find(p => !isScopedSessionKey(p.sessionKey) && (p.pid === agent.pid || ownedByCaller(agent.pid, p.pid)))
        : undefined);
    const recentFiles = matchPeer?.touchedFiles?.length
      ? matchPeer.touchedFiles
      : matchPeer?.recentFiles?.length
        ? matchPeer.recentFiles
        : state.recentAgentFiles[agent.id];
    if (agent.status === 'active' && agent.id.startsWith('auto-')) {
      const alive = FencingAndAgentManager.isProcessAlive(agent.pid, agent.pid_start_time);
      const leaseActive = agent.lease_expires_at > state.observedAt;
      if (alive && (!isEphemeral || leaseActive)) {
        seenAgentIds.add(agent.id);
        if (!isEphemeral) seenUnscopedPids.add(agent.pid);
        agents.push({
          ...agent,
          ...(recentFiles?.length ? { recentFiles } : {}),
          lease_expires_at: isEphemeral ? agent.lease_expires_at : Math.max(agent.lease_expires_at, state.observedAt + 60_000),
        });
        continue;
      }
      const hasTask = tasks.some(t => t.status === 'active' && t.owner_agent_id === agent.id);
      const hasLock = locks.some(l => l.owner_agent_id === agent.id && l.expires_at > state.observedAt);
      if (!hasTask && !hasLock) {
        continue;
      }
    }
    if (agent.status === 'active') {
      seenAgentIds.add(agent.id);
      if (!isEphemeral) seenUnscopedPids.add(agent.pid);
    }
    agents.push({
      ...agent,
      ...(recentFiles?.length ? { recentFiles } : {}),
    });
  }
  if (peers.length) {
    for (const peer of peers) {
      const cleanClient = peer.client.replace(/[^a-zA-Z0-9_-]/g, '').toLowerCase() || 'agent';
      const hash = crypto.createHash('sha1').update(peer.sessionKey).digest('hex').slice(0, 8);
      const autoId = `auto-${cleanClient}-${hash}`;
      const resolvedId = peer.agentId || autoId;
      const scoped = isScopedSessionKey(peer.sessionKey);
      if (
        seenAgentIds.has(resolvedId) ||
        seenAgentIds.has(autoId) ||
        (!scoped && (
          seenUnscopedPids.has(peer.pid) ||
          [...seenUnscopedPids].some(pid => ownedByCaller(pid, peer.pid))
        ))
      ) {
        continue;
      }
      seenAgentIds.add(resolvedId);
      if (!scoped) seenUnscopedPids.add(peer.pid);
      const recentFiles = peer.touchedFiles.length
        ? peer.touchedFiles
        : peer.recentFiles.length
          ? peer.recentFiles
          : state.recentAgentFiles[resolvedId];
      agents.push({
        id: resolvedId,
        client: peer.client,
        status: 'active',
        lease_expires_at: state.observedAt + 60_000,
        last_heartbeat_at: peer.lastSeenAt,
        ...(recentFiles?.length ? { recentFiles } : {}),
      });
    }
  }
  return buildBrief({
    repository: state.repository.root, mode: state.workflowMode, observedAt: state.observedAt,
    available: state.state === 'ready', error: state.state === 'unavailable' ? state.error : undefined,
    agents,
    tasks,
    locks,
    conflicts: (state.conflicts as Array<Record<string, any>>).map(conflict => ({ agent_a: String(conflict.agent_a), agent_b: String(conflict.agent_b), file_path: String(conflict.file_path), severity: String(conflict.severity) })),
    handoffs: state.handoffs,
  }, { ...options, scopeGlobs });
}

/** Recovery is an inspection report: it never clears guards, expires claims, deletes worktrees or restores files. */
export function recoveryReport(directory=process.cwd()) {
  const state=readCoordinationState(directory), retainedRoot=path.join(state.repository.coordDir,'worktrees');
  const retained = physicalPath(retainedRoot) === retainedRoot && fs.existsSync(retainedRoot) && fs.lstatSync(retainedRoot).isDirectory() && !fs.lstatSync(retainedRoot).isSymbolicLink()
    ? fs.readdirSync(retainedRoot,{withFileTypes:true}).map(entry=>({path:path.join(retainedRoot,entry.name),symlink:entry.isSymbolicLink(),
      agentIds:state.agents.filter(a=>a.worktree_path===path.join(retainedRoot,entry.name)).map(a=>a.id)})) : [];
  return {...state,retainedWorktrees:retained,expiredClaims:state.locks.filter(lock=>Number(lock.expires_at)<=state.observedAt),
    unfinishedIntegrations:state.mergeQueue.filter(entry=>entry.status!=='merged'),
    setupLock:{path:path.join(state.repository.coordDir,'setup.lock'),present:fs.existsSync(path.join(state.repository.coordDir,'setup.lock'))},
    integrationLock:{path:path.join(state.repository.coordDir,'merge-train.lock'),present:fs.existsSync(path.join(state.repository.coordDir,'merge-train.lock'))}};
}
