import * as vscode from 'vscode';
import fs from 'node:fs';
import path from 'node:path';
import { runJson } from './runtime';

export interface FleetLock { owner_agent_id: string; pattern: string; mode?: string; expires_at?: number }
export interface FleetConflict { agent_a: string; agent_b: string; file_path: string; severity?: string }
export interface FleetAgent { id: string; client?: string; status?: string; pid?: number; worktree_path?: string; branch?: string; lease_expires_at?: number; last_heartbeat_at?: number }
export interface FleetPresencePeer { sessionKey: string; agentId?: string; client?: string; pid?: number; touchedFiles?: string[]; recentFiles?: string[]; lastSeenAt?: number }
export interface FleetMerge { agent_id?: string; branch?: string; worktree_path?: string; status?: string; diagnostics_output?: string }
export interface FleetResource { type: string; name: string; value: string; owner_agent_id: string }
export interface FleetTask { id: string; title: string; status: string; owner_agent_id?: string | null }
export interface FleetWorktree { path: string; label?: string; activity?: string; agentIds?: string[]; dirtyFiles?: number | null; sharedDirtyPaths?: number }
export interface FleetWorktreeRegistration { agentId: string; worktreePath: string; dirty?: boolean }
export interface SetupStatus { claudeHooks: boolean; cursorHooks: boolean; autostart: boolean }

export type AgentSessionState = 'blocked' | 'working' | 'ready' | 'idle';

export interface DerivedSessionState {
  state: AgentSessionState;
  label: string;
  reason: string | null;
}

export const ACTIVE_ACTIVITY_WINDOW_MS = 5 * 60 * 1000;

const SESSION_STATE_RANK: Record<AgentSessionState, number> = {
  blocked: 0,
  ready: 1,
  working: 2,
  idle: 3,
};

export interface FleetHealthAdvisory {
  code: 'cloud_sync_conflict' | 'cloud_sync_path' | 'large_database';
  message: string;
  action: 'repair' | 'gc' | 'external_state';
}

export interface FleetSnapshot {
  root: string;
  state: string;
  workflowMode?: 'main' | 'worktrees';
  workflowModeConfigured?: boolean;
  observedAt?: number;
  error?: string;
  agents: FleetAgent[];
  ephemeralAgentIds?: string[];
  presencePeers?: FleetPresencePeer[];
  locks: FleetLock[];
  conflicts: FleetConflict[];
  mergeQueue: FleetMerge[];
  resources: FleetResource[];
  tasks: FleetTask[];
  worktrees?: FleetWorktree[];
  worktreeRegistrations?: FleetWorktreeRegistration[];
  healthAdvisories?: FleetHealthAdvisory[];
}

export interface FleetSummary {
  activeAgents: number;
  soloPeers: number;
  liveLocks: number;
  conflicts: number;
  pendingMerges: number;
  blockedAgents: number;
}

export interface AgentVisual {
  badge: string;
  colorId: string;
  displayName: string;
}

const AGENT_COLORS = [
  'charts.blue',
  'charts.purple',
  'charts.orange',
  'charts.green',
  'charts.yellow',
] as const;

function clientLabel(client?: string, agentId?: string): string {
  const raw = (client && client !== 'unknown' && client !== 'auto' ? client : '')
    || (/^auto-([a-z0-9_-]+)-[0-9a-f]{8}$/i.exec(agentId ?? '')?.[1] ?? '')
    || (/^(claude|codex|cursor|opencode|gemini)(?:[-_:]|$)/i.exec(agentId ?? '')?.[1] ?? '');
  const lower = raw.toLowerCase();
  if (lower.includes('claude')) return 'Claude';
  if (lower.includes('codex')) return 'Codex';
  if (lower.includes('cursor')) return 'Cursor';
  if (lower.includes('opencode')) return 'OpenCode';
  if (lower.includes('gemini')) return 'Gemini';
  if (lower === 'cli') return 'CLI';
  return raw ? raw[0].toUpperCase() + raw.slice(1) : 'Agent';
}

function clientLetter(label: string): string {
  if (label === 'Claude') return 'C';
  if (label === 'Codex') return 'X';
  if (label === 'Cursor') return 'U';
  if (label === 'OpenCode') return 'O';
  if (label === 'Gemini') return 'G';
  return 'A';
}

function customRoleSuffix(agentId: string, label: string): string | null {
  if (!agentId || /^auto-/i.test(agentId) || /^(?:cli|pid)-\d+$/i.test(agentId)) return null;
  const prefix = new RegExp(`^${label.toLowerCase()}[-_:]`, 'i');
  const stripped = agentId.replace(prefix, '').trim();
  return stripped && stripped.toLowerCase() !== label.toLowerCase() ? stripped : null;
}

