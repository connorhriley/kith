import path from 'node:path';
import { FencingAndAgentManager } from '../core/fencing.js';
import type { GcReport } from '../core/gc.js';
import type { TaskRecord } from '../core/intents.js';
import { isScopedSessionKey, ownedByCaller } from './auto-session.js';
import type { InstallReport } from './install.js';
import { createTheme } from './ui.js';

export function shouldUseHumanOutput(flags: Record<string, string | boolean>, stdoutIsTTY = Boolean(process.stdout.isTTY)): boolean {
  if (flags.json || flags.raw) return false;
  return Boolean(flags.human || stdoutIsTTY);
}

export function formatInstallHuman(report: InstallReport): string {
  const t = createTheme();
  const clients = report.clients.filter(client => client.clientName !== 'Setup backup');
  const configured = clients.filter(client => client.configured).map(client => client.clientName);
  const verb = report.dryRun ? 'Would install' : 'Installed';
  const headline = configured.length
    ? `${verb} ${report.profile} MCP for ${configured.join(', ')}.`
    : `${verb} nothing: no MCP client was detected.`;
  const badge = (state: 'pass' | 'fail' | 'skip') =>
    state === 'pass' ? t.ok('pass') : state === 'fail' ? t.err('fail') : t.dim('skip');
  const lines = [`${t.bold('Kith install:')} ${headline}`];
  for (const client of clients) {
    const mark = client.configured ? 'pass' : client.found ? 'fail' : 'skip';
    const note = client.configured ? 'configured' : client.found ? 'found, left unchanged' : 'not detected';
    lines.push(`  ${badge(mark)}  ${client.clientName}: ${note}`);
  }
  lines.push(`  ${badge(report.globalHooks.configured ? 'pass' : 'skip')}  Claude hooks`);
  if (report.cursorHooks) lines.push(`  ${badge(report.cursorHooks.configured ? 'pass' : 'skip')}  Cursor hooks`);
  const radarMark = report.radar.state === 'failed' ? 'fail'
    : report.radar.state === 'started' || report.radar.state === 'running' ? 'pass' : 'skip';
  lines.push(`  ${badge(radarMark)}  Radar`);
  if (report.prunedRuntimes?.length) {
    lines.push(`  ${badge('pass')}  Removed ${report.prunedRuntimes.length} unreferenced runtime${report.prunedRuntimes.length === 1 ? '' : 's'}`);
  }
  for (const warning of report.warnings) lines.push(`  ${badge('fail')}  ${warning}`);
  lines.push('');
  if (!report.ok) lines.push('Next: fix the failed checks, then run `kith doctor`. Full report: kith install --json');
  else if (!configured.length) lines.push('Next: install Claude Code, Cursor, or Codex and run `kith install` again, or use the Claude Code plugin. Full report: kith install --json');
  else lines.push('Next: restart open MCP clients, then run `kith doctor`. Full report: kith install --json');
  return lines.join('\n');
}

export function formatGcHuman(report: GcReport): string {
  const t = createTheme();
  if (report.nothingToClean && report.preservedWorktrees.length === 0) {
    return `${t.bold('kith gc')} ${t.dim(`(${path.basename(report.repository)})`)}  ${t.green('nothing to prune')}`;
  }
  const lines: string[] = [
    `${t.bold('kith gc')}  ${report.repository}${report.dryRun ? t.yellow(' [dry run]') : ''}${report.ok ? '' : t.red(' [incomplete]')}`,
    `  ${'Reaped sessions'.padEnd(22)} ${report.reapedAgents}`,
    `  ${'Pruned shadow indexes'.padEnd(22)} ${report.prunedShadowIndexes}`,
    `  ${'Removed worktrees'.padEnd(22)} ${report.removedWorktrees.length}${report.deletedBranches.length ? ` (${report.deletedBranches.length} branches)` : ''}`,
    `  ${'Pruned expired locks'.padEnd(22)} ${report.prunedExpiredLocks}`,
    `  ${'Pruned stale records'.padEnd(22)} ${report.prunedOperations} ops, ${report.prunedDoneTasks} tasks, ${report.prunedOldEvents} events, ${report.prunedDeadAgents} agents, ${report.prunedArtifacts} files`,
    `  ${'Restored shared refs'.padEnd(22)} ${report.recoveredRefUpdates}`,
    ...(report.compactedBytes > 0 ? [`  ${'Reclaimed disk space'.padEnd(22)} ${(report.compactedBytes / (1024 * 1024)).toFixed(2)} MB`] : []),
  ];
  if (report.warning) lines.push(`  Warning: ${report.warning}`);
  if (report.preservedWorktrees.length) {
    lines.push('');
    lines.push(t.bold(`Preserved worktrees (${report.preservedWorktrees.length})`));
    for (const wt of report.preservedWorktrees) {
      lines.push(`  ${t.dim('·')} ${wt.path}${wt.branch ? ` ${t.cyan(`[${wt.branch}]`)}` : ''} ${t.dim(`(${wt.reason})`)}`);
    }
  }
  return lines.join('\n');
}

