#!/usr/bin/env node
import fs from 'node:fs';
import path from 'node:path';
import { KITH_VERSION } from '../version.js';

import { formatBrief } from '../core/brief.js';
import { buildSwarmPrompts, KithEngine } from '../core/engine.js';
import { gcCoordination } from '../core/gc.js';
import { parseWorkflowMode } from '../core/mode.js';
import { readBrief, readCoordinationState, recoveryReport } from '../core/observation.js';
import { discoverChildRepositories, discoverRepository, physicalPath } from '../core/repository.js';
import { clearAutoSession, listRepoPresence, resolveHomeDir } from './auto-session.js';
import { bootoutHostAutostart } from './autostart.js';
import { runEngineCommand } from './coord-commands.js';
import { repairCoordinationDatabase } from '../core/coord-wal.js';
import { isCoordinationStateError } from '../core/state-error.js';
import { doctorReport } from './doctor.js';
import { helpTopic, interruptible, parseFlags, printCommandHelp, printHelp } from './flags.js';
import { formatDoctorHuman, formatGcHuman, formatInstallHuman, formatRepairHuman, formatStatusHuman, formatWorkspaceStatusHuman, shouldUseHumanOutput } from './format.js';
import { handleHookCommand } from './hook-commands.js';
import { enforcementMode } from './hook-handler.js';
import { INTEGRATIONS, Integration, initializeKithRepository } from './init.js';
import { installKith } from './install.js';
import { startRadar } from './radar.js';
import { runWithKith } from './run.js';
import { installedCliPath } from './runtime.js';
import { uninstallKith } from './setup-ledger.js';
import { runWatchCommand } from './watch-command.js';
import { sweepStaleKithTempDirsOnce } from '../core/temp-dirs.js';

function suppressSqliteExperimentalWarning(): void {
  // Node's experimental SQLite warning adds noise to short-lived CLI and hook invocations.
  const emitWarning = process.emitWarning.bind(process) as (...args: unknown[]) => void;
  process.emitWarning = ((warning: unknown, ...rest: unknown[]) => {
    const type = typeof rest[0] === 'string' ? rest[0] : (rest[0] as { type?: string } | undefined)?.type;
    const text = typeof warning === 'string' ? warning : (warning as Error | undefined)?.message ?? '';
    if (type === 'ExperimentalWarning' && /SQLite/i.test(text)) return;
    return emitWarning(warning, ...rest);
  }) as typeof process.emitWarning;
}

async function runLegacySetupCommand(
  targetDir: string,
  flags: Record<string, string | boolean>
): Promise<void> {
  const report = await installKith({
    targetDir,
    dryRun: Boolean(flags['dry-run']),
    full: !flags.compact,
    noHooks: !flags.hooks,
    noRadar: Boolean(flags['no-radar']),
    project: true,
    strictRadar: true,
  });
  console.log(`\n✨ Kith Auto-Detect & Setup for ${report.targetDir}\n`);
  for (const r of report.clients) {
    const statusIcon = r.configured ? '✓' : r.found ? '!' : '✗';
    console.log(`  ${statusIcon} ${r.clientName.padEnd(24)} -> ${r.notes}`);
  }
  if (!report.ok && report.radar.state !== 'failed') process.exitCode = 1;
  console.log(`\n${report.dryRun ? 'Would retain' : 'Runtime retained at'}: ${report.cliPath}`);
  if (!report.dryRun) console.log('Retained server: MCP discovery passed. Client connection is checked in your client.');
  if (!report.clients.some(r => r.clientName === 'Project instructions')) console.log('For project guidance, run setup with the Git checkout path.');
  if (process.platform === 'darwin' && !flags['no-radar']) {
    if (report.radar.state === 'failed') {
      console.error(report.radar.notes);
      process.exitCode = 1;
    } else {
      console.log(report.radar.notes);
    }
  }
  console.log('Restart/reconnect configured clients and approve Kith in their MCP controls.');
  console.log('Then ask your agent: Use Kith for this task; claim its files, use an isolated worktree and verify before integrating.');
  console.log('Setup does not claim work. The coordination view shows a task only after the agent begins it.');
  console.log('Existing hooks, permissions and custom launchers are preserved. Review skipped entries.\n');
}