function buildAgentVisuals(
  active: FleetAgent[],
  soloPeers: FleetPresencePeer[],
  tasks: FleetTask[],
  ephemeralSet: Set<string>
): Map<string, AgentVisual> {
  const visuals = new Map<string, AgentVisual>();
  const letterCounts = new Map<string, number>();
  let colorIndex = 0;

  const assign = (id: string, client: string | undefined, isSolo = false) => {
    if (visuals.has(id)) return;
    const label = clientLabel(client, id);
    const letter = clientLetter(label);
    const num = (letterCounts.get(letter) ?? 0) + 1;
    letterCounts.set(letter, num);
    const badge = `${letter}${num}`;
    const colorId = AGENT_COLORS[colorIndex++ % AGENT_COLORS.length];
    const task = tasks.find(t => t.status === 'active' && t.owner_agent_id === id);
    const role = customRoleSuffix(id, label);
    let displayName: string;
    if (task?.title) {
      const title = task.title.length > 36 ? `${task.title.slice(0, 35)}…` : task.title;
      displayName = `${label} · ${title}`;
    } else if (ephemeralSet.has(id)) {
      displayName = `${label} (subagent #${num})`;
    } else if (isSolo) {
      displayName = `${label} (solo · watching)`;
    } else if (role) {
      displayName = `${label} (${role})`;
    } else {
      displayName = `${label} #${num}`;
    }
    visuals.set(id, { badge, colorId, displayName });
  };

  for (const a of active) assign(a.id, a.client, false);
  for (const p of soloPeers) assign(p.agentId || p.sessionKey, p.client, true);
  return visuals;
}

function realPathOrSelf(target: string): string {
  const resolved = path.resolve(target);
  try { return fs.realpathSync.native(resolved); } catch { /* walk up to nearest existing parent */ }
  const tail: string[] = [];
  let cur = resolved;
  while (true) {
    const parent = path.dirname(cur);
    tail.unshift(path.basename(cur));
    if (parent === cur) return resolved;
    cur = parent;
    try {
      return path.join(fs.realpathSync.native(cur), ...tail);
    } catch { /* continue walking */ }
  }
}

function activeAgentsFor(snapshot: FleetSnapshot): FleetAgent[] {
  const observedAt = snapshot.observedAt ?? Date.now();
  const ephemeralSet = new Set(snapshot.ephemeralAgentIds ?? []);
  return snapshot.agents.filter(a => {
    if (a.status !== 'active') return false;
    if (ephemeralSet.has(a.id) && typeof a.lease_expires_at === 'number' && a.lease_expires_at <= observedAt) {
      return false;
    }
    return true;
  });
}

function soloPeersFor(snapshot: FleetSnapshot, active: FleetAgent[]): FleetPresencePeer[] {
  const peers = Array.isArray(snapshot.presencePeers) ? snapshot.presencePeers : [];
  if (!peers.length) return [];
  const activeIds = new Set(active.map(a => a.id));
  const activePids = new Set(active.map(a => a.pid).filter((p): p is number => typeof p === 'number'));
  return peers.filter(p => {
    if (p.agentId && activeIds.has(p.agentId)) return false;
    const isScoped = typeof p.sessionKey === 'string' && p.sessionKey.includes('::');
    if (!isScoped && typeof p.pid === 'number' && activePids.has(p.pid)) return false;
    return true;
  });
}

function liveLocksFor(snapshot: FleetSnapshot): FleetLock[] {
  const observedAt = snapshot.observedAt ?? Date.now();
  return snapshot.locks.filter(l => typeof l.expires_at !== 'number' || l.expires_at > observedAt);
}

export interface FleetViewModelClaim {
  pattern: string;
  normalized: string;
  mode: string;
  clickable: boolean;
  openRoot: string;
}

export interface FleetViewModelAgent {
  id: string;
  badge: string;
  colorId: string;
  client: string;
  displayName: string;
  role: string | null;
  taskTitle: string | null;
  branch: string | null;
  worktreeName: string | null;
  lastSeenAt: number | null;
  sessionState: AgentSessionState;
  stateLabel: string;
  stateReason: string | null;
  solo: boolean;
  subagent: boolean;
  canRelease: boolean;
  claims: FleetViewModelClaim[];
  recentFiles: FleetViewModelClaim[];
}

export interface FleetViewModelConflict {
  filePath: string;
  fileName: string;
  dirPath: string;
  severity: string;
  agentA: { id: string; badge: string; colorId: string; name: string };
  agentB: { id: string; badge: string; colorId: string; name: string };
  clickable: boolean;
}

