import * as vscode from 'vscode';
import path from 'node:path';
import os from 'node:os';
import { resolveNode, runJson, runText, existingKith, globalSetupSummary } from './runtime';
import {
  ACTIVE_ACTIVITY_WINDOW_MS,
  buildFleetViewModel,
  ClaimDecorationProvider,
  deriveAgentSessionState,
  fetchFleetStatus,
  normalizeClaimPattern,
  summarizeFleet,
  type FleetSnapshot,
} from './fleet';
import { FleetWebviewProvider, renderWebviewShell } from './webview';

export { ACTIVE_ACTIVITY_WINDOW_MS, buildFleetViewModel, deriveAgentSessionState, renderWebviewShell };

interface CursorMcp {
  registerServer(config: {
    name: string;
    server: { command: string; args: string[]; env: Record<string, string> };
  }): void;
  unregisterServer(name: string): void;
}

export interface WorkspaceSnapshot {
  tasks: number;
  attention: number;
  details: string;
  complete: boolean;
  overlaps: number;
  roots: number;
  text: string;
  fleet: FleetSnapshot[];
}

export function activate(context: vscode.ExtensionContext) {
  const output = vscode.window.createOutputChannel('Kith');
  const bar = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 20);
  bar.command = 'kith.showFleet';
  bar.text = '$(shield) Kith';
  bar.show();

  const stopped = new AbortController();
  const changed = new vscode.EventEmitter<void>();
  const launcher = context.asAbsolutePath('server/launch.cjs');

  let runtime: Promise<string> | undefined;
  let registration: vscode.Disposable | undefined;
  let registered = 'Not offered yet';
  let busy = false;
  let refreshPending = false;
  let inFlight: Promise<WorkspaceSnapshot> | undefined;
  let generation = 0;
  let timer: ReturnType<typeof setInterval> | undefined;
  let detailsMode = false;

  let snapshot: WorkspaceSnapshot = {
    tasks: 0,
    attention: 0,
    details: '',
    complete: false,
    overlaps: 0,
    roots: 0,
    text: 'Waiting for a trusted local workspace.',
    fleet: [],
  };

  const decorations = new ClaimDecorationProvider();
  const showFleet = () => vscode.commands.executeCommand('kith.fleet.focus');
  const folders = () => (vscode.workspace.workspaceFolders ?? []).filter((folder) => folder.uri.scheme === 'file');
  const node = () =>
    (runtime ??= resolveNode(
      vscode.workspace.getConfiguration('kith').inspect<string>('nodePath')?.globalValue ?? '',
      context.extensionPath
    ));
  const cursorApi = () => (vscode as typeof vscode & { cursor?: { mcp?: CursorMcp } }).cursor?.mcp;

  const configurationFiles = (): string[] => {
    if (cursorApi()) {
      return [
        ...folders().map((folder) => path.join(folder.uri.fsPath, '.cursor/mcp.json')),
        path.join(os.homedir(), '.cursor/mcp.json'),
      ];
    }
    return [
      ...folders().map((folder) => path.join(folder.uri.fsPath, '.vscode/mcp.json')),
      ...(vscode.workspace.workspaceFile?.scheme === 'file' ? [vscode.workspace.workspaceFile.fsPath] : []),
      ...(context.globalStorageUri?.fsPath ? [path.resolve(context.globalStorageUri.fsPath, '../../mcp.json')] : []),
    ];
  };

  async function openClaimFile(repoRoot: string, pattern: string): Promise<boolean> {
    if (!vscode.workspace.isTrusted || !repoRoot || !pattern) return false;
    const clean = normalizeClaimPattern(pattern);
    if (!clean || /[*?]/.test(clean) || !vscode.Uri?.file) return false;
    const resolvedRoot = path.resolve(repoRoot);
    const fullPath = path.resolve(resolvedRoot, clean);
    const rel = path.relative(resolvedRoot, fullPath);
    if (rel.startsWith('..') || path.isAbsolute(rel)) return false;
    await vscode.commands.executeCommand('vscode.open', vscode.Uri.file(fullPath));
    return true;
  }

  async function clearAgentSession(item?: {
    agentId?: string;
    displayName?: string;
    repoRoot?: string;
  }): Promise<boolean> {
    if (!vscode.workspace.isTrusted || !item?.agentId || !item?.repoRoot) return false;
    const choice = await vscode.window.showWarningMessage?.(
      `Release Kith session "${item.displayName ?? item.agentId}" (${item.agentId}) and clear its file claims?`,
      { modal: true },
      'Release Session'
    );
    if (choice !== 'Release Session') return false;
    const executable = await node();
    await runText(executable, launcher, ['--repo', item.repoRoot, 'session', 'clear', item.agentId], stopped.signal);
    await refresh();
    return true;
  }

  async function clearConflicts(repoRoot?: string): Promise<boolean> {
    const target = repoRoot ?? folders()[0]?.uri.fsPath;
    if (!vscode.workspace.isTrusted || !target) return false;
    const choice = await vscode.window.showWarningMessage?.(
      'Clear recorded conflict markers for this repository? Only do this after resolving overlapping edits.',
      { modal: true },
      'Clear Conflicts'
    );
    if (choice !== 'Clear Conflicts') return false;
    const executable = await node();
    await runText(executable, launcher, ['--repo', target, 'session', 'clear', '--conflicts'], stopped.signal);
    await refresh();
    return true;
  }

  async function runRepair(repoRoot?: string): Promise<boolean> {
    const target = repoRoot ?? folders()[0]?.uri.fsPath;
    if (!vscode.workspace.isTrusted || !target) return false;
    const executable = await node();
    const preview = await runJson(executable, launcher, ['repair', '--dry-run', '--json', '--repo', target], stopped.signal);
    if (preview.action === 'healthy' || preview.action === 'missing') {
      void vscode.window.showInformationMessage?.(`Kith repair: ${preview.reason ?? 'state is healthy.'}`);
      await refresh();
      return false;
    }
    if (preview.action === 'refused') {
      void vscode.window.showWarningMessage?.(`Kith repair refused: ${preview.reason ?? 'manual inspection required.'}`);
      return false;
    }
    const choice = await vscode.window.showWarningMessage?.(
      `Repair Kith state? ${preview.reason ?? ''} A backup will be saved outside the repository.`,
      { modal: true },
      'Repair State'
    );
    if (choice !== 'Repair State') return false;
    const result = await runJson(executable, launcher, ['repair', '--json', '--repo', target], stopped.signal);
    const detail = result.reason ?? (Array.isArray(result.notes) ? result.notes[0] : undefined) ?? result.action;
    void vscode.window.showInformationMessage?.(`Kith repair: ${detail}`);
    await refresh();
    return Boolean(result.ok);
  }

  async function runAudit(repoRoot?: string) {
    if (!vscode.workspace.isTrusted || !folders().length) {
      output.replace('Open a trusted local workspace before running Kith audit.\n');
      output.show(true);
      return [];
    }
    webviewProvider.setBusy('Running audit...');
    try {
      const executable = await node();
      const targets = repoRoot ? [repoRoot] : folders().map((folder) => folder.uri.fsPath);
      const reports = [];
      const sections: string[] = [];

      for (const target of targets) {
        const report = await runJson(executable, launcher, ['audit', '--json', '--repo', target], stopped.signal);
        reports.push(report);
        const c = report.coordination ?? {};
        const g = report.git ?? {};
        const lines = [
          `Kith audit | ${report.repository ?? target} | last ${report.windowDays ?? 14} day(s)`,
          c.available
            ? `  Events: ${c.eventCount ?? 0} | blocked claims: ${c.deniedClaims ?? 0} | conflicts: ${c.conflicts ?? 0} | merge failures: ${c.mergeFailures ?? 0}`
            : `  Coordination state: ${c.state === 'missing' ? 'none yet' : (c.error ?? 'unavailable')}`,
          ...(Array.isArray(c.topConflictFiles) && c.topConflictFiles.length
            ? [
                '  Hottest conflict files:',
                ...c.topConflictFiles.slice(0, 5).map((row: { count: number; file: string }) => `    ${row.count}x ${row.file}`),
              ]
            : []),
          g.available
            ? `  Git: ${g.commits ?? 0} commit(s), ${g.mergeCommits ?? 0} merge(s), ${g.revertCommits ?? 0} revert(s) on HEAD`
            : '  Git history unavailable.',
          ...(Array.isArray(g.crossBranchFiles) && g.crossBranchFiles.length
            ? [
                '  Cross-branch rework risk:',
                ...g.crossBranchFiles
                  .slice(0, 5)
                  .map((row: { file: string; branches: string[] }) => `    ${row.file} (${row.branches.join(', ')})`),
              ]
            : []),
        ];
        sections.push(lines.join('\n'));
      }

      output.replace(`${sections.join('\n\n')}\n`);
      if (reports[0]) {
        webviewProvider.setDiagnostic({
          kind: 'audit',
          repoRoot: reports[0].repository ?? targets[0],
          generatedAt: Date.now(),
          data: reports[0],
        });
      }
      return reports;
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function runDoctor(repoRoot?: string) {
    if (!vscode.workspace.isTrusted || !folders().length) {
      output.replace('Open a trusted local workspace before running Kith doctor.\n');
      output.show(true);
      return [];
    }
    webviewProvider.setBusy('Running health check...');
    try {
      const executable = await node();
      const targets = repoRoot ? [repoRoot] : folders().map((folder) => folder.uri.fsPath);
      const reports = [];
      const sections: string[] = [];

      for (const target of targets) {
        const report = await runJson(executable, launcher, ['doctor', '--json', '--repo', target], stopped.signal);
        reports.push(report);
        const checks = Array.isArray(report.checks) ? report.checks : [];
        const lines = [
          `Kith doctor | ${report.ok ? 'OK' : 'ISSUES FOUND'} | ${report.repository?.root ?? target}`,
          ...checks.map(
            (chk: { ok: boolean; name: string; detail?: string }) =>
              `  ${chk.ok ? '+' : '!'} ${chk.name}: ${chk.detail ?? (chk.ok ? 'ok' : 'failed')}`
          ),
        ];
        sections.push(lines.join('\n'));
      }

      output.replace(`${sections.join('\n\n')}\n`);
      if (reports[0]) {
        webviewProvider.setDiagnostic({
          kind: 'doctor',
          repoRoot: reports[0].repository?.root ?? targets[0],
          generatedAt: Date.now(),
          data: reports[0],
        });
      }
      return reports;
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function runGc(repoRoot?: string): Promise<boolean> {
    const target = repoRoot ?? folders()[0]?.uri.fsPath;
    if (!vscode.workspace.isTrusted || !target) return false;
    const executable = await node();
    const preview = await runJson(executable, launcher, ['gc', '--dry-run', '--json', '--repo', target], stopped.signal);
    if (preview.nothingToClean) {
      void vscode.window.showInformationMessage?.('Kith GC: nothing to clean in this repository.');
      return false;
    }
    const summary =
      [
        preview.reapedAgents ? `${preview.reapedAgents} dead session(s)` : '',
        preview.removedWorktrees?.length ? `${preview.removedWorktrees.length} merged worktree(s)` : '',
        preview.prunedExpiredLocks ? `${preview.prunedExpiredLocks} expired lock(s)` : '',
        preview.prunedOldEvents ? `${preview.prunedOldEvents} old event(s)` : '',
        preview.prunedDeadAgents ? `${preview.prunedDeadAgents} old agent record(s)` : '',
      ]
        .filter(Boolean)
        .join(', ') || 'stale coordination metadata';

    const choice = await vscode.window.showWarningMessage?.(
      `Clean up ${summary}? Active sessions, dirty worktrees, unmerged branches, and open handoffs are preserved.`,
      { modal: true },
      'Clean Up'
    );
    if (choice !== 'Clean Up') return false;
    await runJson(executable, launcher, ['gc', '--json', '--repo', target], stopped.signal);
    await refresh();
    return true;
  }

  async function installGlobal(): Promise<boolean> {
    if (!vscode.workspace.isTrusted) {
      void vscode.window.showWarningMessage?.('Open a trusted local workspace before running Kith install.');
      return false;
    }
    const target = folders()[0]?.uri.fsPath ?? os.homedir();
    const executable = await node();
    const terminal = vscode.window.createTerminal?.({
      name: 'Kith Install',
      shellPath: executable,
      shellArgs: [launcher, 'install', target, '--human'],
    });
    if (terminal) {
      terminal.show(true);
      return true;
    }
    await runJson(executable, launcher, ['install', target, '--json'], stopped.signal);
    await refresh();
    return true;
  }

  const webviewProvider = new FleetWebviewProvider({
    onOpenFile: openClaimFile,
    onReleaseAgent: (repoRoot, agentId, displayName) => clearAgentSession({ repoRoot, agentId, displayName }),
    onClearConflicts: clearConflicts,
    onRunRepair: runRepair,
    onRunAudit: (repoRoot) => runAudit(repoRoot),
    onRunDoctor: (repoRoot) => runDoctor(repoRoot),
    onRunGc: (repoRoot) => runGc(repoRoot),
    onInstallGlobal: installGlobal,
    onRefresh: refresh,
    onShowDetails: async () => {
      detailsMode = true;
      await refresh();
      output.show(true);
    },
  });

  async function connectMcp() {
    const current = ++generation;
    registration?.dispose();
    registration = undefined;

    if (!vscode.workspace.isTrusted || !folders().length) {
      registered = 'Open a trusted local workspace to offer MCP.';
      return;
    }
    if (!vscode.workspace.getConfiguration('kith').get<boolean>('mcp.enabled', true)) {
      registered = 'MCP disabled in Kith settings.';
      return;
    }

    try {
      const existing = existingKith(configurationFiles());
      if (existing) {
        registered = `Existing Kith configuration preserved: ${existing}`;
        return;
      }
      const executable = await node();
      if (stopped.signal.aborted || current !== generation) return;
      const profile = vscode.workspace.getConfiguration('kith').get<string>('mcp.profile', 'compact');
      const mcpArgs = profile === 'full' ? [launcher, 'mcp'] : [launcher, 'mcp', '--compact'];
      const cursor = cursorApi();

      if (cursor?.registerServer) {
        cursor.registerServer({ name: 'kith-editor', server: { command: executable, args: mcpArgs, env: {} } });
        registration = new vscode.Disposable(() => cursor.unregisterServer('kith-editor'));
        registered = 'Bundled Kith offered through Cursor MCP. Cursor manages server approval and start status.';
      } else if (vscode.lm?.registerMcpServerDefinitionProvider) {
        registration = vscode.lm.registerMcpServerDefinitionProvider('kith.editor', {
          onDidChangeMcpServerDefinitions: changed.event,
          provideMcpServerDefinitions: () => [
            new vscode.McpStdioServerDefinition('Kith', executable, mcpArgs, {}, context.extension.packageJSON.version),
          ],
        });
        registered = 'Bundled Kith offered through VS Code MCP. VS Code manages server approval and start status.';
      } else {
        registered = 'Update this editor to use native MCP registration. No configuration was changed.';
      }
    } catch (error) {
      registered = error instanceof Error ? error.message : String(error);
    }
  }

  function updateStatusBar(currentSnapshot: WorkspaceSnapshot) {
    const fleetSummary = summarizeFleet(currentSnapshot.fleet);
    if (!currentSnapshot.complete) {
      bar.text = '$(question) Kith';
      bar.backgroundColor = undefined;
    } else if (fleetSummary.conflicts > 0) {
      bar.text = `$(error) Kith: ${fleetSummary.conflicts} conflict${fleetSummary.conflicts === 1 ? '' : 's'}`;
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.errorBackground');
    } else if (fleetSummary.blockedAgents > 0) {
      bar.text = `$(warning) Kith: ${fleetSummary.blockedAgents} blocked`;
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.warningBackground');
    } else if (currentSnapshot.attention > 0) {
      bar.text = '$(warning) Kith';
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.warningBackground');
    } else if (currentSnapshot.tasks > 0) {
      const claims = fleetSummary.liveLocks ? ` | ${fleetSummary.liveLocks} claim${fleetSummary.liveLocks === 1 ? '' : 's'}` : '';
      bar.text = `$(organization) Kith: ${currentSnapshot.tasks} task${currentSnapshot.tasks === 1 ? '' : 's'}${claims}`;
      bar.backgroundColor = undefined;
    } else if (fleetSummary.activeAgents > 0) {
      const claims = fleetSummary.liveLocks ? ` | ${fleetSummary.liveLocks} claim${fleetSummary.liveLocks === 1 ? '' : 's'}` : '';
      bar.text = `$(organization) Kith: ${fleetSummary.activeAgents} agent${fleetSummary.activeAgents === 1 ? '' : 's'}${claims}`;
      bar.backgroundColor = undefined;
    } else if (fleetSummary.soloPeers > 0) {
      bar.text = `$(shield) Kith: armed (${fleetSummary.soloPeers} solo)`;
      bar.backgroundColor = undefined;
    } else {
      bar.text = '$(shield) Kith';
      bar.backgroundColor = undefined;
    }

    bar.tooltip = currentSnapshot.complete
      ? 'Open Kith sidebar: live agents, file claims, and conflicts'
      : 'Kith status unavailable. Click to inspect workspace.';
  }

  async function refresh(): Promise<WorkspaceSnapshot> {
    if (stopped.signal.aborted) return snapshot;
    if (busy) {
      refreshPending = true;
      if (inFlight) await inFlight;
      if (stopped.signal.aborted || busy || !refreshPending) return snapshot;
    }

    refreshPending = false;
    busy = true;

    const run = (async () => {
      try {
        const roots = folders();
        const setup = globalSetupSummary();

        if (!vscode.workspace.isTrusted || !roots.length) {
          snapshot = {
            tasks: 0,
            attention: 0,
            details: '',
            complete: false,
            overlaps: 0,
            roots: 0,
            text: 'Open a trusted local workspace. Kith has not run a repository process.',
            fleet: [],
          };
          webviewProvider.update({
            trusted: vscode.workspace.isTrusted,
            hasWorkspace: roots.length > 0,
            mcpStatus: registered,
            setup,
            snapshots: [],
          });
          decorations.update([]);
        } else {
          const executable = await node();
          let complete = true;
          const activeSetup = [
            setup.claudeHooks ? 'Claude hooks' : '',
            setup.cursorHooks ? 'Cursor hooks' : '',
            setup.autostart ? 'macOS autostart' : '',
          ].filter(Boolean);
          const setupNote = activeSetup.length
            ? `Background hooks: ${activeSetup.join(', ')} active.`
            : 'Background hooks: not installed (run "Kith: Install Global Hooks & Autostart" or `npx kith-coord install` for cross-session hooks).';

          const lines = [
            `Kith read-only observations (${new Date().toLocaleString()})`,
            registered,
            setupNote,
            '',
            'Overlaps are different or unverified dirty copies, not proven merge conflicts. File writers cannot be identified from these observations.',
            '',
          ];
          const inspected = new Set<string>();
          const overlaps = new Set<string>();
          const sessions = new Set<string>();
          const taskIds = new Set<string>();
          const working: string[] = [];
          const waiting: string[] = [];
          const attention: string[] = [];
          const resources: string[] = [];
          const saved = new Set<string>();
          const fleet: FleetSnapshot[] = [];

          for (const folder of roots) {
            const [result, fleetResult] = await Promise.all([
              runJson(executable, launcher, ['watch', folder.uri.fsPath, '--once', '--raw'], stopped.signal),
              fetchFleetStatus(executable, launcher, folder.uri.fsPath, stopped.signal).catch(
                (error: unknown): FleetSnapshot => ({
                  root: folder.uri.fsPath,
                  state: 'unavailable',
                  error: error instanceof Error ? error.message : String(error),
                  agents: [],
                  locks: [],
                  conflicts: [],
                  mergeQueue: [],
                  resources: [],
                  tasks: [],
                })
              ),
            ]);
            if (fleetResult.state !== 'unavailable' && Array.isArray(result.worktrees)) {
              fleetResult.worktrees = result.worktrees;
            }
            fleet.push(fleetResult);

            const coordination = result.coordination;
            if (!coordination?.available) complete = false;
            for (const key of coordination?.sessionKeys ?? []) sessions.add(key);

            for (const task of coordination?.working ?? []) {
              const key = JSON.stringify([task.checkout, task.taskId]);
              if (taskIds.has(key)) continue;
              taskIds.add(key);
              working.push(
                `${task.agentId}: ${task.title}`,
                `  ${task.checkout}`,
                `  Claimed: ${task.scopes.length ? task.scopes.join(', ') : 'no current file claims'}`
              );
            }
            for (const row of coordination?.waiting ?? []) {
              waiting.push(
                `${row.agentId} -> ${row.resource}; held by ${row.holder ?? 'not recorded'} (queue ${row.position})`
              );
            }
            for (const row of coordination?.attention ?? []) {
              attention.push(`${row.message}. ${row.nextStep}`);
            }
            for (const row of coordination?.using ?? []) {
              resources.push(`${row.agentId}: ${row.resource} (${row.detail})`);
            }

            lines.push(folder.uri.fsPath);
            if (!result.complete) {
              complete = false;
              lines.push('  Scan unavailable; no clean verdict.');
            }
            const alerts = (result.collisions ?? []).filter((alert: { id: string }) => !overlaps.has(alert.id));
            for (const alert of alerts) overlaps.add(alert.id);
            lines.push(
              `  ${alerts.length} differing or unverified shared dirty paths across ${(result.repos ?? []).length} checkouts.`
            );
            for (const alert of alerts.slice(0, 100)) {
              lines.push(`  - ${alert.filePath}\n    ${alert.repos.join('\n    ')}`);
            }
            if (alerts.length > 100) lines.push(`  ... ${alerts.length - 100} more paths omitted.`);
            for (const error of result.errors ?? []) lines.push(`  Unavailable: ${error.message}`);
            if (result.ownershipComplete !== true) complete = false;

            const activityLabels: Record<string, string> = {
              active: 'Active Kith lease',
              retained: 'Retained',
              unregistered: 'No Kith session',
              unknown: 'Ownership unavailable',
            };
            for (const row of result.worktrees ?? []) {
              if (inspected.has(row.path)) continue;
              inspected.add(row.path);
              if (row.activity === 'retained') saved.add(row.path);
              const activity = activityLabels[row.activity] ?? 'Ownership unavailable';
              lines.push(
                `  ${row.label}: ${activity}; ${row.dirtyFiles ?? 'unknown'} Git changes; ${row.sharedDirtyPaths} shared dirty paths`,
                `    ${row.path}${row.agentIds?.length ? ` (${row.agentIds.join(', ')})` : ''}`,
                `    ${row.detail}`
              );
            }
            lines.push('');
          }

          const summary = [`Kith status (${new Date().toLocaleString()})`, registered, setupNote, ''];
          if (!complete) summary.push('Status unavailable or partial. Inspect details before acting.');
          if (attention.length) summary.push('Needs attention', ...new Set(attention), '');
          summary.push(
            taskIds.size
              ? `Coordinating ${taskIds.size} task(s)`
              : sessions.size
                ? `${sessions.size} session(s) recorded; no task started`
                : 'Watching only: no active Kith tasks'
          );
          if (!taskIds.size) {
            summary.push(
              'Ask your agent: Use Kith for this task; claim its files, work in an isolated worktree and verify before integrating.'
            );
          }
          summary.push(...working, '');
          if (waiting.length) summary.push('Waiting', ...new Set(waiting), '');
          if (resources.length) summary.push('Shared resources', ...new Set(resources), '');
          if (overlaps.size) {
            summary.push(
              `Review before integration: ${overlaps.size} shared files. Different copies do not establish a merge conflict.`,
              ''
            );
          }
          if (saved.size) {
            summary.push(`Saved work: ${saved.size} checkout(s). Preserved for inspection; no cleanup performed.`);
          }
          summary.push('Details: Kith: Show Coordination Details. Writes outside Kith are not attributed.');

          webviewProvider.update({
            trusted: true,
            hasWorkspace: true,
            mcpStatus: registered,
            setup,
            snapshots: fleet,
          });
          decorations.update(fleet);
          snapshot = {
            tasks: taskIds.size,
            attention: attention.length,
            details: lines.join('\n'),
            complete,
            overlaps: overlaps.size,
            roots: roots.length,
            text: summary.join('\n'),
            fleet,
          };
        }

        updateStatusBar(snapshot);
        output.replace(`${detailsMode ? snapshot.details : snapshot.text}\n`);
      } catch (error) {
        webviewProvider.update({
          trusted: vscode.workspace.isTrusted,
          hasWorkspace: folders().length > 0,
          mcpStatus: registered,
          setup: globalSetupSummary(),
          snapshots: [],
        });
        decorations.update([]);
        snapshot = {
          ...snapshot,
          complete: false,
          fleet: [],
          text: `Kith observation unavailable.\n${registered}\n${error instanceof Error ? error.message : String(error)}`,
        };
        bar.text = '$(question) Kith';
        bar.backgroundColor = undefined;
        output.replace(`${detailsMode ? snapshot.details : snapshot.text}\n`);
      } finally {
        busy = false;
      }
      return snapshot;
    })();

    inFlight = run;
    const result = await run;
    if (inFlight === run) inFlight = undefined;
    if (refreshPending && !stopped.signal.aborted) return refresh();
    return result;
  }

  function schedule() {
    if (timer) clearInterval(timer);
    const seconds = vscode.workspace.getConfiguration('kith').get<number>('statusIntervalSeconds', 15);
    timer = setInterval(() => {
      void refresh();
    }, Math.max(5, Math.min(300, seconds)) * 1000);
  }

  context.subscriptions.push(
    output,
    bar,
    changed,
    webviewProvider,
    decorations,
    vscode.commands.registerCommand('kith.showStatus', async () => {
      detailsMode = false;
      await refresh();
      output.show(true);
      return snapshot;
    }),
    vscode.commands.registerCommand('kith.refresh', refresh),
    vscode.commands.registerCommand('kith.showDetails', async () => {
      detailsMode = true;
      await refresh();
      output.show(true);
      return snapshot;
    }),
    vscode.commands.registerCommand('kith.showFleet', async () => {
      await refresh();
      await showFleet();
      return snapshot.fleet;
    }),
    vscode.commands.registerCommand('kith.runRepair', (repoRoot?: string) => runRepair(repoRoot)),
    vscode.commands.registerCommand('kith.runAudit', (repoRoot?: string) => runAudit(repoRoot)),
    vscode.commands.registerCommand('kith.runDoctor', (repoRoot?: string) => runDoctor(repoRoot)),
    vscode.commands.registerCommand('kith.clearAgentSession', clearAgentSession),
    vscode.commands.registerCommand('kith.clearConflicts', clearConflicts),
    vscode.commands.registerCommand('kith.runGc', (repoRoot?: string) => runGc(repoRoot)),
    vscode.window.registerWebviewViewProvider('kith.fleet', webviewProvider, {
      webviewOptions: { retainContextWhenHidden: true },
    }),
    vscode.window.registerFileDecorationProvider(decorations),
    vscode.commands.registerCommand('kith.installGlobal', installGlobal),
    vscode.workspace.onDidChangeWorkspaceFolders(() => {
      void connectMcp().then(refresh);
    }),
    vscode.workspace.onDidGrantWorkspaceTrust(() => {
      void connectMcp().then(refresh);
    }),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (
        event.affectsConfiguration('kith.nodePath') ||
        event.affectsConfiguration('kith.mcp.enabled') ||
        event.affectsConfiguration('kith.mcp.profile')
      ) {
        runtime = undefined;
        void connectMcp().then(refresh);
      }
      if (event.affectsConfiguration('kith.statusIntervalSeconds')) schedule();
      if (event.affectsConfiguration('kith.fleetDecorations')) decorations.refresh();
    }),
    new vscode.Disposable(() => {
      stopped.abort();
      if (timer) clearInterval(timer);
      registration?.dispose();
    })
  );

  const ready = connectMcp().then(refresh);
  schedule();
  return {
    ready,
    refresh,
    getSnapshot: () => snapshot,
    getRegistration: () => registered,
  };
}
