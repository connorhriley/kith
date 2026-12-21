import { execFileSync } from 'node:child_process';
import { readCoordinationState } from './observation.js';
import { createTheme } from '../cli/ui.js';

export interface AuditHotFile {
  file: string;
  commits: number;
  branches: string[];
}

export interface AuditReport {
  ok: boolean;
  repository: string;
  generatedAt: number;
  windowDays: number;
  coordination: {
    state: 'ready' | 'missing' | 'unavailable';
    available: boolean;
    error?: string;
    eventCount: number;
    eventsByType: Record<string, number>;
    deniedClaims: number;
    conflicts: number;
    mergeFailures: number;
    quarantinedCommands: number;
    unfinishedIntegrations: number;
    topConflictFiles: Array<{ file: string; count: number }>;
    recentEvents: Array<{ timestamp: number; agent_id: string | null; event_type: string; payload: Record<string, unknown> }>;
  };
  git: {
    available: boolean;
    error?: string;
    commits: number;
    mergeCommits: number;
    revertCommits: number;
    hotFiles: AuditHotFile[];
    crossBranchFiles: AuditHotFile[];
    unmergedBranches: Array<{ branch: string; ahead: number }>;
  };
}

function git(repoRoot: string, args: string[]): string {
  return execFileSync('git', args, {
    cwd: repoRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], maxBuffer: 32 * 1024 * 1024,
  });
}

function gitOr(repoRoot: string, args: string[]): string | null {
  try { return git(repoRoot, args); } catch { return null; }
}

/** Map of repo-relative file path -> set of commit SHAs touching it in `revRange` inside the window. */
function commitsByFileForRange(repoRoot: string, revRange: string, sinceIso: string): Map<string, Set<string>> {
  const out = gitOr(repoRoot, ['log', `--since=${sinceIso}`, '--max-count=2000', '--format=@@%H', '--name-only', revRange, '--']);
  const byFile = new Map<string, Set<string>>();
  if (out === null) return byFile;
  let currentSha = '';
  for (const rawLine of out.split('\n')) {
    const line = rawLine.trim();
    if (!line) continue;
    if (line.startsWith('@@')) {
      currentSha = line.slice(2);
      continue;
    }
    if (!currentSha) continue;
    const commits = byFile.get(line) ?? new Set<string>();
    commits.add(currentSha);
    byFile.set(line, commits);
  }
  return byFile;
}

function normalizeScopePath(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  let value = raw.trim();
  if (!value) return null;
  if (value.startsWith('file:')) value = value.slice(5);
  if (value.startsWith('symbol:')) {
    const hash = value.indexOf('#');
    value = hash > 7 ? value.slice(7, hash) : value.slice(7);
  }
  return value || null;
}

function extractConflictEventFiles(eventType: string, payload: Record<string, unknown> | undefined): string[] {
  if (!payload || typeof payload !== 'object') return [];
  const found = new Set<string>();
  const add = (value: unknown) => {
    const pathValue = normalizeScopePath(value);
    if (pathValue) found.add(pathValue);
  };
  if (eventType === 'lock_conflict') {
    if (Array.isArray(payload.conflicts)) {
      for (const item of payload.conflicts) {
        if (item && typeof item === 'object') add((item as Record<string, unknown>).pattern);
      }
    }
    if (found.size === 0 && Array.isArray(payload.requestedPatterns)) {
      for (const pattern of payload.requestedPatterns) add(pattern);
    }
    add(payload.filePath);
    add(payload.file_path);
    add(payload.pattern);
  } else if (eventType === 'dirty_merge_conflict') {
    if (Array.isArray(payload.files)) {
      for (const file of payload.files) add(file);
    }
    add(payload.filePath);
    add(payload.file_path);
  }
  return [...found];
}

/**
 * Read-only audit: replays recent Git history and the coordination event stream to show where
 * parallel agent work actually collided, churned, or needed rework. It never creates state,
 * migrates, reaps, or writes: the same contract as `kith brief`.
 */