export interface FleetViewModelRepo {
  root: string;
  name: string;
  state: string;
  workflowMode: 'main' | 'worktrees';
  error: string | null;
  observedAt: number;
  conflicts: FleetViewModelConflict[];
  agents: FleetViewModelAgent[];
  unownedClaims: Array<FleetViewModelClaim & { owner: string }>;
  failedMerges: Array<{ branch: string; summary: string }>;
  activeMerges: Array<{ branch: string; status: string }>;
  openTasks: Array<{ id: string; title: string; status: string; ownerBadge: string | null; ownerColor: string | null; ownerName: string | null }>;
  resources: Array<{ type: string; name: string; value: string; ownerBadge: string | null; ownerColor: string | null; ownerName: string }>;
  healthAdvisories: FleetHealthAdvisory[];
}

export function deriveAgentSessionState(input: {
  observedAt: number;
  lastSeenAt: number | null;
  conflicts: FleetConflict[];
  failedMerge: boolean;
  testingMerge: boolean;
  queuedMerge: boolean;
  hasBlockedTask: boolean;
  hasActiveTask: boolean;
  claimCount: number;
  touchedFileCount: number;
  dirtyFiles: number | null;
  dirtyRegistration: boolean;
}): DerivedSessionState {
  if (input.conflicts.length > 0) {
    const first = normalizeClaimPattern(input.conflicts[0].file_path);
    const base = first ? path.posix.basename(first) : 'file';
    const reason = input.conflicts.length === 1
      ? `Conflict on ${base}`
      : `${input.conflicts.length} active conflicts`;
    return { state: 'blocked', label: 'Blocked', reason };
  }
  if (input.failedMerge) {
    return { state: 'blocked', label: 'Blocked', reason: 'Merge check failed' };
  }
  if (input.hasBlockedTask) {
    return { state: 'blocked', label: 'Blocked', reason: 'Task blocked' };
  }
  if (input.testingMerge) {
    return { state: 'working', label: 'Working', reason: 'Verifying merge' };
  }

  const ageMs = typeof input.lastSeenAt === 'number' && Number.isFinite(input.lastSeenAt) && input.lastSeenAt > 0
    ? Math.max(0, input.observedAt - input.lastSeenAt)
    : null;
  const isRecent = ageMs !== null && ageMs <= ACTIVE_ACTIVITY_WINDOW_MS;
  const isQuiet = ageMs !== null && ageMs > ACTIVE_ACTIVITY_WINDOW_MS;
  const dirtyCount = typeof input.dirtyFiles === 'number' && input.dirtyFiles > 0 ? input.dirtyFiles : 0;
  const hasDirtyWork = dirtyCount > 0 || input.dirtyRegistration;

  if (isRecent) {
    return { state: 'working', label: 'Working', reason: null };
  }

  if (isQuiet) {
    if (input.queuedMerge) {
      return { state: 'ready', label: 'Ready for review', reason: 'Queued for merge' };
    }
    if (dirtyCount > 0) {
      return {
        state: 'ready',
        label: 'Ready for review',
        reason: `${dirtyCount} changed file${dirtyCount === 1 ? '' : 's'}`,
      };
    }
    if (input.dirtyRegistration) {
      return { state: 'ready', label: 'Ready for review', reason: 'Uncommitted changes' };
    }
    if (input.hasActiveTask || input.claimCount > 0 || input.touchedFileCount > 0) {
      return { state: 'ready', label: 'Ready for review', reason: null };
    }
    return { state: 'idle', label: 'Idle', reason: null };
  }

  if (input.hasActiveTask || input.claimCount > 0) {
    return { state: 'working', label: 'Working', reason: null };
  }
  if (input.queuedMerge) {
    return { state: 'ready', label: 'Ready for review', reason: 'Queued for merge' };
  }
  if (hasDirtyWork) {
    return {
      state: 'ready',
      label: 'Ready for review',
      reason: dirtyCount > 0 ? `${dirtyCount} changed file${dirtyCount === 1 ? '' : 's'}` : 'Uncommitted changes',
    };
  }
  return { state: 'idle', label: 'Idle', reason: null };
}

function isConcretePattern(pattern: string): boolean {
  const clean = normalizeClaimPattern(pattern);
  return Boolean(clean && !/[*?]/.test(clean));
}

