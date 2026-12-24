import { execFile, execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { CoordDatabase } from './db.js';
import { captureAbandoned } from './handoff-store.js';
import { ignoredPaths } from './git-ignore.js';
import { presenceLastSeenByAgent } from './presence-activity.js';
import { scopeSegments, scopesOverlap } from './glob.js';

export interface AgentRecord {
  id: string;
  name: string;
  client: string;
  pid: number;
  pid_start_time: string;
  pgid: number;
  worktree_path: string | null;
  branch: string | null;
  shadow_tree_sha: string | null;
  status: 'active' | 'idle' | 'dead' | 'completed';
  last_seen_event_id: number;
  registered_at: number;
  last_heartbeat_at: number;
  lease_expires_at: number;
}

/** CLI and MCP share this error. The CLI text names the shell command; MCP names the tool that creates a session. */
export function sessionOwnershipMessage(agentId: string, surface: 'cli' | 'mcp' = 'cli'): string {
  const base = `No valid active session capability for '${agentId}'.`;
  if (surface === 'mcp') {
    return `${base} Call kith_work or kith_begin_work to create the session, or resume it with its session token.`;
  }
  return `${base} Run this in a persistent shell: eval "$(kith session start --agent ${agentId} --owner-pid "$$" --shell)". The session ends when that owning process exits. You can also resume an existing session with its session token.`;
}

export class SessionOwnershipError extends Error {
  readonly agentId: string;
  constructor(agentId: string) {
    super(sessionOwnershipMessage(agentId, 'cli'));
    this.name = 'SessionOwnershipError';
    this.agentId = agentId;
  }
}

export class StaleFencingTokenError extends Error {
  constructor(public readonly resourceId: string, public readonly providedToken: number, public readonly expectedToken: number) {
    super(`Fencing token mismatch for '${resourceId}': provided ${providedToken}, expected ${expectedToken}.`);
    this.name = 'StaleFencingTokenError';
  }
}

interface SessionRow { token_hash: string; epoch: number }
export interface SessionRegistration { agent: AgentRecord; fencingToken: number; sessionToken: string; sessionEpoch: number }

/** A session with no claims, locks, resources, or worktree is idle after this long without its own activity. */
export const DEFAULT_IDLE_SESSION_MS = 20 * 60 * 1000;

/**
 * Idle window for auto-sessions. `KITH_IDLE_SESSION_MS` overrides it (1 minute through 6 hours).
 * An unreadable value keeps the default so a bad setting cannot turn the guard off.
 */
export function idleSessionThresholdMs(env: NodeJS.ProcessEnv = process.env): number {
  const raw = env.KITH_IDLE_SESSION_MS;
  if (raw == null || raw === '') return DEFAULT_IDLE_SESSION_MS;
  const parsed = Number(raw);
  if (!Number.isInteger(parsed) || parsed < 60_000 || parsed > 6 * 60 * 60 * 1000) return DEFAULT_IDLE_SESSION_MS;
  return parsed;
}

export class FencingAndAgentManager {
  public static readonly DEFAULT_LEASE_MS = 5 * 60 * 1000;
  public static readonly IDLE_CONFLICT_MS = 60 * 60 * 1000;
  /** Presence last-seen rows loaded once per reap, so a sweep does not open the database per agent. */
  private presenceGeneration = 0;
  private presenceLoad: { generation: number; common: string; byAgent: Map<string, number> } | null = null;
  private readonly capabilities = new Map<string, string>();
  private static ownWindowsStart: string | null = null;
  private static inspectionFailure: string | null = null;
  /** Real start times learned after a Windows query failed open. Keyed by pid. */
  private static resolvedUnresolvedStarts = new Map<number, string>();
  /** Confirmed start times. Heartbeats must not spawn `ps` on every 100ms tick: on macOS that blocks the event loop longer than a short mutex lease and the lease is lost before the command starts. */
  private static confirmedStarts = new Map<number, { start: string; at: number; generation: number }>();
  private static nextStartGeneration = 1;
  private static rechecking = new Set<number>();

  constructor(private readonly coordDb: CoordDatabase) {}

  public static validateLease(duration: number): number {
    if (!Number.isSafeInteger(duration) || duration < 100 || duration > 86_400_000) {
      throw new Error('Lease duration must be an integer between 100 and 86400000 milliseconds');
    }
    return duration;
  }

  /**
   * Windows creation-time lookup. PowerShell is retried because a cold start can
   * exceed one call, then CIM is tried once. A live pid with no answer becomes
   * `windows:unresolved:<pid>` so the owner is not treated as dead.
   */
  public static lookupWindowsStart(pid: number, read: () => string | null, fallback: () => string | null, isAlive: boolean): string | null {
    const take = (fn: () => string | null) => {
      try {
        const ticks = fn();
        return ticks && /^\d+$/.test(ticks) ? ticks : null;
      } catch {
        return null;
      }
    };
    for (let attempt = 0; attempt < 3; attempt++) {
      const ticks = take(read);
      if (ticks) return `windows:${ticks}`;
    }
    const extra = take(fallback);
    if (extra) return `windows:${extra}`;
    return isAlive ? `windows:unresolved:${pid}` : null;
  }

  private static windowsCreationTicks(pid: number, source: 'process' | 'cim'): string | null {
    const powershell = path.join(process.env.SystemRoot ?? 'C:\\Windows', 'System32', 'WindowsPowerShell', 'v1.0', 'powershell.exe');
    // Query the kernel-backed Process API directly, avoiding cold Get-Process module auto-loading.
    const command = source === 'process'
      ? `([System.Diagnostics.Process]::GetProcessById(${pid})).StartTime.ToUniversalTime().Ticks.ToString([System.Globalization.CultureInfo]::InvariantCulture)`
      : `(Get-CimInstance -ClassName Win32_Process -Filter "ProcessId=${pid}").CreationDate.ToUniversalTime().Ticks.ToString([System.Globalization.CultureInfo]::InvariantCulture)`;
    const ticks = execFileSync(powershell, ['-NoProfile', '-NonInteractive', '-Command', command], {
      encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 8000, windowsHide: true,
    }).trim();
    if (!/^\d+$/.test(ticks)) {
      this.inspectionFailure = 'invalid kernel creation-time response';
      return null;
    }
    return ticks;
  }

  private static processExists(pid: number): boolean {
    try { process.kill(pid, 0); return true; }
    catch (err) { return (err as NodeJS.ErrnoException).code !== 'ESRCH'; }
  }

  /** A real kernel process identity; tests must not supply liveness sentinels. */
  public static getProcessStartTime(pid: number): string | null {
    this.inspectionFailure = null;
    if (!Number.isSafeInteger(pid) || pid <= 0) return null;
    try {
      if (process.platform === 'linux') {
        const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
        return this.rememberStart(pid, `linux:${stat.slice(stat.lastIndexOf(')') + 2).split(' ')[19]}`);
      }
      if (process.platform === 'win32') {
        // Only our own identity is immutable for this process lifetime. Never cache other PIDs.
        if (pid === process.pid && this.ownWindowsStart) return this.ownWindowsStart;
        const identity = this.lookupWindowsStart(
          pid,
          () => this.windowsCreationTicks(pid, 'process'),
          () => this.windowsCreationTicks(pid, 'cim'),
          this.processExists(pid),
        );
        if (!identity) return null;
        if (pid === process.pid && !identity.startsWith('windows:unresolved:')) this.ownWindowsStart = identity;
        return this.rememberStart(pid, identity);
      }
      // `ps` is a fork+exec: under a burst of concurrent agents (stress tests, hook storms)
      // the 1.5s budget can be hit purely from spawn contention, not because the pid is gone.
      // Retry a few times: a live pid must not fail registration because the inspector was starved.
      let lastError: unknown = null;
      for (let attempt = 0; attempt < 4; attempt++) {
        try {
          const out = execFileSync('ps', ['-o', 'lstart=', '-p', String(pid)], {
            encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 1500,
            env: { ...process.env, LC_ALL: 'C' },
          }).trim();
          return out ? this.rememberStart(pid, out) : null;
        } catch (error) {
          lastError = error;
          const code = (error as NodeJS.ErrnoException).code;
          if (code === 'ESRCH' || (error as { status?: number }).status === 1) return null;
        }
      }
      throw lastError;
    } catch (error) {
      const failure = error as NodeJS.ErrnoException & { status?: number; signal?: string };
      this.inspectionFailure = [failure.code, failure.status === undefined ? null : `exit ${failure.status}`, failure.signal].filter(Boolean).join(', ') || 'inspection unavailable';
      return null;
    }
  }

  /**
   * Resolve a start time without blocking lease renewal. A just-forked pid can be
   * invisible to `ps` for a moment, and a single timed-out `ps` must not abort the command.
   */
  public static async waitForProcessStartTime(pid: number, budgetMs: number, aborted?: () => boolean): Promise<string | null> {
    const deadline = Date.now() + budgetMs;
    while (!aborted?.() && Date.now() < deadline) {
      try { process.kill(pid, 0); }
      catch (err) { if ((err as NodeJS.ErrnoException).code === 'ESRCH') return null; }
      const start = process.platform === 'darwin'
        ? await this.readDarwinStartTime(pid, Math.min(800, Math.max(50, deadline - Date.now())))
        : this.getProcessStartTime(pid);
      if (start) return process.platform === 'darwin' ? this.rememberStart(pid, start) : start;
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    return null;
  }

  public static isProcessAlive(pid: number, expectedStartTime: string): boolean {
    if (!Number.isSafeInteger(pid) || pid <= 0) return false;
    try { process.kill(pid, 0); }
    catch (err) {
      if ((err as NodeJS.ErrnoException).code === 'ESRCH') {
        this.confirmedStarts.delete(pid);
        this.resolvedUnresolvedStarts.delete(pid);
        return false;
      }
    }
    if (expectedStartTime.startsWith('windows:unresolved:')) {
      const current = this.getProcessStartTime(pid);
      // A missed query is not proof the owner died. The first real answer binds the pid.
      if (current === null || current.startsWith('windows:unresolved:')) return true;
      const bound = this.resolvedUnresolvedStarts.get(pid);
      if (!bound) {
        this.resolvedUnresolvedStarts.set(pid, current);
        return true;
      }
      return bound === current;
    }
    if (process.platform === 'linux') {
      const state = this.linuxProcessState(pid);
      // An unreaped zombie still answers kill(pid, 0) and keeps its start time.
      if (state === 'Z' || state === 'X') {
        this.confirmedStarts.delete(pid);
        return false;
      }
    }
    const cached = this.confirmedStarts.get(pid);
    if (cached?.start === expectedStartTime) {
      const age = Date.now() - cached.at;
      // A fresh observation can be reused. On macOS, refresh it in the background
      // before it goes stale so the next check usually does not block on `ps`.
      if (age < 250) {
        if (process.platform === 'darwin' && age >= 150) this.scheduleStartRecheck(pid);
        return true;
      }
      const refreshed = this.confirmedStarts.get(pid);
      if (refreshed && refreshed.generation !== cached.generation) {
        return refreshed.start === expectedStartTime;
      }
      // A synchronous recheck has to observe a reused pid. Returning the cached
      // answer while an async `ps` is still in flight kept the old claim alive.
      const start = this.getProcessStartTime(pid);
      if (start && start !== expectedStartTime) {
        this.confirmedStarts.delete(pid);
        return false;
      }
      if (start) this.rememberStart(pid, start);
      return true;
    }
    const current = this.getProcessStartTime(pid);
    // Failure to inspect a live process is not evidence that its locks can be stolen.
    if (current === null) return true;
    if (current === expectedStartTime) return true;
    this.confirmedStarts.delete(pid);
    return false;
  }

  private static linuxProcessState(pid: number): string | null {
    try {
      const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
      const state = stat.slice(stat.lastIndexOf(')') + 2).trimStart().split(' ')[0];
      return state || null;
    } catch {
      return null;
    }
  }

  private static rememberStart(pid: number, start: string): string {
    this.confirmedStarts.set(pid, { start, at: Date.now(), generation: this.nextStartGeneration++ });
    return start;
  }

  /**
   * Apply a background `ps` sample only if it still belongs to the observation
   * that started it. A late sample must not overwrite a newer start time.
   */
  private static applyRecheck(pid: number, generation: number, start: string | null): void {
    this.rechecking.delete(pid);
    const current = this.confirmedStarts.get(pid);
    if (!current || current.generation !== generation) return;
    if (start) {
      this.rememberStart(pid, start);
      return;
    }
    try { process.kill(pid, 0); }
    catch (err) { if ((err as NodeJS.ErrnoException).code === 'ESRCH') this.confirmedStarts.delete(pid); }
  }

  /** Refresh identity in the background so a slow `ps` cannot stall mutex renewal. */
  private static scheduleStartRecheck(pid: number): void {
    const cached = this.confirmedStarts.get(pid);
    if (!cached || this.rechecking.has(pid) || Date.now() - cached.at < 150) return;
    const generation = cached.generation;
    this.rechecking.add(pid);
    if (process.platform === 'darwin') {
      void this.readDarwinStartTime(pid, 800).then((start) => this.applyRecheck(pid, generation, start));
      return;
    }
    this.applyRecheck(pid, generation, this.getProcessStartTime(pid));
  }

  private static readDarwinStartTime(pid: number, timeoutMs: number): Promise<string | null> {
    return new Promise((resolve) => {
      const child = execFile('ps', ['-o', 'lstart=', '-p', String(pid)], {
        encoding: 'utf8', timeout: timeoutMs, env: { ...process.env, LC_ALL: 'C' },
      }, (err, stdout) => {
        if (err) { resolve(null); return; }
        const value = stdout.trim();
        resolve(value || null);
      });
      child.unref();
    });
  }

  public registerAgent(params: {
    id: string; name?: string; client?: string; pid?: number; pgid?: number;
    worktreePath?: string | null; branch?: string | null; leaseDurationMs?: number;
    sessionToken?: string;
    /** Ephemeral agents (e.g. scoped subagents) get no live-pid lease extension: when their
     *  short lease lapses they are reaped like any other agent instead of being kept alive
     *  for as long as a shared parent process lives. */
    ephemeral?: boolean;
  }): SessionRegistration {
    if (!/^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$/.test(params.id)) throw new Error('Invalid agent ID');
    const leaseMs = FencingAndAgentManager.validateLease(params.leaseDurationMs ?? FencingAndAgentManager.DEFAULT_LEASE_MS);
    this.reapDeadAgents();
    // Inspect the owner PID before taking SQLite's write lock so `ps` spawn retries under
    // burst load never stall other writers behind `BEGIN IMMEDIATE`.
    const pid = params.pid ?? process.pid;
    const precheckedStart = params.sessionToken === undefined
      ? FencingAndAgentManager.getProcessStartTime(pid)
      : null;
    return this.coordDb.withTransaction(() => {
      const existing = this.getAgent(params.id);
      const supplied = params.sessionToken ?? this.capabilities.get(params.id);
      if (existing?.status === 'active') {
        const epoch = this.assertSession(params.id, supplied);
        // Resuming never changes the process anchor or session generation.
        this.capabilities.set(params.id, supplied!);
        this.heartbeat(params.id, leaseMs);
        return { agent: this.getAgent(params.id)!, fencingToken: epoch, sessionToken: supplied!, sessionEpoch: epoch };
      }
      if (params.sessionToken !== undefined) throw new SessionOwnershipError(params.id);
      const start = precheckedStart ?? FencingAndAgentManager.getProcessStartTime(pid);
      if (!start) throw new Error(`Cannot determine start time of live session owner PID ${pid} (${FencingAndAgentManager.inspectionFailure ?? 'inspection unavailable'})`);
      const now = Date.now();
      const epoch = this.coordDb.nextFencingToken();
      const token = crypto.randomBytes(32).toString('base64url');
      const latest = (this.coordDb.db.prepare('SELECT COALESCE(MAX(id), 0) AS id FROM events').get() as { id: number }).id;
      this.coordDb.db.prepare(`
        INSERT INTO agents (id, name, client, pid, pid_start_time, pgid, worktree_path, branch,
          shadow_tree_sha, status, last_seen_event_id, registered_at, last_heartbeat_at, lease_expires_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, 'active', ?, ?, ?, ?)
        ON CONFLICT(id) DO UPDATE SET name=excluded.name, client=excluded.client, pid=excluded.pid,
          pid_start_time=excluded.pid_start_time, pgid=excluded.pgid, status='active',
          worktree_path=COALESCE(agents.worktree_path, excluded.worktree_path),
          branch=CASE WHEN agents.worktree_path IS NOT NULL THEN COALESCE(agents.branch, excluded.branch) ELSE excluded.branch END,
          shadow_tree_sha=NULL, last_seen_event_id=excluded.last_seen_event_id,
          registered_at=excluded.registered_at, last_heartbeat_at=excluded.last_heartbeat_at,
          lease_expires_at=excluded.lease_expires_at
      `).run(params.id, params.name ?? existing?.name ?? params.id, params.client ?? 'unknown',
        pid, start, params.pgid ?? pid, params.worktreePath ?? (this.coordDb.isLinkedWorktree ? this.coordDb.repoRoot : null), params.branch ?? null,
        latest, now, now, now + leaseMs);
      this.coordDb.db.prepare('INSERT OR REPLACE INTO agent_sessions(agent_id, token_hash, epoch) VALUES (?, ?, ?)')
        .run(params.id, this.hash(token), epoch);
      if (params.ephemeral) {
        this.coordDb.db.prepare('INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)')
          .run(`ephemeral_agent:${params.id}`, '1');
      } else {
        this.coordDb.db.prepare('DELETE FROM meta WHERE key = ?')
          .run(`ephemeral_agent:${params.id}`);
      }
      this.capabilities.set(params.id, token);
      this.coordDb.logEvent(params.id, 'agent_registered', { client: params.client ?? 'unknown', pid, sessionEpoch: epoch });
      return { agent: this.getAgent(params.id)!, fencingToken: epoch, sessionToken: token, sessionEpoch: epoch };
    });
  }

  public resumeSession(agentId: string, sessionToken: string): number {
    const epoch = this.assertSession(agentId, sessionToken);
    this.capabilities.set(agentId, sessionToken);
    return epoch;
  }

  public assertSession(agentId: string, sessionToken = this.capabilities.get(agentId)): number {
    const agent = this.getAgent(agentId);
    const session = this.coordDb.db.prepare('SELECT token_hash, epoch FROM agent_sessions WHERE agent_id = ?')
      .get(agentId) as SessionRow | undefined;
    const now = Date.now();
    if (!agent || agent.status !== 'active' || !session ||
        !sessionToken || this.hash(sessionToken) !== session.token_hash ||
        !FencingAndAgentManager.isProcessAlive(agent.pid, agent.pid_start_time)) {
      throw new SessionOwnershipError(agentId);
    }
    if (agent.lease_expires_at <= now) {
      if (!agentId.startsWith('auto-') || this.isEphemeralAgent(agentId)) {
        throw new SessionOwnershipError(agentId);
      }
      this.coordDb.withTransaction(() => {
        const current = this.getAgent(agentId);
        if (!current || current.status !== 'active' || current.lease_expires_at > Date.now()) return;
        // A live pid is not activity. Extending a lease must not stamp a fresh heartbeat;
        // only heartbeat() does that, and only the owning session's own calls reach it.
        if (this.isIdleSession(current)) return;
        const extended = Date.now() + 30 * 60 * 1000;
        this.coordDb.db.prepare('UPDATE agents SET lease_expires_at=? WHERE id=?').run(extended, agentId);
        this.extendOwnedClaims(agentId, current.lease_expires_at, extended);
      });
    }
    return session.epoch;
  }

  public sessionEnvironment(agentId: string): NodeJS.ProcessEnv {
    this.assertSession(agentId);
    return { ...process.env, KITH_AGENT_ID: agentId, KITH_SESSION_TOKEN: this.capabilities.get(agentId)! };
  }

  public heartbeat(agentId: string, leaseDurationMs = FencingAndAgentManager.DEFAULT_LEASE_MS): AgentRecord {
    const lease = FencingAndAgentManager.validateLease(leaseDurationMs);
    return this.coordDb.withTransaction(() => {
      const previousLease = this.getAgent(agentId)?.lease_expires_at ?? 0;
      this.assertSession(agentId);
      const now = Date.now();
      const expires = now + lease;
      this.coordDb.db.prepare('UPDATE agents SET last_heartbeat_at=?, lease_expires_at=? WHERE id=?').run(now, expires, agentId);
      this.extendOwnedClaims(agentId, previousLease, expires);
      return this.getAgent(agentId)!;
    });
  }

  public getAgent(agentId: string): AgentRecord | null {
    return (this.coordDb.db.prepare('SELECT * FROM agents WHERE id=?').get(agentId) as AgentRecord | undefined) ?? null;
  }

  public listAgents(onlyActive = false): AgentRecord[] {
    this.reapDeadAgents();
    return this.coordDb.db.prepare(onlyActive
      ? "SELECT * FROM agents WHERE status='active' ORDER BY registered_at"
      : 'SELECT * FROM agents ORDER BY registered_at DESC').all() as unknown as AgentRecord[];
  }

  private lastIgnoredPurge = 0;

  /** Fast SQLite probe so startup cleanup does zero Git work on clean repositories. */
  public hasIgnoredCleanupTargets(): boolean {
    const row = this.coordDb.db.prepare(`
      SELECT (
        EXISTS(SELECT 1 FROM conflicts)
        OR EXISTS(SELECT 1 FROM locks WHERE lock_type = 'file')
        OR EXISTS(SELECT 1 FROM contracts)
        OR EXISTS(SELECT 1 FROM file_deps)
      ) AS any_rows
    `).get() as { any_rows: number } | undefined;
    return Boolean(row?.any_rows);
  }

  /**
   * Startup housekeeping: always clean ignored conflicts/locks when present, but only scan
   * the larger historical `contracts`/`file_deps` tables once per repository (and on `kith gc`),
   * instead of piping thousands of contract paths into `git check-ignore` on every hook call.
   */
  public purgeIgnoredClaimsOnStartup(): { conflicts: number; locks: number } {
    const db = this.coordDb.db;
    const row = db.prepare(`
      SELECT
        EXISTS(SELECT 1 FROM conflicts) OR EXISTS(SELECT 1 FROM locks WHERE lock_type = 'file') AS has_active,
        EXISTS(SELECT 1 FROM contracts) OR EXISTS(SELECT 1 FROM file_deps) AS has_catalog,
        EXISTS(SELECT 1 FROM meta WHERE key = 'ignored_catalog_purged' AND value = '1') AS catalog_done
    `).get() as { has_active?: number; has_catalog?: number; catalog_done?: number } | undefined;
    const includeCatalog = Boolean(row?.has_catalog) && !row?.catalog_done;
    if (!row?.has_active && !includeCatalog) return { conflicts: 0, locks: 0 };
    const result = this.purgeIgnoredClaims(true, { includeCatalog });
    if (includeCatalog) {
      try {
        this.coordDb.withTransaction(() => {
          db.prepare("INSERT OR REPLACE INTO meta (key, value) VALUES ('ignored_catalog_purged', '1')").run();
        });
      } catch { /* Best-effort stamp. */ }
    }
    return result;
  }

  /**
   * Drop recorded conflicts, file claims, and (optionally) AST contract/dep rows on paths Git
   * ignores (dev-server logs, traces, build output). Older versions recorded them; they must
   * neither block a session nor survive an upgrade.
   */
  public purgeIgnoredClaims(force = false, options: { includeCatalog?: boolean } = {}): { conflicts: number; locks: number } {
    const now = Date.now();
    if (!force && now - this.lastIgnoredPurge < 30_000) return { conflicts: 0, locks: 0 };
    this.lastIgnoredPurge = now;
    const includeCatalog = options.includeCatalog ?? force;
    const db = this.coordDb.db;
    const conflictRows = db.prepare('SELECT id, file_path FROM conflicts').all() as Array<{ id: string; file_path: string }>;
    const lockRows = db.prepare("SELECT id, pattern FROM locks WHERE lock_type = 'file'").all() as Array<{ id: string; pattern: string }>;
    const contractFiles = includeCatalog
      ? (db.prepare('SELECT DISTINCT file_path FROM contracts').all() as Array<{ file_path: string }>)
      : [];
    const depRows = includeCatalog
      ? (db.prepare('SELECT DISTINCT source_file, target_file FROM file_deps').all() as Array<{ source_file: string; target_file: string }>)
      : [];
    const lockFile = (pattern: string) => pattern.startsWith('file:') ? pattern.slice(5) : pattern;
    const allPaths = [
      ...conflictRows.map(r => r.file_path),
      ...lockRows.map(r => lockFile(r.pattern)),
      ...contractFiles.map(r => r.file_path),
      ...depRows.flatMap(r => [r.source_file, r.target_file]),
    ];
    if (!allPaths.length) return { conflicts: 0, locks: 0 };
    const ignored = ignoredPaths(this.coordDb.repoRoot, allPaths);
    const conflicts = conflictRows.filter(r => ignored.has(r.file_path));
    const locks = lockRows.filter(r => ignored.has(lockFile(r.pattern)));
    const badContracts = contractFiles.filter(r => ignored.has(r.file_path)).map(r => r.file_path);
    const badDeps = [...new Set(depRows.flatMap(r => [r.source_file, r.target_file]))].filter(p => ignored.has(p));
    if (conflicts.length || locks.length || badContracts.length || badDeps.length) {
      this.coordDb.withTransaction(() => {
        for (const r of conflicts) db.prepare('DELETE FROM conflicts WHERE id = ?').run(r.id);
        for (const r of locks) db.prepare('DELETE FROM locks WHERE id = ?').run(r.id);
        for (const p of badContracts) db.prepare('DELETE FROM contracts WHERE file_path = ?').run(p);
        for (const p of badDeps) db.prepare('DELETE FROM file_deps WHERE source_file = ? OR target_file = ?').run(p, p);
      });
    }
    return { conflicts: conflicts.length, locks: locks.length };
  }

  /**
   * Push this session's claims out to `newExpiry`. A lock or port that already expired
   * while the session lease was still valid stays expired. One that lapsed together with
   * the session is renewed only when nobody else holds it now.
   */
  private extendOwnedClaims(agentId: string, previousLease: number, newExpiry: number): void {
    const now = Date.now();
    const mine = this.coordDb.db.prepare(
      'SELECT id, pattern, mode, expires_at FROM locks WHERE owner_agent_id=?'
    ).all(agentId) as Array<{ id: string; pattern: string; mode: string; expires_at: number }>;
    const others = mine.some((lock) => lock.expires_at <= now)
      ? this.coordDb.db.prepare(
        'SELECT pattern, mode FROM locks WHERE owner_agent_id != ? AND expires_at > ?'
      ).all(agentId, now) as Array<{ pattern: string; mode: string }>
      : [];
    const renewLock = this.coordDb.db.prepare('UPDATE locks SET expires_at=MAX(expires_at, ?) WHERE id=?');
    for (const lock of mine) {
      const active = lock.expires_at > now;
      if (!active && lock.expires_at < previousLease) continue;
      if (!active && others.some((other) => {
        if (lock.mode === 'shared' && other.mode === 'shared') return false;
        return claimPatternsOverlap(lock.pattern, other.pattern);
      })) continue;
      renewLock.run(newExpiry, lock.id);
    }
    const ports = this.coordDb.db.prepare(
      "SELECT id, value, expires_at FROM resources WHERE type='port' AND owner_agent_id=?"
    ).all(agentId) as Array<{ id: string; value: string; expires_at: number }>;
    const portTaken = this.coordDb.db.prepare(
      "SELECT 1 AS taken FROM resources WHERE type='port' AND value=? AND owner_agent_id!=? AND expires_at>? LIMIT 1"
    );
    const renewPort = this.coordDb.db.prepare('UPDATE resources SET expires_at=MAX(expires_at, ?) WHERE id=?');
    for (const port of ports) {
      const active = port.expires_at > now;
      if (!active && port.expires_at < previousLease) continue;
      if (!active && portTaken.get(port.value, agentId, now)) continue;
      renewPort.run(newExpiry, port.id);
    }
  }

  /**
   * No claims, locks, resources, or worktree, and no recent activity from this session.
   * A live pid is not activity. A heartbeat stamped by another session's sweep is not activity
   * either: when this repository has a presence row, that row's own last hook is required too.
   */
  public isIdleSession(agent: AgentRecord, now = Date.now()): boolean {
    if (agent.status !== 'active') return false;
    if (agent.worktree_path) return false;
    if (this.hasLiveHoldings(agent.id, now)) return false;
    return this.activityIsStale(agent, now);
  }

  /**
   * Why another agent must not clear `agent`, or null when the session is idle and may be reaped.
   * The text names the hold and the command a person can run.
   */
  public sessionClearRefusal(agent: AgentRecord, now = Date.now()): string | null {
    if (agent.status !== 'active' || this.isIdleSession(agent, now)) return null;
    const details: string[] = [];
    const locks = this.coordDb.db.prepare(
      'SELECT pattern FROM locks WHERE owner_agent_id=? AND expires_at>? ORDER BY pattern'
    ).all(agent.id, now) as Array<{ pattern: string }>;
    if (locks.length) {
      details.push(`it holds live file claims (${locks.slice(0, 5).map((row) => row.pattern).join(', ')})`);
    }
    const tasks = this.coordDb.db.prepare(
      "SELECT id FROM tasks WHERE owner_agent_id=? AND status='active' ORDER BY id"
    ).all(agent.id) as Array<{ id: string }>;
    if (tasks.length) details.push(`it owns active tasks (${tasks.slice(0, 5).map((row) => row.id).join(', ')})`);
    const resources = this.coordDb.db.prepare(
      'SELECT type, name FROM resources WHERE owner_agent_id=? AND expires_at>? ORDER BY type, name'
    ).all(agent.id, now) as Array<{ type: string; name: string }>;
    if (resources.length) {
      details.push(`it holds live resources (${resources.slice(0, 5).map((row) => `${row.type}:${row.name}`).join(', ')})`);
    }
    if (agent.worktree_path) details.push(`it has worktree ${agent.worktree_path}`);
    if (!this.activityIsStale(agent, now)) {
      details.push(`it is still active (last activity ${formatIdleAge(now - agent.last_heartbeat_at)} ago)`);
    }
    const why = details.length ? details.join('; ') : 'it is still active in this checkout';
    return `Refusing to clear '${agent.id}': ${why}. A person can release it from a shell with: kith session clear ${agent.id} --force`;
  }

  private hasLiveHoldings(agentId: string, now: number): boolean {
    const lock = this.coordDb.db.prepare(
      'SELECT 1 AS ok FROM locks WHERE owner_agent_id=? AND expires_at>? LIMIT 1'
    ).get(agentId, now);
    if (lock) return true;
    const task = this.coordDb.db.prepare(
      "SELECT 1 AS ok FROM tasks WHERE owner_agent_id=? AND status='active' LIMIT 1"
    ).get(agentId);
    if (task) return true;
    const resource = this.coordDb.db.prepare(
      'SELECT 1 AS ok FROM resources WHERE owner_agent_id=? AND expires_at>? LIMIT 1'
    ).get(agentId, now);
    return Boolean(resource);
  }

  private activityIsStale(agent: AgentRecord, now: number): boolean {
    const threshold = idleSessionThresholdMs();
    const seen = this.presenceSeenAt(agent.id);
    // Presence last_seen moves only when that session's own hook runs. A fresh heartbeat
    // with a stale presence row was stamped by someone else's sweep.
    if (seen != null && now - seen >= threshold) return true;
    return now - agent.last_heartbeat_at >= threshold;
  }

  private presenceSeenAt(agentId: string): number | null {
    const common = this.coordDb.commonGitDir;
    if (!common) return null;
    if (!this.presenceLoad || this.presenceLoad.generation !== this.presenceGeneration || this.presenceLoad.common !== common) {
      let byAgent = new Map<string, number>();
      try { byAgent = presenceLastSeenByAgent(common); } catch { byAgent = new Map(); }
      this.presenceLoad = { generation: this.presenceGeneration, common, byAgent };
    }
    if (!this.presenceLoad.byAgent.has(agentId)) return null;
    return this.presenceLoad.byAgent.get(agentId) ?? null;
  }

  private ephemeralAgentIds(): Set<string> {
    const rows = this.coordDb.db.prepare("SELECT key FROM meta WHERE key LIKE 'ephemeral_agent:%' AND value = '1'")
      .all() as Array<{ key: string }>;
    return new Set(rows.map(r => r.key.slice('ephemeral_agent:'.length)));
  }

  private isEphemeralAgent(agentId: string): boolean {
    const row = this.coordDb.db.prepare("SELECT value FROM meta WHERE key = ?")
      .get(`ephemeral_agent:${agentId}`) as { value: string } | undefined;
    return row?.value === '1';
  }

  public reapDeadAgents(): string[] {
    this.presenceGeneration++;
    try { this.purgeIgnoredClaims(); } catch { /* Housekeeping must never block a session. */ }
    const now = Date.now();
    const agents = this.coordDb.db.prepare("SELECT * FROM agents WHERE status='active'").all() as unknown as AgentRecord[];
    const ephemeralIds = this.ephemeralAgentIds();
    const liveness = new Map<string, boolean>();
    const toExtend: string[] = [];
    const candidates = agents.filter((a) => {
      const key = `${a.pid}:${a.pid_start_time}`;
      if (!liveness.has(key)) liveness.set(key, FencingAndAgentManager.isProcessAlive(a.pid, a.pid_start_time));
      const alive = Boolean(liveness.get(key));
      if (!alive) return true;
      // An idle auto-session whose desktop process is still open is not a peer.
      if (this.isIdleSession(a, now)) return true;
      if (a.lease_expires_at <= now) {
        if (a.id.startsWith('auto-') && !ephemeralIds.has(a.id)) {
          toExtend.push(a.id);
          return false;
        }
        return true;
      }
      return false;
    });
    if (toExtend.length) {
      const nextExpiry = now + 30 * 60 * 1000;
      this.coordDb.withTransaction(() => {
        for (const id of toExtend) {
          const current = this.getAgent(id);
          if (!current || current.status !== 'active') continue;
          this.coordDb.db.prepare("UPDATE agents SET lease_expires_at=? WHERE id=? AND status='active'").run(nextExpiry, id);
          this.extendOwnedClaims(id, current.lease_expires_at, nextExpiry);
        }
      });
    }
    // Drop overlap warnings for peers that are actually gone. A live auto-session whose
    // lease just lapsed is extended above and must keep the conflicts it still owns.
    try {
      this.coordDb.db.prepare(`DELETE FROM conflicts WHERE agent_a IN (SELECT id FROM agents WHERE last_heartbeat_at < ? OR lease_expires_at < ?)
        OR agent_b IN (SELECT id FROM agents WHERE last_heartbeat_at < ? OR lease_expires_at < ?)`)
        .run(now - FencingAndAgentManager.IDLE_CONFLICT_MS, now, now - FencingAndAgentManager.IDLE_CONFLICT_MS, now);
    } catch { /* Housekeeping must never block a session. */ }
    if (!candidates.length) return [];
    const reaped = this.coordDb.withTransaction(() => {
      const ids: string[] = [];
      for (const previous of candidates) {
        const current = this.getAgent(previous.id);
        // Recheck after taking the writer lock: a heartbeat or replacement may have won.
        if (!current || current.status !== 'active' || current.registered_at !== previous.registered_at ||
            current.pid !== previous.pid || current.pid_start_time !== previous.pid_start_time) continue;
        const idle = this.isIdleSession(current, Date.now());
        if (!idle && current.lease_expires_at > Date.now() && FencingAndAgentManager.isProcessAlive(current.pid, current.pid_start_time)) continue;
        this.reclaim(current.id, 'dead', idle ? 'idle_session' : 'process_died_or_lease_expired');
        ids.push(current.id);
      }
      return ids;
    });
    for (const id of reaped) this.cleanupReclaimedArtifacts(id);
    return reaped;
  }

  /**
   * Operator escape hatch: release an agent's claims and mark it dead without its session token.
   * Used by `kith session clear` for an auto-session whose capability was lost or is stuck.
   */
  public forceReclaimAgent(agentId: string, reason = 'manual_clear'): boolean {
    const reclaimed = this.coordDb.withTransaction(() => {
      const agent = this.getAgent(agentId);
      if (!agent || agent.status !== 'active') return false;
      this.reclaim(agentId, 'dead', reason);
      return true;
    });
    if (reclaimed) this.cleanupReclaimedArtifacts(agentId);
    return reclaimed;
  }

  /** Delete recorded conflicts involving `agentId`, or every conflict when omitted. */
  public clearConflicts(agentId?: string): number {
    return this.coordDb.withTransaction(() => {
      const r = agentId
        ? this.coordDb.db.prepare('DELETE FROM conflicts WHERE agent_a=? OR agent_b=?').run(agentId, agentId)
        : this.coordDb.db.prepare('DELETE FROM conflicts').run();
      return Number(r.changes);
    });
  }

  public completeAgentSession(agentId: string): void {
    this.coordDb.withTransaction(() => { this.assertSession(agentId); this.reclaim(agentId, 'completed', 'session_completed'); });
    this.capabilities.delete(agentId);
    this.cleanupReclaimedArtifacts(agentId);
  }

  public abandonAgentSession(agentId: string): void {
    this.coordDb.withTransaction(() => { this.assertSession(agentId); this.reclaim(agentId, 'dead', 'client_disconnected'); });
    this.capabilities.delete(agentId);
    this.cleanupReclaimedArtifacts(agentId);
  }

  /** Best-effort removal of ephemeral shadow indexes and delta-seen state for a reclaimed agent. */
  private cleanupReclaimedArtifacts(agentId: string): void {
    const safeId = agentId.replace(/[^a-zA-Z0-9_-]/g, '_');
    const prefix = `${safeId}-`;
    try {
      const indexDir = path.join(this.coordDb.coordDir, 'shadow-index');
      if (fs.existsSync(indexDir)) {
        for (const entry of fs.readdirSync(indexDir, { withFileTypes: true })) {
          if (!entry.isFile() || !entry.name.startsWith(prefix)) continue;
          if (!entry.name.endsWith('.index') && !entry.name.endsWith('.index.base')) continue;
          try { fs.unlinkSync(path.join(indexDir, entry.name)); } catch { /* Best effort. */ }
        }
      }
    } catch { /* Best effort. */ }
    try {
      const seenFile = path.join(this.coordDb.coordDir, 'delta-seen', `${safeId}.json`);
      if (fs.existsSync(seenFile)) fs.unlinkSync(seenFile);
    } catch { /* Best effort. */ }
  }

  private reclaim(agentId: string, status: 'dead' | 'completed', reason: string): void {
    const epoch = this.coordDb.nextFencingToken();
    const now = Date.now();
    // Record what was in flight before the claims that describe it are released. Never let this block reclaim.
    if (status === 'dead') { try { captureAbandoned(this.coordDb, agentId, reason); } catch { /* Best effort. */ } }
    this.coordDb.db.prepare('UPDATE agents SET status=?, last_heartbeat_at=? WHERE id=?').run(status, now, agentId);
    this.coordDb.db.prepare('DELETE FROM meta WHERE key=?').run(`ephemeral_agent:${agentId}`);
    this.coordDb.db.prepare('DELETE FROM locks WHERE owner_agent_id=?').run(agentId);
    this.coordDb.db.prepare('DELETE FROM resources WHERE owner_agent_id=?').run(agentId);
    this.coordDb.db.prepare('DELETE FROM mutex_waiters WHERE owner_agent_id=?').run(agentId);
    // Live command guards survive session expiry until their process group has stopped.
    this.coordDb.db.prepare('DELETE FROM conflicts WHERE agent_a=? OR agent_b=?').run(agentId, agentId);
    if (status === 'dead') {
      this.coordDb.db.prepare("UPDATE tasks SET status='queued', owner_agent_id=NULL, fencing_token=NULL, updated_at=? WHERE owner_agent_id=? AND status='active'")
        .run(now, agentId);
    } else {
      this.coordDb.db.prepare("UPDATE tasks SET status='done', updated_at=? WHERE owner_agent_id=? AND status='active'")
        .run(now, agentId);
    }
    this.coordDb.logEvent(agentId, `agent_${status}`, { reason, newFencingEpoch: epoch });
  }

  public verifyFencingToken(resourceId: string, provided: number, expected: number): void {
    if (provided !== expected) throw new StaleFencingTokenError(resourceId, provided, expected);
  }

  private hash(token: string): string { return crypto.createHash('sha256').update(token).digest('hex'); }
}

function formatIdleAge(ms: number): string {
  const minutes = Math.max(0, Math.round(ms / 60_000));
  if (minutes < 1) return 'less than a minute';
  if (minutes < 60) return `${minutes} minute${minutes === 1 ? '' : 's'}`;
  const hours = Math.round(minutes / 60);
  return `${hours} hour${hours === 1 ? '' : 's'}`;
}

/** Same overlap rule as lock acquisition, inlined so fencing does not import the lock engine. */
function claimPatternsOverlap(rawA: string, rawB: string): boolean {
  const decode = (value: string) => {
    if (value.startsWith('symbol:')) {
      const match = /^symbol:(.+)#([A-Za-z_$][A-Za-z0-9_$]*)$/.exec(value);
      if (!match) throw new Error('Invalid symbol scope');
      scopeSegments(match[1], true);
      return { file: match[1], symbol: match[2], literal: true };
    }
    const literal = value.startsWith('file:');
    const file = literal ? value.slice(5) : value;
    scopeSegments(file, literal);
    return { file, symbol: null as string | null, literal };
  };
  try {
    const a = decode(rawA);
    const b = decode(rawB);
    if (a.symbol && b.symbol) return a.file === b.file && a.symbol === b.symbol;
    return scopesOverlap(a.file, b.file, a.literal, b.literal);
  } catch {
    return true;
  }
}