export function runAudit(directory = process.cwd(), options: { windowDays?: number } = {}): AuditReport {
  const windowDays = Number.isFinite(options.windowDays) ? Math.max(1, Math.floor(options.windowDays!)) : 14;
  const windowMs = windowDays * 24 * 3600 * 1000;
  const sinceIso = new Date(Date.now() - windowMs).toISOString();
  const state = readCoordinationState(directory, { eventWindowMs: windowMs, eventLimit: 2000 });
  const repoRoot = state.repository.root;

  const eventsByType: Record<string, number> = {};
  const conflictFiles = new Map<string, number>();
  let deniedClaims = 0;
  let mergeFailures = 0;
  let quarantinedCommands = 0;
  for (const event of state.events as Array<{ event_type: string; payload: Record<string, unknown> }>) {
    eventsByType[event.event_type] = (eventsByType[event.event_type] ?? 0) + 1;
    if (event.event_type === 'lock_conflict') {
      deniedClaims++;
      for (const file of extractConflictEventFiles(event.event_type, event.payload)) {
        conflictFiles.set(file, (conflictFiles.get(file) ?? 0) + 1);
      }
    }
    if (event.event_type === 'merge_train_failed') mergeFailures++;
    if (event.event_type === 'bash_mutation_quarantined') quarantinedCommands++;
    if (event.event_type === 'dirty_merge_conflict') {
      for (const file of extractConflictEventFiles(event.event_type, event.payload)) {
        conflictFiles.set(file, (conflictFiles.get(file) ?? 0) + 1);
      }
    }
  }
  for (const conflict of state.conflicts as Array<{ file_path: string }>) {
    conflictFiles.set(conflict.file_path, (conflictFiles.get(conflict.file_path) ?? 0) + 1);
  }

  const coordination = {
    state: state.state,
    available: state.state === 'ready',
    ...(state.state === 'unavailable' ? { error: state.error } : {}),
    eventCount: (state.events as unknown[]).length,
    eventsByType,
    deniedClaims,
    conflicts: (state.conflicts as unknown[]).length,
    mergeFailures,
    quarantinedCommands,
    unfinishedIntegrations: (state.mergeQueue as Array<{ status: string }>).filter(row => row.status !== 'merged').length,
    topConflictFiles: [...conflictFiles.entries()]
      .map(([file, count]) => ({ file, count }))
      .sort((a, b) => b.count - a.count)
      .slice(0, 10),
    recentEvents: (state.events as Array<{ timestamp: number; agent_id: string | null; event_type: string; payload: Record<string, unknown> }>)
      .slice(0, 25),
  };

  const gitReport: AuditReport['git'] = {
    available: false, commits: 0, mergeCommits: 0, revertCommits: 0,
    hotFiles: [], crossBranchFiles: [], unmergedBranches: [],
  };
  if (state.repository.commonGitDir) {
    try {
      const headCommits = gitOr(repoRoot, ['rev-list', '--count', `--since=${sinceIso}`, 'HEAD'])?.trim();
      gitReport.available = true;
      gitReport.commits = headCommits ? Number(headCommits) || 0 : 0;
      gitReport.mergeCommits = Number(gitOr(repoRoot, ['rev-list', '--count', '--merges', `--since=${sinceIso}`, 'HEAD'])?.trim()) || 0;
      gitReport.revertCommits = Number(gitOr(repoRoot, ['rev-list', '--count', `--since=${sinceIso}`, '--grep=^Revert', 'HEAD'])?.trim()) || 0;

      // Single pass on HEAD gives both churn counts and the baseline commit set per file.
      const headByFile = commitsByFileForRange(repoRoot, 'HEAD', sinceIso);
      gitReport.hotFiles = [...headByFile.entries()]
        .map(([file, shas]) => ({ file, commits: shas.size, branches: [] as string[] }))
        .sort((a, b) => b.commits - a.commits || a.file.localeCompare(b.file))
        .slice(0, 10);

      // Cross-branch churn: files modified by distinct commits across two or more local branches.
      // Walking `HEAD..<branch>` avoids counting shared ancestor commits inherited from `HEAD`.
      const currentBranch = gitOr(repoRoot, ['symbolic-ref', '--quiet', '--short', 'HEAD'])?.trim() || 'HEAD';
      const branchesOut = gitOr(repoRoot, ['for-each-ref', '--sort=-committerdate', '--format=%(refname:short)', 'refs/heads']);
      const branches = (branchesOut ?? '').split('\n').map(b => b.trim()).filter(b => b && b !== currentBranch).slice(0, 20);
      const fileBranches = new Map<string, Set<string>>();
      const fileDistinctCommits = new Map<string, Set<string>>();
      for (const [file, shas] of headByFile) {
        fileBranches.set(file, new Set([currentBranch]));
        fileDistinctCommits.set(file, new Set(shas));
      }
      for (const branch of branches) {
        for (const [file, shas] of commitsByFileForRange(repoRoot, `HEAD..${branch}`, sinceIso)) {
          const branchSet = fileBranches.get(file) ?? new Set<string>();
          branchSet.add(branch);
          fileBranches.set(file, branchSet);
          const commitSet = fileDistinctCommits.get(file) ?? new Set<string>();
          for (const sha of shas) commitSet.add(sha);
          fileDistinctCommits.set(file, commitSet);
        }
      }
      gitReport.crossBranchFiles = [...fileBranches.entries()]
        .filter(([file, set]) => set.size >= 2 && (fileDistinctCommits.get(file)?.size ?? 0) >= 2)
        .map(([file, set]) => ({
          file,
          commits: fileDistinctCommits.get(file)?.size ?? set.size,
          branches: [...set].sort(),
        }))
        .sort((a, b) => b.branches.length - a.branches.length || b.commits - a.commits || a.file.localeCompare(b.file))
        .slice(0, 10);

      const unmerged = gitOr(repoRoot, ['for-each-ref', '--sort=-committerdate', '--no-merged=HEAD', '--format=%(refname:short)', 'refs/heads']);
      gitReport.unmergedBranches = (unmerged ?? '').split('\n').map(b => b.trim()).filter(Boolean).slice(0, 20)
        .map(branch => {
          const ahead = gitOr(repoRoot, ['rev-list', '--count', `HEAD..${branch}`])?.trim();
          return { branch, ahead: ahead ? Number(ahead) || 0 : 0 };
        })
        .filter(row => row.ahead > 0);
    } catch (error) {
      gitReport.error = error instanceof Error ? error.message : String(error);
    }
  }

  return {
    ok: state.state !== 'unavailable',
    repository: repoRoot,
    generatedAt: state.observedAt,
    windowDays,
    coordination,
    git: gitReport,
  };
}