export function buildFleetViewModel(snapshot: FleetSnapshot): FleetViewModelRepo {
  const observedAt = snapshot.observedAt ?? Date.now();
  const active = activeAgentsFor(snapshot);
  const solo = soloPeersFor(snapshot, active);
  const liveLocks = liveLocksFor(snapshot);
  const ephemeralSet = new Set(snapshot.ephemeralAgentIds ?? []);
  const visuals = buildAgentVisuals(active, solo, snapshot.tasks, ephemeralSet);
  const openTasksRaw = snapshot.tasks.filter(t => t.status !== 'done');
  const pendingMerges = snapshot.mergeQueue.filter(m => m.status !== 'merged');
  const presencePeers = Array.isArray(snapshot.presencePeers) ? snapshot.presencePeers : [];
  const worktrees = Array.isArray(snapshot.worktrees) ? snapshot.worktrees : [];
  const registrations = Array.isArray(snapshot.worktreeRegistrations) ? snapshot.worktreeRegistrations : [];

  const matchesMerge = (
    merge: FleetMerge,
    agentId: string,
    branch?: string | null,
    worktreePath?: string | null
  ): boolean => {
    if (merge.agent_id && merge.agent_id === agentId) return true;
    if (branch && merge.branch && merge.branch === branch) return true;
    if (worktreePath && merge.worktree_path) {
      return realPathOrSelf(merge.worktree_path) === realPathOrSelf(worktreePath);
    }
    return false;
  };

  const dirtyFilesForAgent = (agentId: string, worktreePath?: string | null): number | null => {
    const resolved = worktreePath ? realPathOrSelf(worktreePath) : null;
    for (const wt of worktrees) {
      const byPath = resolved !== null && wt.path && realPathOrSelf(wt.path) === resolved;
      const byAgent = Array.isArray(wt.agentIds) && wt.agentIds.includes(agentId);
      if ((byPath || byAgent) && typeof wt.dirtyFiles === 'number') {
        return wt.dirtyFiles;
      }
    }
    return null;
  };

  const resolvePeer = (id: string) => {
    const v = visuals.get(id);
    const label = clientLabel(active.find(a => a.id === id)?.client, id);
    const role = customRoleSuffix(id, label);
    const shortName = role ? `${label} (${role})` : label;
    if (v) return { id, badge: v.badge, colorId: v.colorId, name: shortName };
    return { id, badge: clientLetter(label), colorId: 'charts.blue', name: shortName };
  };

  const conflicts: FleetViewModelConflict[] = snapshot.conflicts.slice(0, 20).map(c => {
    const normalized = normalizeClaimPattern(c.file_path);
    const slash = normalized.lastIndexOf('/');
    return {
      filePath: c.file_path,
      fileName: slash >= 0 ? normalized.slice(slash + 1) : normalized,
      dirPath: slash >= 0 ? normalized.slice(0, slash + 1) : '',
      severity: c.severity ?? 'conflict',
      agentA: resolvePeer(c.agent_a),
      agentB: resolvePeer(c.agent_b),
      clickable: isConcretePattern(c.file_path),
    };
  });

  const agents: FleetViewModelAgent[] = active.map(a => {
    const visual = visuals.get(a.id)!;
    const label = clientLabel(a.client, a.id);
    const role = customRoleSuffix(a.id, label);
    const activeTask = openTasksRaw.find(t => t.status === 'active' && t.owner_agent_id === a.id);
    const hasBlockedTask = openTasksRaw.some(t => t.status === 'blocked' && t.owner_agent_id === a.id);
    const claimRoot = a.worktree_path || snapshot.root;
    const claims: FleetViewModelClaim[] = liveLocks
      .filter(l => l.owner_agent_id === a.id)
      .slice(0, 20)
      .map(l => ({
        pattern: l.pattern,
        normalized: normalizeClaimPattern(l.pattern),
        mode: l.mode ?? 'exclusive',
        clickable: isConcretePattern(l.pattern),
        openRoot: claimRoot,
      }));
    const matchedPeer =
      presencePeers.find(p => p.agentId && p.agentId === a.id) ??
      (!ephemeralSet.has(a.id)
        ? presencePeers.find(
            p => !(typeof p.sessionKey === 'string' && p.sessionKey.includes('::')) &&
              typeof a.pid === 'number' && typeof p.pid === 'number' && p.pid === a.pid
          )
        : undefined);
    const heartbeatTs = typeof a.last_heartbeat_at === 'number' && a.last_heartbeat_at > 0 ? a.last_heartbeat_at : null;
    const peerTs = typeof matchedPeer?.lastSeenAt === 'number' && matchedPeer.lastSeenAt > 0 ? matchedPeer.lastSeenAt : null;
    const lastSeenAt = heartbeatTs !== null && peerTs !== null
      ? Math.max(heartbeatTs, peerTs)
      : (heartbeatTs ?? peerTs);
    const agentConflicts = snapshot.conflicts.filter(c => c.agent_a === a.id || c.agent_b === a.id);
    const agentMerges = pendingMerges.filter(m => matchesMerge(m, a.id, a.branch, a.worktree_path));
    const registration = registrations.find(r => r.agentId === a.id);
    const derived = deriveAgentSessionState({
      observedAt,
      lastSeenAt,
      conflicts: agentConflicts,
      failedMerge: agentMerges.some(m => m.status === 'failed'),
      testingMerge: agentMerges.some(m => m.status === 'testing'),
      queuedMerge: agentMerges.some(m => m.status === 'queued'),
      hasBlockedTask,
      hasActiveTask: Boolean(activeTask),
      claimCount: claims.length,
      touchedFileCount: matchedPeer?.touchedFiles?.length ?? 0,
      dirtyFiles: dirtyFilesForAgent(a.id, a.worktree_path),
      dirtyRegistration: Boolean(registration?.dirty),
    });
    return {
      id: a.id,
      badge: visual.badge,
      colorId: visual.colorId,
      client: label,
      displayName: visual.displayName,
      role,
      taskTitle: activeTask?.title ?? null,
      branch: a.branch ?? null,
      worktreeName: a.worktree_path ? path.basename(a.worktree_path) : null,
      lastSeenAt,
      sessionState: derived.state,
      stateLabel: derived.label,
      stateReason: derived.reason,
      solo: false,
      subagent: ephemeralSet.has(a.id),
      canRelease: true,
      claims,
      recentFiles: [],
    };
  });

  for (const peer of solo) {
    const key = peer.agentId || peer.sessionKey;
    const visual = visuals.get(key)!;
    const label = clientLabel(peer.client, key);
    const files = (peer.touchedFiles?.length ? peer.touchedFiles : peer.recentFiles) ?? [];
    const lastSeenAt = typeof peer.lastSeenAt === 'number' && peer.lastSeenAt > 0 ? peer.lastSeenAt : null;
    const peerConflicts = snapshot.conflicts.filter(c => c.agent_a === key || c.agent_b === key);
    const peerMerges = pendingMerges.filter(m => matchesMerge(m, key, null, null));
    const derived = deriveAgentSessionState({
      observedAt,
      lastSeenAt,
      conflicts: peerConflicts,
      failedMerge: peerMerges.some(m => m.status === 'failed'),
      testingMerge: peerMerges.some(m => m.status === 'testing'),
      queuedMerge: peerMerges.some(m => m.status === 'queued'),
      hasBlockedTask: false,
      hasActiveTask: false,
      claimCount: 0,
      touchedFileCount: peer.touchedFiles?.length ?? 0,
      dirtyFiles: dirtyFilesForAgent(key, null),
      dirtyRegistration: false,
    });
    agents.push({
      id: key,
      badge: visual.badge,
      colorId: visual.colorId,
      client: label,
      displayName: visual.displayName,
      role: null,
      taskTitle: null,
      branch: null,
      worktreeName: null,
      lastSeenAt,
      sessionState: derived.state,
      stateLabel: derived.label,
      stateReason: derived.reason,
      solo: true,
      subagent: false,
      canRelease: false,
      claims: [],
      recentFiles: files.slice(0, 8).map(file => ({
        pattern: file,
        normalized: normalizeClaimPattern(file),
        mode: 'recent',
        clickable: isConcretePattern(file),
        openRoot: snapshot.root,
      })),
    });
  }

  agents.sort((left, right) => SESSION_STATE_RANK[left.sessionState] - SESSION_STATE_RANK[right.sessionState]);

  const unownedClaims = liveLocks
    .filter(l => !active.some(a => a.id === l.owner_agent_id))
    .slice(0, 20)
    .map(l => ({
      pattern: l.pattern,
      normalized: normalizeClaimPattern(l.pattern),
      mode: l.mode ?? 'exclusive',
      clickable: isConcretePattern(l.pattern),
      openRoot: snapshot.root,
      owner: l.owner_agent_id,
    }));

  const failedMerges = pendingMerges
    .filter(m => m.status === 'failed')
    .slice(0, 5)
    .map(m => {
      const firstLine = typeof m.diagnostics_output === 'string'
        ? m.diagnostics_output.split(/\r?\n/).map(line => line.trim()).find(Boolean) ?? ''
        : '';
      return {
        branch: m.branch ?? m.agent_id ?? 'integration',
        summary: firstLine.length > 100 ? `${firstLine.slice(0, 97)}...` : firstLine,
      };
    });

  const activeMerges = pendingMerges
    .filter(m => m.status !== 'failed')
    .slice(0, 10)
    .map(m => ({
      branch: m.branch ?? m.agent_id ?? 'entry',
      status: m.status ?? 'queued',
    }));

  const openTasks = openTasksRaw.slice(0, 12).map(t => {
    const owner = t.owner_agent_id ? visuals.get(t.owner_agent_id) : undefined;
    return {
      id: t.id,
      title: t.title,
      status: t.status,
      ownerBadge: owner?.badge ?? null,
      ownerColor: owner?.colorId ?? null,
      ownerName: owner?.displayName ?? t.owner_agent_id ?? null,
    };
  });

  const resources = snapshot.resources.slice(0, 10).map(r => {
    const owner = visuals.get(r.owner_agent_id);
    return {
      type: r.type,
      name: r.name,
      value: r.value,
      ownerBadge: owner?.badge ?? null,
      ownerColor: owner?.colorId ?? null,
      ownerName: owner?.displayName ?? r.owner_agent_id,
    };
  });

  return {
    root: snapshot.root,
    name: path.basename(snapshot.root) || snapshot.root,
    state: snapshot.state,
    workflowMode: snapshot.workflowMode ?? 'worktrees',
    error: snapshot.error ?? null,
    observedAt: snapshot.observedAt ?? Date.now(),
    conflicts,
    agents,
    unownedClaims,
    failedMerges,
    activeMerges,
    openTasks,
    resources,
    healthAdvisories: Array.isArray(snapshot.healthAdvisories) ? snapshot.healthAdvisories : [],
  };
}