export function formatRepairHuman(report: { ok?: boolean; action?: string; notes?: string[]; moved?: string[]; backupDir?: string; asideDir?: string }): string {
  const lines = [`Kith repair: ${report.action ?? (report.ok ? 'done' : 'refused')}`];
  for (const note of report.notes ?? []) lines.push(`  ${note}`);
  if (report.moved?.length) lines.push(`  Moved aside: ${report.moved.join(', ')}`);
  if (report.backupDir) lines.push(`  Backup: ${report.backupDir}`);
  if (report.asideDir) lines.push(`  Aside: ${report.asideDir}`);
  return lines.join('\n');
}

export function formatDoctorHuman(report: Record<string, any>): string {
  const t = createTheme();
  const repoLabel = typeof report.repository === 'string'
    ? report.repository
    : report.repository?.root ?? '';
  const checks: Array<{ name?: string; ok?: boolean; detail?: string }> = Array.isArray(report.checks) ? report.checks : [];
  const failed = checks.filter(check => !check.ok);
  const statusText = report.ok ? t.green('passed') : t.red('failed');
  const lines = [
    `${t.bold('Kith doctor:')} ${statusText}${repoLabel ? ` · ${repoLabel}` : ''} (${checks.length - failed.length} passed, ${failed.length} failed)`,
  ];
  for (const check of checks) {
    if (check.ok) {
      lines.push(`  ${t.ok('pass')}  ${check.name}`);
      continue;
    }
    if (check.name === 'mcp-configuration') {
      lines.push(`  ${t.err('fail')}  mcp-configuration: no MCP client detected`);
      continue;
    }
    const detail = String(check.detail ?? 'failed').replace(/\s+/g, ' ');
    const short = detail.length > 140 ? `${detail.slice(0, 137)}...` : detail;
    lines.push(`  ${t.err('fail')}  ${check.name}: ${short}`);
  }
  lines.push('');
  if (failed.some(check => check.name === 'mcp-configuration')) {
    lines.push('Next: no MCP client detected. Run `kith install`, install the Claude Code plugin, or run `kith init` for your client. Full report: kith doctor --json');
  } else if (failed.length) {
    lines.push(`Next: fix ${failed.map(check => check.name).join(', ')}. Full report: kith doctor --json`);
  } else {
    lines.push('Next: nothing to fix. Full report: kith doctor --json');
  }
  return lines.join('\n');
}