async function main(): Promise<void> {
  suppressSqliteExperimentalWarning();
  sweepStaleKithTempDirsOnce();
  const { positional, flags, passthroughCmd } = parseFlags(process.argv.slice(2));
  const cmd = positional[0] ?? (!flags.help && !flags.version && !flags.json && (process.stdout.isTTY || Boolean(flags.human) || Boolean(flags.watch)) ? 'overview' : 'help');
  const subCmd = positional[1];
  const targetFromPositional = (['init', 'setup', 'install', 'gc', 'watch', 'menubar', 'bar', 'tray', 'doctor', 'recover', 'repair'].includes(cmd) && positional[1])
    ? path.resolve(positional[1])
    : undefined;
  const repoRoot = typeof flags.repo === 'string'
    ? path.resolve(flags.repo)
    : (targetFromPositional ?? (cmd === 'mcp' ? process.env.CLAUDE_PROJECT_DIR : undefined) ?? process.cwd());

  if (flags.version && !flags.help) { console.log(KITH_VERSION); return; }
  if (flags.help || cmd === 'help') {
    const topic = helpTopic(positional);
    if (topic) printCommandHelp(topic);
    else printHelp(Boolean(flags.all));
    return;
  }
  if (cmd === 'version') { console.log(KITH_VERSION); return; }

  if (cmd === 'init') {
    const integrations = typeof flags.only === 'string' ? flags.only.split(',') : undefined;
    if (integrations?.some((name) => !INTEGRATIONS.includes(name as Integration))) {
      throw new Error(`--only accepts: ${INTEGRATIONS.join(', ')}`);
    }
    let selectedMode = typeof flags.mode === 'string' ? parseWorkflowMode(flags.mode) : undefined;
    if (!selectedMode && !flags['dry-run'] && !flags.json && process.stdin.isTTY && process.stdout.isTTY) {
      const existing = readCoordinationState(repoRoot, { coordinationOnly: true });
      if (!existing.workflowModeConfigured) {
        const { createInterface } = await import('node:readline/promises');
        const rl = createInterface({ input: process.stdin, output: process.stderr });
        try {
          const answer = (await rl.question('Workflow mode [worktrees/main] (default: worktrees): ')).trim();
          selectedMode = answer ? parseWorkflowMode(answer) : 'worktrees';
        } finally {
          rl.close();
        }
      }
    }
    const report = initializeKithRepository(repoRoot, 'kith', {
      enforcement: enforcementMode(flags.enforcement),
      dryRun: Boolean(flags['dry-run']),
      refreshGuidance: Boolean(flags['refresh-guidance']),
      mode: selectedMode,
      mcpOnly: flags['mcp-only'] ? true : undefined,
      integrations: integrations as Integration[] | undefined,
    });
    console.log(JSON.stringify({ ok: true, ...report }, null, 2));
    return;
  }

  if (cmd === 'mcp') {
    const compact = flags.compact ? true : flags.full ? false : undefined;
    const { runKithMcpStdioServer } = await import('../mcp/server.js');
    await runKithMcpStdioServer(repoRoot, typeof flags.repo === 'string', { compact });
    return;
  }

  if (cmd === 'uninstall') {
    const dryRun = Boolean(flags['dry-run']);
    const home = resolveHomeDir();
    const scopeGlobal = Boolean(flags.global) || (!flags.repo && !positional[1] && physicalPath(repoRoot) !== home && fs.existsSync(path.join(home, '.coord/setup')));
    const target = flags.global ? home : repoRoot;
    if (physicalPath(target) === home) bootoutHostAutostart(home, dryRun);
    const report = uninstallKith(target, dryRun);
    if (scopeGlobal && physicalPath(target) !== home) {
      bootoutHostAutostart(home, dryRun);
      const globalReport = uninstallKith(home, dryRun);
      report.restored.push(...globalReport.restored);
      report.removed.push(...globalReport.removed);
      report.needsReview.push(...globalReport.needsReview);
      report.retained.push(...globalReport.retained);
      report.ok = report.ok && globalReport.ok;
    }
    console.log(JSON.stringify(report, null, 2));
    process.exitCode = report.ok ? 0 : 1;
    return;
  }

  // Read-only and session-free: runs for any shell, hook or agent, never creates or changes state, and never fails the caller.
  if (cmd === 'brief') {
    const scope = typeof flags.scope === 'string' ? flags.scope.split(',').map(glob => glob.trim()).filter(Boolean) : undefined;
    let rootLayout = null;
    try { rootLayout = discoverRepository(repoRoot); } catch { /* handled below */ }
    if (rootLayout && !rootLayout.commonGitDir && !flags.repo) {
      const children = discoverChildRepositories(repoRoot);
      if (children.length > 0) {
        const briefs = children.map(c => readBrief(c.checkoutRoot, { scopeGlobs: scope }));
        if (flags.json) {
          console.log(JSON.stringify({ workspace: rootLayout.checkoutRoot, repositories: briefs }, null, 2));
        } else {
          const formatted = briefs.map(b => formatBrief(b, { quiet: true })).filter(Boolean);
          if (formatted.length > 0) {
            console.log(formatted.join('\n\n'));
          } else if (!flags.quiet) {
            console.log(`Nothing is active or unfinished in Kith across ${children.length} repositories in ${rootLayout.checkoutRoot}.`);
          }
        }
        return;
      }
    }
    let brief;
    try { brief = readBrief(repoRoot, { scopeGlobs: scope }); }
    catch (error) {
      brief = {
        repository: repoRoot, mode: 'worktrees' as const, state: 'unavailable' as const,
        error: error instanceof Error ? error.message : String(error), observedAt: Date.now(),
        active: [], blockers: [], queued: { count: 0, stale: 0, next: [] }, handoffs: [], conflicts: [], empty: true, notice: '',
      };
    }
    if (flags.json) console.log(JSON.stringify(brief, null, 2));
    else { const text = formatBrief(brief, { quiet: Boolean(flags.quiet) }); if (text) console.log(text); }
    return;
  }

  if (cmd === 'install') {
    const targetDir = positional[1] ? path.resolve(positional[1]) : (typeof flags.repo === 'string' ? path.resolve(flags.repo) : process.cwd());
    const report = await installKith({
      targetDir,
      dryRun: Boolean(flags['dry-run']),
      full: Boolean(flags.full),
      noHooks: Boolean(flags['no-hooks']),
      noRadar: Boolean(flags['no-radar']),
      noAutostart: Boolean(flags['no-autostart']),
      project: Boolean(flags.project),
    });
    console.log(shouldUseHumanOutput(flags) ? formatInstallHuman(report) : JSON.stringify(report, null, 2));
    if (!report.ok) process.exitCode = 1;
    return;
  }

  if (cmd === 'gc') {
    const staleDays = typeof flags['stale-days'] === 'string' ? Number(flags['stale-days']) : undefined;
    const layout = discoverRepository(repoRoot);
    if (!layout.commonGitDir && !flags.repo) {
      const children = discoverChildRepositories(repoRoot);
      if (children.length > 0) {
        const reports = children.map(c => gcCoordination(c.checkoutRoot, {
          dryRun: Boolean(flags['dry-run']),
          staleDays,
          force: Boolean(flags.force),
        }));
        if (shouldUseHumanOutput(flags)) {
          console.log(reports.map(r => formatGcHuman(r)).join('\n'));
        } else {
          console.log(JSON.stringify({ ok: true, workspace: layout.checkoutRoot, repositories: reports }, null, 2));
        }
        return;
      }
    }
    const report = gcCoordination(repoRoot, {
      dryRun: Boolean(flags['dry-run']),
      staleDays,
      force: Boolean(flags.force),
    });
    console.log(shouldUseHumanOutput(flags) ? formatGcHuman(report) : JSON.stringify(report, null, 2));
    return;
  }

  if (cmd === 'run') {
    const scopeGlobs = typeof flags.scope === 'string' ? flags.scope.split(',').map(s => s.trim()).filter(Boolean) : undefined;
    const command = passthroughCmd.length ? passthroughCmd : positional.slice(1);
    process.exitCode = await runWithKith({
      repoRoot,
      agentId: typeof flags.agent === 'string' ? flags.agent : undefined,
      title: typeof flags.title === 'string' ? flags.title : undefined,
      scopeGlobs,
      worktree: Boolean(flags.worktree),
      main: Boolean(flags.main),
      keepWorktree: Boolean(flags.keep),
      verificationCmd: typeof flags.verify === 'string' ? flags.verify : undefined,
      quiet: Boolean(flags.quiet),
      command,
    });
    return;
  }

  const renderStatusText = (): { text: string; unavailable: boolean } => {
    const state = readCoordinationState(repoRoot);
    if (!state.repository.commonGitDir && !flags.repo) {
      const children = discoverChildRepositories(repoRoot);
      if (children.length > 0) {
        const enrichedChildren = children.map((child) => {
          const childState = readCoordinationState(child.checkoutRoot);
          const peers = child.commonGitDir ? listRepoPresence(undefined, child.commonGitDir) : [];
          return { state: { ...childState, ...(peers.length ? { presencePeers: peers } : {}) } };
        });
        return { text: formatWorkspaceStatusHuman(state.repository.root, enrichedChildren), unavailable: false };
      }
    }
    const presencePeers = state.repository.commonGitDir ? listRepoPresence(undefined, state.repository.commonGitDir) : [];
    return {
      text: formatStatusHuman({ ...state, ...(presencePeers.length ? { presencePeers } : {}) }),
      unavailable: state.state === 'unavailable',
    };
  };

  if (cmd === 'overview' || (cmd === 'status' && flags.watch && shouldUseHumanOutput(flags))) {
    if (flags.watch && shouldUseHumanOutput(flags)) {
      await interruptible(async (signal) => {
        while (!signal.aborted) {
          const { text } = renderStatusText();
          const stamp = new Date().toLocaleTimeString();
          process.stdout.write(`\x1b[2J\x1b[H[${stamp}] kith status --watch (Ctrl-C to stop)\n\n${text}\n`);
          await new Promise<void>((resolve) => {
            const timer = setTimeout(resolve, 2000);
            signal.addEventListener('abort', () => { clearTimeout(timer); resolve(); }, { once: true });
          });
        }
      });
      return;
    }
    const { text } = renderStatusText();
    console.log(text);
    console.log("\nRun 'kith help' for commands.");
    return;
  }

  if (cmd === 'doctor') {
    const report = doctorReport(repoRoot, resolveHomeDir());
    console.log(shouldUseHumanOutput(flags) ? formatDoctorHuman(report) : JSON.stringify(report, null, 2));
    process.exitCode = report.ok ? 0 : 1;
    return;
  }

  if (cmd === 'repair') {
    const report = repairCoordinationDatabase(repoRoot);
    console.log(shouldUseHumanOutput(flags) ? formatRepairHuman(report) : JSON.stringify(report, null, 2));
    process.exitCode = report.ok ? 0 : 1;
    return;
  }

  if (cmd === 'recover' || (cmd === 'status' && (flags.offline || (!flags.live && !fs.existsSync(path.join(discoverRepository(repoRoot).coordDir, 'state.db')))))) {
    if (cmd === 'status' && shouldUseHumanOutput(flags)) {
      const { text } = renderStatusText();
      console.log(text);
      process.exitCode = 0;
      return;
    }
    const state = cmd === 'recover' ? recoveryReport(repoRoot) : readCoordinationState(repoRoot);
    console.log(JSON.stringify(state, null, 2));
    process.exitCode = state.state === 'unavailable' ? 1 : 0;
    return;
  }

  if (cmd === 'prompt') {
    const prompts = buildSwarmPrompts(repoRoot);
    const role = subCmd === 'architect' || subCmd === 'worker' ? subCmd : undefined;
    if (flags.raw && role) { console.log(prompts[role]); return; }
    console.log(JSON.stringify({ ok: true, repository: repoRoot, ...(role ? { role, prompt: prompts[role] } : prompts) }, null, 2));
    return;
  }

  if (cmd === 'setup' || cmd === 'auto-detect') {
    await runLegacySetupCommand(positional[1] ? path.resolve(positional[1]) : repoRoot, flags);
    return;
  }

  if (cmd === 'menubar' || cmd === 'bar' || cmd === 'tray') {
    const targetDir = positional[1] ? path.resolve(positional[1]) : repoRoot;
    if (process.platform !== 'darwin') throw new Error('The menu-bar view requires macOS. Use kith watch on this platform.');
    const state = await startRadar(targetDir, installedCliPath());
    console.log(state === 'started' ? `Kith Radar opened for ${targetDir}.` : 'Kith Radar is already open; existing workspace kept. Use Switch Workspace in its menu if needed.');
    return;
  }

  if (cmd === 'watch' || cmd === 'monitor') {
    await runWatchCommand({ targetDir: positional[1] ? path.resolve(positional[1]) : repoRoot, flags });
    return;
  }

  if (cmd === 'session' && subCmd === 'clear') {
    const layout = discoverRepository(repoRoot);
    if (!layout.commonGitDir || !fs.existsSync(path.join(layout.coordDir, 'state.db'))) throw new Error('No Kith state in this repository');
    const engine = new KithEngine(layout.checkoutRoot);
    try {
      const target = positional[2];
      const caller = typeof process.env.KITH_AGENT_ID === 'string' ? process.env.KITH_AGENT_ID : undefined;
      const result = clearAutoSession(resolveHomeDir(), engine, {
        repoCommonDir: layout.commonGitDir,
        target,
        conflictsOnly: Boolean(flags.conflicts),
        force: Boolean(flags.force),
        callerAgentId: caller,
      });
      console.log(`Cleared ${result.conflictsCleared} conflict(s)${result.agentId ? `; session ${result.agentId} ${result.reclaimed ? 'released' : 'was not active'}` : ''}.`);
    } finally { engine.close(); }
    return;
  }

  if (cmd === 'hook') {
    handleHookCommand({ subCmd, flags, repoRoot });
    return;
  }

  await runEngineCommand({ cmd, subCmd, positional, flags, passthroughCmd, repoRoot });
}