export function summarizeFleet(snapshots: FleetSnapshot[]): FleetSummary {
  let activeAgents = 0;
  let soloPeers = 0;
  let liveLocks = 0;
  let conflicts = 0;
  let pendingMerges = 0;
  let blockedAgents = 0;
  for (const s of snapshots) {
    const active = activeAgentsFor(s);
    activeAgents += active.length;
    soloPeers += soloPeersFor(s, active).length;
    liveLocks += liveLocksFor(s).length;
    conflicts += s.conflicts.length;
    pendingMerges += s.mergeQueue.filter(m => m.status !== 'merged').length;
    const repo = buildFleetViewModel(s);
    blockedAgents += repo.agents.filter(a => a.sessionState === 'blocked').length;
  }
  return { activeAgents, soloPeers, liveLocks, conflicts, pendingMerges, blockedAgents };
}

/**
 * Read-only `kith status --offline --coordination-only --json`: a private snapshot that never
 * creates or migrates state and skips redundant Git worktree scans already performed by `watch`.
 */
export async function fetchFleetStatus(
  executable: string, launcher: string, folder: string, signal: AbortSignal
): Promise<FleetSnapshot> {
  const result = await runJson(
    executable,
    launcher,
    ['status', '--offline', '--coordination-only', '--json', '--repo', folder],
    signal
  ) as Record<string, any>;
  const observedAt = typeof result.observedAt === 'number' ? result.observedAt : Date.now();
  if (Array.isArray(result.repos)) {
    const first = result.repos[0] as Record<string, any> | undefined;
    if (!first) {
      return {
        root: folder,
        state: 'missing',
        workflowMode: 'main',
        observedAt,
        agents: [],
        locks: [],
        conflicts: [],
        mergeQueue: [],
        resources: [],
        tasks: [],
      };
    }
    const sessions = Array.isArray(first.sessions) ? first.sessions : [];
    const ephemeralAgentIds = sessions.filter((s: any) => s?.ephemeral).map((s: any) => String(s.id));
    const agents: FleetAgent[] = sessions.map((s: any) => ({
      id: String(s.id),
      client: typeof s.client === 'string' ? s.client : undefined,
      status: String(s.status ?? 'active'),
      pid: typeof s.pid === 'number' ? s.pid : undefined,
      worktree_path: typeof s.worktreePath === 'string' && s.worktreePath ? s.worktreePath : undefined,
      branch: typeof s.branch === 'string' && s.branch ? s.branch : undefined,
      lease_expires_at: typeof s.leaseExpiresAt === 'number' ? s.leaseExpiresAt : undefined,
      last_heartbeat_at: typeof s.lastSeenAt === 'number' ? s.lastSeenAt : undefined,
    }));
    const locks: FleetLock[] = (Array.isArray(first.locks) ? first.locks : []).map((l: any) => ({
      owner_agent_id: String(l.ownerSessionId ?? ''),
      pattern: String(l.pattern ?? ''),
      mode: 'exclusive',
      expires_at: typeof l.expiresAt === 'number' ? l.expiresAt : undefined,
    }));
    const tasks: FleetTask[] = (Array.isArray(first.tasks) ? first.tasks : []).map((t: any) => ({
      id: String(t.id ?? ''),
      title: String(t.title ?? ''),
      status: String(t.status ?? 'active'),
      owner_agent_id: t.ownerSessionId ? String(t.ownerSessionId) : null,
    }));
    const mergeQueue: FleetMerge[] = (Array.isArray(first.integrations) ? first.integrations : []).map((m: any) => ({
      agent_id: m.sessionId ? String(m.sessionId) : undefined,
      branch: m.sourceBranch ? String(m.sourceBranch) : undefined,
      status: m.status ? String(m.status) : undefined,
      diagnostics_output: m.diagnostics ? String(m.diagnostics) : undefined,
    }));
    const resources: FleetResource[] = [
      ...(Array.isArray(first.mutexes) ? first.mutexes : []).map((m: any) => ({
        type: 'mutex',
        name: String(m.name ?? ''),
        value: 'locked',
        owner_agent_id: String(m.ownerSessionId ?? ''),
      })),
      ...(Array.isArray(first.ports) ? first.ports : []).map((p: any) => ({
        type: 'port',
        name: String(p.serviceName ?? ''),
        value: String(p.port ?? ''),
        owner_agent_id: String(p.ownerSessionId ?? ''),
      })),
    ];
    return {
      root: String(first.checkoutRoot ?? folder),
      state: 'ready',
      workflowMode: first.workflowMode === 'worktrees' ? 'worktrees' : 'main',
      workflowModeConfigured: true,
      observedAt,
      agents,
      ephemeralAgentIds,
      presencePeers: [],
      locks,
      conflicts: [],
      mergeQueue,
      resources,
      tasks,
      healthAdvisories: [],
    };
  }
  const ephemeralAgentIds = Array.isArray(result.ephemeralAgentIds)
    ? result.ephemeralAgentIds.filter((id: unknown): id is string => typeof id === 'string')
    : [];
  const rawLocks: FleetLock[] = Array.isArray(result.locks) ? result.locks : [];
  const liveLocks = rawLocks.filter(l => typeof l.expires_at !== 'number' || l.expires_at > observedAt);
  return {
    root: String(result.repository?.root ?? folder),
    state: String(result.state ?? 'unavailable'),
    workflowMode: result.workflowMode === 'main' ? 'main' : 'worktrees',
    workflowModeConfigured: typeof result.workflowModeConfigured === 'boolean' ? result.workflowModeConfigured : undefined,
    observedAt,
    ...(result.error ? { error: String(result.error) } : {}),
    agents: Array.isArray(result.agents) ? result.agents : [],
    ephemeralAgentIds,
    presencePeers: Array.isArray(result.presencePeers) ? result.presencePeers : [],
    locks: liveLocks,
    conflicts: Array.isArray(result.conflicts) ? result.conflicts : [],
    mergeQueue: Array.isArray(result.mergeQueue) ? result.mergeQueue : [],
    resources: Array.isArray(result.resources) ? result.resources : [],
    tasks: Array.isArray(result.tasks) ? result.tasks : [],
    worktreeRegistrations: Array.isArray(result.worktreeRegistrations) ? result.worktreeRegistrations : [],
    healthAdvisories: Array.isArray(result.healthAdvisories) ? result.healthAdvisories : [],
  };
}