export function formatAuditHuman(report: AuditReport): string {
  const t = createTheme();
  const lines: string[] = [];
  lines.push(`${t.bold('Kith audit')}  ${report.repository}  ${t.dim(`(last ${report.windowDays} day${report.windowDays === 1 ? '' : 's'})`)}`);
  lines.push('');
  lines.push(t.bold('Coordination'));
  if (report.coordination.state === 'missing') {
    lines.push(t.dim('  Coordination state: none yet (run `kith install` or `kith init` to enable claims).'));
  } else if (!report.coordination.available) {
    lines.push(`  ${t.err('!')} ${t.red(`Unavailable: ${report.coordination.error ?? 'unknown'}`)}`);
  } else {
    const c = report.coordination;
    const blockedText = c.deniedClaims > 0 ? t.yellow(`blocked claims: ${c.deniedClaims}`) : `blocked claims: ${c.deniedClaims}`;
    const conflictText = c.conflicts > 0 ? t.red(`conflicts: ${c.conflicts}`) : `conflicts: ${c.conflicts}`;
    const mergeFailText = c.mergeFailures > 0 ? t.red(`merge failures: ${c.mergeFailures}`) : `merge failures: ${c.mergeFailures}`;
    lines.push(`  Events: ${t.bold(String(c.eventCount))} | ${blockedText} | ${conflictText} | ${mergeFailText} | quarantined: ${c.quarantinedCommands}`);
    const interesting = Object.entries(c.eventsByType)
      .filter(([type]) => ['lock_conflict', 'dirty_merge_conflict', 'merge_train_failed', 'merge_train_succeeded', 'bash_mutation_quarantined', 'contract_breaking_change', 'task_released'].includes(type))
      .sort((a, b) => b[1] - a[1]);
    if (interesting.length) {
      for (const [type, count] of interesting) lines.push(`    ${t.dim(type.padEnd(28))} ${count}`);
    }
    if (c.unfinishedIntegrations) lines.push(`  ${t.warn('!')} Unfinished integrations: ${c.unfinishedIntegrations}`);
    if (c.topConflictFiles.length) {
      lines.push(`  ${t.bold('Hottest conflict files:')}`);
      for (const row of c.topConflictFiles.slice(0, 5)) lines.push(`    ${t.red(`${row.count}x`.padEnd(5))} ${row.file}`);
    }
  }
  lines.push('');
  lines.push(t.bold('Git history'));
  if (!report.git.available) {
    lines.push(t.dim('  Unavailable (not a Git repository or Git command failed).'));
  } else {
    const g = report.git;
    lines.push(`  ${t.bold(String(g.commits))} commit(s), ${g.mergeCommits} merge(s), ${g.revertCommits} revert(s) on HEAD`);
    if (g.hotFiles.length) {
      lines.push(`  ${t.bold('Most-churned files:')}`);
      for (const row of g.hotFiles.slice(0, 5)) lines.push(`    ${t.cyan(`${row.commits}x`.padEnd(5))} ${row.file}`);
    }
    if (g.crossBranchFiles.length) {
      lines.push(`  ${t.bold('Cross-branch overlap (rework risk):')}`);
      for (const row of g.crossBranchFiles.slice(0, 5)) lines.push(`    ${t.yellow(row.file)} ${t.dim(`(${row.branches.join(', ')})`)}`);
    }
    if (g.unmergedBranches.length) {
      lines.push(`  ${t.bold('Branches with unmerged work:')}`);
      for (const row of g.unmergedBranches.slice(0, 5)) lines.push(`    ${t.cyan(row.branch)} ${t.dim(`(${row.ahead} ahead)`)}`);
    }
  }
  lines.push('');
  lines.push(t.dim('Read-only audit. Re-run with --json for the full report.'));
  return lines.join('\n');
}