function formatRelativeAge(ts: number | undefined, now: number): string {
  if (typeof ts !== 'number' || !Number.isFinite(ts) || ts <= 0) return '';
  const diffSec = Math.max(0, Math.floor((now - ts) / 1000));
  if (diffSec < 60) return 'just now';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr}h ago`;
  return `${Math.floor(diffHr / 24)}d ago`;
}

function summarizeStatus(state: Record<string, any>) {
  const now = typeof state.observedAt === 'number' ? state.observedAt : Date.now();
  const ephemeralSet = new Set<string>(Array.isArray(state.ephemeralAgentIds) ? state.ephemeralAgentIds : []);
  const agents = Array.isArray(state.agents) ? state.agents : [];
  const activeAgents = agents.filter((a: any) => {
    if (a.status !== 'active') return false;
    if (typeof a.id === 'string' && a.id.startsWith('auto-')) {
      if (ephemeralSet.has(a.id) && typeof a.lease_expires_at === 'number' && a.lease_expires_at <= now) {
        return false;
      }
      if (a.pid && a.pid_start_time) {
        return FencingAndAgentManager.isProcessAlive(a.pid, a.pid_start_time);
      }
    }
    return true;
  });
  const locks = (Array.isArray(state.locks) ? state.locks : []).filter(
    (l: any) => typeof l.expires_at !== 'number' || l.expires_at > now
  );
  const tasks = Array.isArray(state.tasks) ? state.tasks : [];
  const staleTaskCutoff = now - 14 * 24 * 60 * 60 * 1000;
  const openTasks = tasks.filter(
    (t: any) => t.status !== 'done' && !(t.status === 'queued' && typeof t.updated_at === 'number' && t.updated_at < staleTaskCutoff)
  );
  const conflicts = Array.isArray(state.conflicts) ? state.conflicts : [];
  const handoffs = Array.isArray(state.handoffs) ? state.handoffs : [];
  const presencePeers = Array.isArray(state.presencePeers) ? state.presencePeers : [];
  const unscopedActiveAgents = activeAgents.filter((a: any) => !ephemeralSet.has(a.id));
  const unscopedActivePids = new Set(unscopedActiveAgents.map((a: any) => a.pid));
  const activeAgentIds = new Set(activeAgents.map((a: any) => a.id));
  const extraPresence = presencePeers.filter((p: any) => {
    if (p.agentId && activeAgentIds.has(p.agentId)) return false;
    const scoped = typeof p.sessionKey === 'string' && isScopedSessionKey(p.sessionKey);
    if (scoped) return true;
    return !unscopedActivePids.has(p.pid) &&
      !unscopedActiveAgents.some((a: any) => typeof a.pid === 'number' && typeof p.pid === 'number' && ownedByCaller(a.pid, p.pid));
  });
  return { activeAgents, extraPresence, ephemeralSet, locks, openTasks, conflicts, handoffs, presencePeers, now };
}

export function isStatusIdle(state: Record<string, any>): boolean {
  const s = summarizeStatus(state);
  return (
    s.activeAgents.length === 0 &&
    s.extraPresence.length === 0 &&
    s.locks.length === 0 &&
    s.openTasks.length === 0 &&
    s.conflicts.length === 0
  );
}

export function formatWorkspaceStatusHuman(
  workspaceRoot: string,
  children: Array<{ state: Record<string, any> }>
): string {
  const t = createTheme();
  const blocks: string[] = [
    `${t.bold('Kith workspace')}  ${workspaceRoot}  ${t.dim(`(${children.length} repositories)`)}`,
  ];
  const idleNames: string[] = [];
  for (const child of children) {
    const hasPresence = Array.isArray(child.state.presencePeers) && child.state.presencePeers.length > 0;
    if (child.state.state !== 'ready' && !hasPresence) continue;
    if (isStatusIdle(child.state)) {
      const rootPath = String(child.state.repository?.root ?? child.state.repository ?? '');
      idleNames.push(path.basename(rootPath) || rootPath);
    } else {
      blocks.push(formatStatusHuman(child.state));
    }
  }
  if (idleNames.length > 0) {
    blocks.push(`${t.dim(`Idle repos (${idleNames.length}):`)} ${idleNames.join(', ')}`);
  }
  if (blocks.length === 1 || (blocks.length === 2 && idleNames.length > 0 && blocks.length - 1 === 1 && !children.some(c => (c.state.state === 'ready' || (Array.isArray(c.state.presencePeers) && c.state.presencePeers.length > 0)) && !isStatusIdle(c.state)))) {
    blocks.push('Active agents: none across all repositories');
  }
  return blocks.join('\n\n');
}

export function formatStatusHuman(state: Record<string, any>): string {
  const t = createTheme();
  const repoRoot = state.repository?.root ?? state.repository ?? process.cwd();
  const mode = state.workflowMode ?? 'worktrees';
  const modeLabel = state.workflowModeConfigured === false && state.state === 'ready' ? `${mode} mode (default, unset)` : `${mode} mode`;
  const { activeAgents, extraPresence, ephemeralSet, locks, openTasks, conflicts, handoffs, presencePeers, now } = summarizeStatus(state);
  const recentAgentFiles = (state.recentAgentFiles ?? {}) as Record<string, string[]>;

  const mergeQueue = Array.isArray(state.mergeQueue) ? state.mergeQueue : [];
  const pendingMerges = mergeQueue.filter((m: any) => m.status !== 'merged');
  const failedMerges = pendingMerges.filter((m: any) => m.status === 'failed');

  const statusBadge = conflicts.length
    ? t.red(`${conflicts.length} conflict${conflicts.length === 1 ? '' : 's'}`)
    : activeAgents.length || extraPresence.length
      ? t.cyan(`${activeAgents.length + extraPresence.length} active`)
      : t.green('armed');

  const lines: string[] = [
    `${t.bold('Kith')}  ${repoRoot}  ${t.dim(`[${modeLabel}${state.state ? `, ${state.state}` : ''}]`)}  ${statusBadge}`,
  ];

  // Lead with anything needing attention right at the top.
  const advisories = Array.isArray(state.healthAdvisories) ? state.healthAdvisories : [];
  if (advisories.length) {
    lines.push('');
    lines.push(t.yellow(t.bold(`Health warning (${advisories.length})`)));
    for (const adv of advisories) {
      lines.push(`  ${t.warn('!')} ${adv.message}`);
    }
  }
  if (conflicts.length) {
    lines.push('');
    lines.push(t.red(t.bold(`Conflicts (${conflicts.length})`)));
    for (const c of conflicts.slice(0, 10)) {
      lines.push(`  ${t.err('!')} ${t.bold(c.file_path)}  ${c.agent_a} vs ${c.agent_b} ${t.dim(`(${c.severity})`)}`);
    }
    lines.push(`  ${t.dim('Next: resolve overlap, then run `kith session clear --conflicts` if stale.')}`);
  }
  if (failedMerges.length) {
    lines.push('');
    lines.push(t.yellow(t.bold(`Failed integrations (${failedMerges.length})`)));
    for (const m of failedMerges.slice(0, 5)) {
      const firstDiag = typeof m.diagnostics_output === 'string'
        ? m.diagnostics_output.split(/\r?\n/).map((line: string) => line.trim()).find(Boolean)
        : undefined;
      const summary = firstDiag ? (firstDiag.length > 80 ? `${firstDiag.slice(0, 77)}...` : firstDiag) : '';
      lines.push(`  ${t.warn('!')} ${t.bold(m.branch ?? m.agent_id)} ${t.dim(`[${m.status}]`)}${summary ? `  ${t.dim(summary)}` : ''}`);
    }
  }

  if (activeAgents.length || extraPresence.length) {
    lines.push('');
    lines.push(t.bold(`Active sessions (${activeAgents.length + extraPresence.length})`));
    const registrations = Array.isArray(state.worktreeRegistrations) ? state.worktreeRegistrations : [];
    for (const a of activeAgents) {
      const registration = registrations.find((row: { agentId?: string }) => row.agentId === a.id);
      const wt = a.worktree_path
        ? registration?.provenance === 'adopted'
          ? ` | adopted ${registration.source} ${path.basename(a.worktree_path)}${registration.detached ? ' (detached HEAD)' : ''}${registration.branchCheckedOutElsewhere ? ' (branch checked out elsewhere)' : ''}`
          : ` | ${path.basename(a.worktree_path)}`
        : '';
      const activeTask = openTasks.find((t: any) => t.status === 'active' && t.owner_agent_id === a.id);
      const taskLabel = activeTask?.title ? `  "${String(activeTask.title).slice(0, 52)}"` : '';
      const peer =
        presencePeers.find((p: any) => p.agentId && p.agentId === a.id) ??
        (!ephemeralSet.has(a.id)
          ? presencePeers.find(
              (p: any) =>
                !(typeof p.sessionKey === 'string' && isScopedSessionKey(p.sessionKey)) &&
                (p.pid === a.pid || (typeof a.pid === 'number' && typeof p.pid === 'number' && ownedByCaller(a.pid, p.pid)))
            )
          : undefined);
      const activeList = peer?.touchedFiles?.length
        ? { label: 'touched', list: peer.touchedFiles }
        : peer?.recentFiles?.length
          ? { label: 'recent', list: peer.recentFiles }
          : Array.isArray(recentAgentFiles[a.id]) && recentAgentFiles[a.id].length
            ? { label: 'recent', list: recentAgentFiles[a.id] }
            : null;
      const files = activeList ? ` | ${activeList.label}: ${activeList.list.slice(0, 4).join(', ')}` : '';
      const age = formatRelativeAge(peer?.lastSeenAt ?? a.last_heartbeat_at, now);
      const meta = `[${a.client ?? 'unknown'}, pid ${a.pid}${age ? `, ${age}` : ''}]`;
      lines.push(`  ${t.bold(a.id)} ${t.dim(meta)}${taskLabel}${wt}${a.branch ? ` ${t.cyan(`(${a.branch})`)}` : ''}${t.dim(files)}`);
    }
    const soloMode = activeAgents.length === 0 && extraPresence.length === 1 && state.state !== 'ready';
    for (const p of extraPresence) {
      const activeList = Array.isArray(p.touchedFiles) && p.touchedFiles.length
        ? { label: 'touched', list: p.touchedFiles }
        : Array.isArray(p.recentFiles) && p.recentFiles.length
          ? { label: 'recent', list: p.recentFiles }
          : null;
      const files = activeList ? ` | ${activeList.label}: ${activeList.list.slice(0, 4).join(', ')}` : '';
      const age = formatRelativeAge(p.lastSeenAt, now);
      const soloHint = soloMode ? ' | solo (hooks armed, auto-enforces on overlap)' : '';
      const meta = `[${p.client ?? 'auto'}, pid ${p.pid}${age ? `, ${age}` : ''}]`;
      lines.push(`  ${t.bold(p.sessionKey)} ${t.dim(meta)}${t.dim(soloHint)}${t.dim(files)}`);
    }
  } else {
    lines.push(`  ${t.ok('✓')} Active agents: none ${t.dim('(hooks armed; auto-enforces when 2+ sessions overlap)')}`);
  }

  if (locks.length) {
    lines.push('');
    lines.push(t.bold(`Locks (${locks.length})`));
    for (const l of locks.slice(0, 15)) {
      lines.push(`  ${t.dim('·')} ${l.owner_agent_id.padEnd(18)} ${l.pattern} ${t.dim(`(${l.mode})`)}`);
    }
    if (locks.length > 15) lines.push(t.dim(`  ... +${locks.length - 15} more`));
  }
  if (openTasks.length) {
    lines.push('');
    lines.push(t.bold(`Tasks (${openTasks.length} open)`));
    for (const task of openTasks.slice(0, 10)) {
      const statusTag = task.status === 'active' ? t.green(`[${task.status}]`) : t.dim(`[${task.status}]`);
      lines.push(`  ${statusTag} ${task.title} ${t.dim(`(${task.id})`)}${task.owner_agent_id ? ` ${t.dim('->')} ${task.owner_agent_id}` : ''}`);
    }
  }
  if (handoffs.length) {
    lines.push('');
    lines.push(`${t.bold(`Recent handoffs (${handoffs.length}):`)} ${handoffs[0].kind} by ${handoffs[0].agent_id}`);
  }
  const activeMerges = pendingMerges.filter((m: any) => m.status !== 'failed');
  if (activeMerges.length) {
    lines.push('');
    lines.push(t.bold(`Merge queue (${activeMerges.length})`));
    for (const m of activeMerges.slice(0, 10)) {
      const tag = m.status === 'testing' ? t.cyan(`[${m.status}]`) : t.dim(`[${m.status}]`);
      lines.push(`  ${tag} ${m.branch ?? m.agent_id}`);
    }
  }
  const resources = Array.isArray(state.resources) ? state.resources : [];
  if (resources.length) {
    lines.push('');
    lines.push(t.bold(`Resources (${resources.length})`));
    for (const r of resources.slice(0, 10)) {
      lines.push(`  ${t.dim('·')} ${r.type}:${r.name} = ${t.bold(r.value)} ${t.dim(`(${r.owner_agent_id})`)}`);
    }
  }
  const mutexWaiters = Array.isArray(state.mutexWaiters) ? state.mutexWaiters : [];
  if (mutexWaiters.length) {
    lines.push('');
    lines.push(t.bold(`Mutex waiters (${mutexWaiters.length})`));
    for (const w of mutexWaiters.slice(0, 10)) {
      lines.push(`  ${t.warn('!')} ${w.owner_agent_id} waiting on ${w.mutex_name}`);
    }
  }
  return lines.join('\n');
}

export function formatTasksHuman(tasks: TaskRecord[]): string {
  const t = createTheme();
  if (!tasks.length) return t.dim('No tasks.');
  return tasks
    .map(task => {
      const badge = task.status === 'active' ? t.green(`[${task.status}]`) : t.dim(`[${task.status}]`);
      return `${badge} p${task.priority} ${t.dim(task.id)}  ${task.title}${task.owner_agent_id ? ` ${t.dim(`(${task.owner_agent_id})`)}` : ''}${task.scope_globs.length ? `  ${t.dim(task.scope_globs.join(','))}` : ''}`;
    })
    .join('\n');
}