// Kith scope grammar: slash-separated literals, * and ? within a segment, ** as a whole segment.
function globToRegExp(pattern: string, caseInsensitive = false): RegExp {
  const rawSegments = pattern.replace(/^\/+/, '').split('/').filter(s => s && s !== '.');
  const segments = rawSegments.filter((seg, idx) => !(seg === '**' && rawSegments[idx - 1] === '**'));
  if (!segments.length) return /^$/;
  if (segments.length === 1 && segments[0] === '**') return /^.*$/;
  let source = '^';
  let prevGlobstar = false;
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i];
    const last = i === segments.length - 1;
    if (seg === '**') {
      if (last) source += i === 0 ? '.*$' : '(?:/.*)?$';
      else source += (i === 0 ? '' : '/') + '(?:[^/]+/)*';
      prevGlobstar = true;
      continue;
    }
    if (i > 0 && !prevGlobstar) source += '/';
    for (const ch of seg) {
      if (ch === '*') source += '[^/]*';
      else if (ch === '?') source += '[^/]';
      else source += ch.replace(/[.+^${}()|[\]\\]/g, '\\$&');
    }
    if (last) source += '$';
    prevGlobstar = false;
  }
  return new RegExp(source, caseInsensitive ? 'i' : '');
}

export function normalizeClaimPattern(pattern: string): string {
  let cleaned = pattern.trim();
  if (cleaned.startsWith('symbol:')) {
    const hash = cleaned.indexOf('#');
    cleaned = hash > 7 ? cleaned.slice(7, hash) : cleaned.slice(7);
  } else if (cleaned.startsWith('file:')) {
    cleaned = cleaned.slice(5);
  }
  return cleaned.replace(/^\/+/, '');
}