main().catch((err) => {
  const args = process.argv.slice(2);
  const isPre = args.includes('hook') && args.includes('pre');
  const hookAt = args.indexOf('hook');
  const hookPhase = hookAt >= 0 ? args[hookAt + 1] : undefined;
  const isHookPhase = hookPhase === 'pre' || hookPhase === 'post' || hookPhase === 'pre-commit' || hookPhase === 'stop' || hookPhase === 'session-start';
  const isStrictHook =
    args.includes('--require-session') ||
    Boolean(process.env.KITH_REQUIRE_SESSION) ||
    args.includes('--agent') ||
    Boolean(process.env.KITH_AGENT_ID) ||
    Boolean(process.env.KITH_SESSION_TOKEN);
  const message = err instanceof Error ? err.message : String(err);
  if (isHookPhase && isCoordinationStateError(err)) {
    const warning = `[kith] Could not check coordination state, so this was allowed. ${message} Run \`kith doctor\`. If it reports a stale WAL, run \`kith repair\`.`;
    const clientAt = args.indexOf('--client');
    if (clientAt >= 0 && args[clientAt + 1] === 'cursor' && (hookPhase === 'pre' || hookPhase === 'post')) {
      console.log(JSON.stringify(hookPhase === 'pre'
        ? { permission: 'allow', user_message: warning, agent_message: warning }
        : { additional_context: warning }));
    } else {
      console.error(warning);
    }
    process.exitCode = 0;
    return;
  }
  if (isPre && args.includes('--auto') && !isStrictHook) {
    const cursorIdx = args.indexOf('--client');
    if (cursorIdx >= 0 && args[cursorIdx + 1] === 'cursor') {
      console.log(JSON.stringify({ permission: 'allow', user_message: `[kith] ${message}`, agent_message: `[kith] ${message}` }));
    } else {
      console.error(`[kith] passive hook skipped: ${message}`);
    }
    process.exitCode = 0;
    return;
  }
  console.error(message);
  process.exitCode = isPre ? 2 : 1;
});
