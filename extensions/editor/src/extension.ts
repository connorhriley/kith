import * as vscode from 'vscode';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { resolveKithBinary, runJson, runText, existingKith, globalSetupSummary } from './runtime';
import {
  ACTIVE_ACTIVITY_WINDOW_MS,
  buildFleetViewModel,
  ClaimDecorationProvider,
  deriveAgentSessionState,
  emptyFleetSnapshot,
  fetchFleetStatus,
  normalizeClaimPattern,
  summarizeFleet,
  type FleetSnapshot,
  type FleetViewModelRepo,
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

function safeRealpath(target: string): string | null {
  try {
    return fs.realpathSync.native(path.resolve(target));
  } catch {
    return null;
  }
}

export function activate(context: vscode.ExtensionContext) {
  const output = vscode.window.createOutputChannel('Kith');
  const bar = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 20);
  bar.command = 'kith.showFleet';
  bar.text = '$(shield) Kith';
  bar.accessibilityInformation = { label: 'Kith coordination status', role: 'button' };
  bar.show();

  const stopped = new AbortController();
  const changed = new vscode.EventEmitter<void>();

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

  const resolveBinary = (): Promise<string> => {
    if (!runtime) {
      const configured =
        vscode.workspace.getConfiguration('kith').inspect<string>('binaryPath')?.globalValue ?? '';
      runtime = resolveKithBinary(configured, context.extensionPath).catch((err) => {
        // Never cache failed lookups so installing Kith or updating settings recovers immediately.
        runtime = undefined;
        throw err;
      });
    }
    return runtime;
  };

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

  function allowedRoots(): Set<string> {
    const roots = new Set<string>();
    for (const folder of folders()) {
      const real = safeRealpath(folder.uri.fsPath);
      if (real) roots.add(real);
    }
    for (const fleet of snapshot.fleet) {
      const realRepo = safeRealpath(fleet.root);
      if (realRepo) roots.add(realRepo);
      for (const wt of fleet.worktrees ?? []) {
        const realWt = safeRealpath(wt.path);
        if (realWt) roots.add(realWt);
      }
      for (const agent of fleet.agents) {
        if (agent.worktree_path) {
          const realAgentWt = safeRealpath(agent.worktree_path);
          if (realAgentWt) roots.add(realAgentWt);
        }
      }
    }
    return roots;
  }

  async function openClaimFile(repoRoot: string, pattern: string): Promise<boolean> {
    if (!vscode.workspace.isTrusted || !repoRoot || !pattern) return false;
    const clean = normalizeClaimPattern(pattern);
    if (!clean || /[*?]/.test(clean) || !vscode.Uri?.file) return false;
    const realRoot = safeRealpath(repoRoot);
    if (!realRoot || !allowedRoots().has(realRoot)) return false;

    const fullPath = path.resolve(realRoot, clean);
    const lexicalRel = path.relative(realRoot, fullPath);
    if (lexicalRel.startsWith('..') || path.isAbsolute(lexicalRel)) return false;

    const realTarget = safeRealpath(fullPath);
    if (!realTarget) return false;
    const realRel = path.relative(realRoot, realTarget);
    if (realRel.startsWith('..') || path.isAbsolute(realRel)) return false;

    await vscode.commands.executeCommand('vscode.open', vscode.Uri.file(realTarget));
    return true;
  }

  function resolveTargetRepo(explicitRoot?: string): string | undefined {
    return explicitRoot ?? webviewProvider.getSelectedRepo() ?? folders()[0]?.uri.fsPath;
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
    webviewProvider.setBusy('Releasing session...');
    try {
      const executable = await resolveBinary();
      await runText(executable, ['--repo', item.repoRoot, 'session', 'clear', item.agentId], stopped.signal);
      await refresh();
      return true;
    } catch (error) {
      void vscode.window.showErrorMessage?.(`Kith release failed: ${error instanceof Error ? error.message : String(error)}`);
      return false;
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function clearConflicts(repoRoot?: string): Promise<boolean> {
    const target = resolveTargetRepo(repoRoot);
    if (!vscode.workspace.isTrusted || !target) return false;
    const choice = await vscode.window.showWarningMessage?.(
      'Clear active sessions and conflict state for this repository? Only do this after resolving overlapping edits.',
      { modal: true },
      'Clear Conflicts'
    );
    if (choice !== 'Clear Conflicts') return false;
    webviewProvider.setBusy('Clearing conflicts...');
    try {
      const executable = await resolveBinary();
      await runText(executable, ['--repo', target, 'session', 'clear'], stopped.signal);
      await refresh();
      return true;
    } catch (error) {
      void vscode.window.showErrorMessage?.(`Kith clear failed: ${error instanceof Error ? error.message : String(error)}`);
      return false;
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function runDiagnosticCommand(
    kind: 'audit' | 'doctor',
    busyLabel: string,
    formatReport: (report: Record<string, any>, target: string) => string,
    repoRoot?: string
  ) {
    if (!vscode.workspace.isTrusted || !folders().length) {
      output.replace(`Open a trusted local workspace before running Kith ${kind}.\n`);
      output.show(true);
      return [];
    }
    webviewProvider.setBusy(busyLabel);
    try {
      const executable = await resolveBinary();
      const target = resolveTargetRepo(repoRoot);
      const targets = target ? [target] : folders().map((folder) => folder.uri.fsPath);
      const reports = await Promise.all(
        targets.map((t) => runJson(executable, [kind, '--json', '--repo', t], stopped.signal))
      );
      const sections = reports.map((report, i) => formatReport(report, targets[i]));
      output.replace(`${sections.join('\n\n')}\n`);
      if (reports[0]) {
        const panelRoot = typeof reports[0].repository === 'string'
          ? reports[0].repository
          : (reports[0].repository?.root ?? targets[0]);
        webviewProvider.setDiagnostic({
          kind,
          repoRoot: panelRoot,
          generatedAt: Date.now(),
          data: reports[0],
        });
      }
      return reports;
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      output.replace(`Kith ${kind} failed: ${message}\n`);
      void vscode.window.showErrorMessage?.(`Kith ${kind} failed: ${message}`);
      return [];
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function runAudit(repoRoot?: string) {
    return runDiagnosticCommand(
      'audit',
      'Running audit...',
      (report, target) => {
        const topConflicts = Array.isArray(report.topConflictFiles) ? report.topConflictFiles : [];
        const crossBranch = Array.isArray(report.crossBranchFiles) ? report.crossBranchFiles : [];
        const hotspots = Array.isArray(report.hotspotFiles) ? report.hotspotFiles : [];
        const lines = [
          `Kith audit | ${report.repository ?? target} | last ${report.days ?? 14} day(s)`,
          `  Lock conflicts recorded: ${report.conflictEvents ?? 0}`,
          ...(topConflicts.length
            ? [
                '  Hottest conflict files:',
                ...topConflicts.slice(0, 5).map((row: { count: number; file: string }) => `    ${row.count}x ${row.file}`),
              ]
            : []),
          ...(crossBranch.length
            ? [
                '  Cross-branch rework risk:',
                ...crossBranch
                  .slice(0, 5)
                  .map((row: { file: string; branches: string[] }) => `    ${row.file} (${row.branches.join(', ')})`),
              ]
            : []),
          ...(hotspots.length
            ? [
                '  Top churn hotspots:',
                ...hotspots.slice(0, 5).map((row: { count: number; file: string }) => `    ${row.count}x ${row.file}`),
              ]
            : []),
        ];
        return lines.join('\n');
      },
      repoRoot
    );
  }

  async function runDoctor(repoRoot?: string) {
    return runDiagnosticCommand(
      'doctor',
      'Running health check...',
      (report, target) => {
        const checks = Array.isArray(report.checks) ? report.checks : [];
        const lines = [
          `Kith doctor | ${report.ok ? 'OK' : 'ISSUES FOUND'} | ${target}`,
          ...checks.map(
            (chk: { ok: boolean; name: string; detail?: string }) =>
              `  ${chk.ok ? '+' : '!'} ${chk.name}: ${chk.detail ?? (chk.ok ? 'ok' : 'failed')}`
          ),
        ];
        return lines.join('\n');
      },
      repoRoot
    );
  }

  async function runGc(repoRoot?: string): Promise<boolean> {
    const target = resolveTargetRepo(repoRoot);
    if (!vscode.workspace.isTrusted || !target) return false;
    webviewProvider.setBusy('Previewing cleanup...');
    try {
      const executable = await resolveBinary();
      const preview = await runJson(executable, ['gc', '--dry-run', '--json', '--repo', target], stopped.signal);
      const stats = preview.stats ?? {};
      const total =
        Number(preview.reaped ?? 0) +
        Number(stats.prunedLocks ?? 0) +
        Number(stats.prunedSessions ?? 0) +
        Number(stats.prunedTasks ?? 0) +
        Number(stats.prunedHandoffs ?? 0) +
        Number(stats.prunedEvents ?? 0);
      if (total === 0) {
        void vscode.window.showInformationMessage?.('Kith GC: nothing to clean in this repository.');
        return false;
      }
      const summary = [
        preview.reaped ? `${preview.reaped} dead session(s)` : '',
        stats.prunedLocks ? `${stats.prunedLocks} expired lock(s)` : '',
        stats.prunedSessions ? `${stats.prunedSessions} old session(s)` : '',
        stats.prunedTasks ? `${stats.prunedTasks} done task(s)` : '',
        stats.prunedHandoffs ? `${stats.prunedHandoffs} old handoff(s)` : '',
        stats.prunedEvents ? `${stats.prunedEvents} old event(s)` : '',
      ]
        .filter(Boolean)
        .join(', ');

      const choice = await vscode.window.showWarningMessage?.(
        `Clean up ${summary}? Active sessions, dirty worktrees, unmerged branches, and open handoffs are preserved.`,
        { modal: true },
        'Clean Up'
      );
      if (choice !== 'Clean Up') return false;
      webviewProvider.setBusy('Running GC...');
      await runJson(executable, ['gc', '--json', '--repo', target], stopped.signal);
      await refresh();
      return true;
    } catch (error) {
      void vscode.window.showErrorMessage?.(`Kith GC failed: ${error instanceof Error ? error.message : String(error)}`);
      return false;
    } finally {
      webviewProvider.setBusy(null);
    }
  }

  async function installGlobal(): Promise<boolean> {
    if (!vscode.workspace.isTrusted) {
      void vscode.window.showWarningMessage?.('Open a trusted local workspace before running Kith install.');
      return false;
    }
    const target = resolveTargetRepo() ?? os.homedir();
    try {
      const executable = await resolveBinary();
      const terminal = vscode.window.createTerminal?.({
        name: 'Kith Install',
        shellPath: executable,
        shellArgs: ['install', target, '--human'],
      });
      if (terminal) {
        terminal.show(true);
        return true;
      }
      await runJson(executable, ['install', target, '--json'], stopped.signal);
      await refresh();
      return true;
    } catch (error) {
      void vscode.window.showErrorMessage?.(`Kith install failed: ${error instanceof Error ? error.message : String(error)}`);
      return false;
    }
  }

  const webviewProvider = new FleetWebviewProvider({
    onOpenFile: openClaimFile,
    onReleaseAgent: (repoRoot, agentId, displayName) => clearAgentSession({ repoRoot, agentId, displayName }),
    onClearConflicts: clearConflicts,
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
      const executable = await resolveBinary();
      if (stopped.signal.aborted || current !== generation) return;
      const mcpArgs = ['mcp'];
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

  function updateStatusBar(currentSnapshot: WorkspaceSnapshot, viewModels: FleetViewModelRepo[]) {
    const fleetSummary = summarizeFleet(currentSnapshot.fleet, viewModels);
    let a11yLabel = 'Kith coordination ready';
    if (!currentSnapshot.complete) {
      bar.text = '$(question) Kith';
      bar.backgroundColor = undefined;
      a11yLabel = 'Kith status unavailable';
    } else if (fleetSummary.conflicts > 0) {
      bar.text = `$(error) Kith: ${fleetSummary.conflicts} conflict${fleetSummary.conflicts === 1 ? '' : 's'}`;
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.errorBackground');
      a11yLabel = `Kith error: ${fleetSummary.conflicts} active conflict${fleetSummary.conflicts === 1 ? '' : 's'}`;
    } else if (fleetSummary.blockedAgents > 0) {
      bar.text = `$(warning) Kith: ${fleetSummary.blockedAgents} blocked`;
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.warningBackground');
      a11yLabel = `Kith warning: ${fleetSummary.blockedAgents} blocked agent${fleetSummary.blockedAgents === 1 ? '' : 's'}`;
    } else if (currentSnapshot.attention > 0) {
      bar.text = '$(warning) Kith';
      bar.backgroundColor = new vscode.ThemeColor('statusBarItem.warningBackground');
      a11yLabel = `Kith warning: ${currentSnapshot.attention} item${currentSnapshot.attention === 1 ? '' : 's'} need attention`;
    } else if (currentSnapshot.tasks > 0) {
      const claims = fleetSummary.liveLocks ? ` | ${fleetSummary.liveLocks} claim${fleetSummary.liveLocks === 1 ? '' : 's'}` : '';
      bar.text = `$(organization) Kith: ${currentSnapshot.tasks} task${currentSnapshot.tasks === 1 ? '' : 's'}${claims}`;
      bar.backgroundColor = undefined;
      a11yLabel = `Kith: ${currentSnapshot.tasks} active task${currentSnapshot.tasks === 1 ? '' : 's'}, ${fleetSummary.liveLocks} file claim${fleetSummary.liveLocks === 1 ? '' : 's'}`;
    } else if (fleetSummary.activeAgents > 0) {
      const claims = fleetSummary.liveLocks ? ` | ${fleetSummary.liveLocks} claim${fleetSummary.liveLocks === 1 ? '' : 's'}` : '';
      bar.text = `$(organization) Kith: ${fleetSummary.activeAgents} agent${fleetSummary.activeAgents === 1 ? '' : 's'}${claims}`;
      bar.backgroundColor = undefined;
      a11yLabel = `Kith: ${fleetSummary.activeAgents} active agent${fleetSummary.activeAgents === 1 ? '' : 's'}, ${fleetSummary.liveLocks} file claim${fleetSummary.liveLocks === 1 ? '' : 's'}`;
    } else {
      bar.text = '$(shield) Kith';
      bar.backgroundColor = undefined;
      a11yLabel = 'Kith coordination armed, no active conflicts';
    }

    bar.accessibilityInformation = { label: a11yLabel, role: 'button' };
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
            error: null,
          });
          decorations.update([]);
          updateStatusBar(snapshot, []);
        } else {
          const executable = await resolveBinary();
          const activeSetup = [
            setup.claudeHooks ? 'Claude hooks' : '',
            setup.cursorHooks ? 'Cursor hooks' : '',
            setup.autostart ? 'macOS autostart' : '',
          ].filter(Boolean);
          const setupNote = activeSetup.length
            ? `Background hooks: ${activeSetup.join(', ')} active.`
            : 'Background hooks: not installed (run "Kith: Install Global Hooks & Autostart" or `npx kith-coord install` for cross-session hooks).';

          const fetched = await Promise.all(
            roots.map(async (folder) => {
              try {
                const { snapshot: fleetSnap } = await fetchFleetStatus(executable, folder.uri.fsPath, stopped.signal);
                return { ok: true, folder: folder.uri.fsPath, snapshot: fleetSnap };
              } catch (error) {
                const message = error instanceof Error ? error.message : String(error);
                return {
                  ok: false,
                  folder: folder.uri.fsPath,
                  snapshot: emptyFleetSnapshot(folder.uri.fsPath, 'unavailable', message),
                };
              }
            })
          );

          let complete = true;
          const fleet: FleetSnapshot[] = [];
          const sessions = new Set<string>();
          const taskIds = new Set<string>();
          const working: string[] = [];
          const attention: string[] = [];
          const resources: string[] = [];
          const lines = [
            `Kith read-only observations (${new Date().toLocaleString()})`,
            registered,
            setupNote,
            '',
          ];

          for (const item of fetched) {
            fleet.push(item.snapshot);
            if (!item.ok || item.snapshot.state === 'unavailable') {
              complete = false;
              lines.push(item.folder, `  Unavailable: ${item.snapshot.error ?? 'daemon unreachable'}`, '');
              continue;
            }
            const s = item.snapshot;
            for (const a of s.agents) {
              sessions.add(a.id);
              const locks = s.locks.filter((l) => l.owner_agent_id === a.id).map((l) => l.pattern);
              const activeTask = s.tasks.find((t) => t.status === 'active' && t.owner_agent_id === a.id);
              if (activeTask) {
                taskIds.add(`${s.root}:${activeTask.id}`);
              }
              working.push(
                `${a.id}: ${activeTask?.title ?? 'Active session'}`,
                `  ${a.worktree_path ?? s.root}`,
                `  Claimed: ${locks.length ? locks.join(', ') : 'no current file claims'}`
              );
            }
            for (const m of s.mergeQueue) {
              if (m.status === 'failed') {
                attention.push(`Integration failed: ${m.branch ?? 'branch'}. ${m.diagnostics_output ?? ''}`);
              }
            }
            for (const r of s.resources) {
              resources.push(`${r.owner_agent_id}: ${r.type}:${r.name} (${r.value})`);
            }
            lines.push(
              s.root,
              `  Mode: ${s.workflowMode ?? 'main'} | ${s.agents.length} active session(s) | ${s.locks.length} lock(s)`,
              ''
            );
          }

          const viewModels = fleet.map((snap) => buildFleetViewModel(snap));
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
          if (resources.length) summary.push('Shared resources', ...new Set(resources), '');
          summary.push('Details: Kith: Show Coordination Details. Writes outside Kith are not attributed.');

          webviewProvider.update({
            trusted: true,
            hasWorkspace: true,
            mcpStatus: registered,
            setup,
            snapshots: fleet,
            viewModels,
            error: null,
          });
          decorations.update(fleet);
          snapshot = {
            tasks: taskIds.size,
            attention: attention.length,
            details: lines.join('\n'),
            complete,
            overlaps: 0,
            roots: roots.length,
            text: summary.join('\n'),
            fleet,
          };
          updateStatusBar(snapshot, viewModels);
        }

        output.replace(`${detailsMode ? snapshot.details : snapshot.text}\n`);
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        webviewProvider.update({
          trusted: vscode.workspace.isTrusted,
          hasWorkspace: folders().length > 0,
          mcpStatus: registered,
          setup: globalSetupSummary(),
          snapshots: [],
          error: message,
        });
        decorations.update([]);
        snapshot = {
          ...snapshot,
          complete: false,
          fleet: [],
          text: `Kith observation unavailable.\n${registered}\n${message}`,
        };
        bar.text = '$(question) Kith';
        bar.backgroundColor = undefined;
        bar.accessibilityInformation = { label: `Kith error: ${message}`, role: 'button' };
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
        event.affectsConfiguration('kith.binaryPath') ||
        event.affectsConfiguration('kith.mcp.enabled')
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