export function pathMatchesClaim(pattern: string, relPath: string): boolean {
  const normalized = normalizeClaimPattern(pattern);
  if (!normalized) return false;
  const rel = relPath.split(path.sep).join('/').replace(/^\/+/, '');
  if (!rel) return false;
  try {
    const caseInsensitive = process.platform === 'darwin' || process.platform === 'win32';
    return globToRegExp(normalized, caseInsensitive).test(rel);
  } catch {
    return false;
  }
}

interface MatchRule {
  regex: RegExp | null;
  raw: string;
  owner: string;
  badge: string;
  colorId: string;
  displayName: string;
  conflict?: FleetConflict;
}

function rulesFor(snapshot: FleetSnapshot): MatchRule[] {
  const active = activeAgentsFor(snapshot);
  const solo = soloPeersFor(snapshot, active);
  const ephemeralSet = new Set(snapshot.ephemeralAgentIds ?? []);
  const visuals = buildAgentVisuals(active, solo, snapshot.tasks, ephemeralSet);
  const rules: MatchRule[] = [];
  for (const lock of liveLocksFor(snapshot)) {
    if (!lock.owner_agent_id || !lock.pattern) continue;
    const raw = normalizeClaimPattern(lock.pattern);
    if (!raw) continue;
    const visual = visuals.get(lock.owner_agent_id) ?? {
      badge: `${clientLetter(clientLabel(undefined, lock.owner_agent_id))}•`,
      colorId: 'charts.blue',
      displayName: lock.owner_agent_id,
    };
    rules.push({
      regex: null,
      raw,
      owner: lock.owner_agent_id,
      badge: visual.badge,
      colorId: visual.colorId,
      displayName: visual.displayName,
    });
  }
  for (const conflict of snapshot.conflicts) {
    if (!conflict.file_path) continue;
    const aName = visuals.get(conflict.agent_a)?.displayName ?? conflict.agent_a;
    const bName = visuals.get(conflict.agent_b)?.displayName ?? conflict.agent_b;
    rules.push({
      regex: null,
      raw: normalizeClaimPattern(conflict.file_path),
      owner: `${aName} vs ${bName}`,
      badge: '!',
      colorId: 'charts.red',
      displayName: `${aName} vs ${bName}`,
      conflict,
    });
  }
  return rules;
}

function ruleMatches(rule: MatchRule, rel: string, caseInsensitive: boolean): boolean {
  if (rule.regex === null) {
    try { rule.regex = globToRegExp(rule.raw, caseInsensitive); } catch { rule.regex = /^$/; }
  }
  return rule.regex.test(rel);
}

export class ClaimDecorationProvider implements vscode.FileDecorationProvider, vscode.Disposable {
  private rules: Array<{ root: string; rules: MatchRule[] }> = [];
  private readonly changed = new vscode.EventEmitter<vscode.Uri | vscode.Uri[] | undefined>();
  readonly onDidChangeFileDecorations = this.changed.event;

  update(snapshots: FleetSnapshot[]): void {
    this.rules = snapshots.map(s => ({ root: realPathOrSelf(s.root), rules: rulesFor(s) }));
    this.changed.fire(undefined);
  }

  refresh(): void {
    this.changed.fire(undefined);
  }

  dispose(): void {
    this.changed.dispose();
  }

  provideFileDecoration(uri: vscode.Uri): vscode.FileDecoration | undefined {
    if (uri.scheme !== 'file') return undefined;
    if (!vscode.workspace.getConfiguration('kith').get<boolean>('fleetDecorations', true)) return undefined;
    const fsPath = realPathOrSelf(uri.fsPath);
    const caseInsensitive = process.platform === 'darwin' || process.platform === 'win32';
    for (const entry of this.rules) {
      const rel = path.relative(entry.root, fsPath);
      if (rel.startsWith('..') || path.isAbsolute(rel)) continue;
      const relPath = rel.split(path.sep).join('/');
      if (!relPath) continue;
      // Exact conflict paths win over claim globs.
      for (const rule of entry.rules) {
        if (!rule.conflict) continue;
        const exactMatch = caseInsensitive
          ? rule.raw.toLowerCase() === relPath.toLowerCase()
          : rule.raw === relPath;
        if (exactMatch) {
          return {
            badge: '!',
            tooltip: `Kith conflict: ${rule.displayName} on ${rule.conflict.file_path} (${rule.conflict.severity ?? 'conflict'})`,
            color: new vscode.ThemeColor('charts.red'),
            propagate: true,
          };
        }
      }
      for (const rule of entry.rules) {
        if (rule.conflict) continue;
        if (ruleMatches(rule, relPath, caseInsensitive)) {
          return {
            badge: rule.badge,
            tooltip: `Owned by ${rule.displayName} [${rule.badge}] (${rule.raw})`,
            color: new vscode.ThemeColor(rule.colorId),
            propagate: true,
          };
        }
      }
    }
    return undefined;
  }
}
