import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { refUpdateResyncRoots } from '../core/bash-guard.js';
import { formatBrief } from '../core/brief.js';
import { KithEngine } from '../core/engine.js';
import { FencingAndAgentManager, SessionOwnershipError } from '../core/fencing.js';
import { resyncStaleIndexEntries } from '../core/gc.js';
import { isIgnoredPath } from '../core/git-ignore.js';
import { LockEngine } from '../core/locks.js';
import { readBrief, readCoordinationState } from '../core/observation.js';
import { discoverChildRepositories, discoverRepository } from '../core/repository.js';
import {
  AutoSessionConflictError,
  autoSessionLeaseMs,
  clearPresenceAndCapability,
  ensureMachineLocalExclude,
  extractHookSessionKey,
  getAutoCapability,
  isScopedSessionKey,
  listRepoPresence,
  listSessionPresence,
  promoteAutoSession,
  recordPresence,
  resolveHomeDir,
  resolveHookStartDir,
  resolvePersistentOwnerPid,
} from './auto-session.js';
import { isCoordinationStateError } from '../core/state-error.js';
import { enforcementMode, HookHandler } from './hook-handler.js';
import { newerGlobalKithVersion, staleRuntimeNotice } from './runtime-pin.js';

/** Model-facing hook text, including notices and warnings. The delta footer has its own smaller cap. */
export const HOOK_MESSAGE_BUDGET = 2000;
export const HOOK_TRUNCATION_HINT = '… truncated; run `kith status`';

/** Cut ordinary text on a line boundary, then point at `kith status`. A first line with no break is sliced. */
function truncateAtLine(message: string, budget: number): string {
  const room = budget - HOOK_TRUNCATION_HINT.length - 1;
  if (room <= 0) return HOOK_TRUNCATION_HINT.slice(0, budget);
  let kept = message.slice(0, room);
  const lineBreak = kept.lastIndexOf('\n');
  if (lineBreak >= 0) kept = kept.slice(0, lineBreak);
  const out = kept.length > 0 ? `${kept}\n${HOOK_TRUNCATION_HINT}` : HOOK_TRUNCATION_HINT;
  return out.length <= budget ? out : out.slice(0, budget);
}

/**
 * Keep whole lines that fit in `budget`, then a one-line pointer to `kith status`.
 * A ready-to-run `kith commit` command is its own line and is never sliced: other text is
 * dropped first. A command longer than the budget is returned whole, because cutting it
 * would make the suggested command wrong.
 */
export function boundHookMessage(message: string, budget = HOOK_MESSAGE_BUDGET): string {
  if (message.length <= budget) return message;
  const commands: string[] = [];
  const prose: string[] = [];
  for (const line of message.split('\n')) {
    const at = line.search(/\bkith commit\b/);
    if (at < 0) {
      prose.push(line);
      continue;
    }
    const command = line.slice(at).trim();
    if (command && !commands.includes(command)) commands.push(command);
    const head = line.slice(0, at).replace(/\s+$/g, '').replace(/\s+run:\s*$/i, '').trimEnd();
    if (head) prose.push(head);
  }
  if (!commands.length) return truncateAtLine(message, budget);

  const commandBlock = commands.join('\n');
  if (commandBlock.length > budget) return commandBlock;

  const assemble = (includeHint: boolean): string | null => {
    const hintPart = includeHint ? `\n${HOOK_TRUNCATION_HINT}` : '';
    const room = budget - commandBlock.length - 1 - hintPart.length;
    if (room < 0) return null;
    const kept: string[] = [];
    let size = 0;
    for (const line of prose) {
      const add = line.length + (kept.length ? 1 : 0);
      if (size + add <= room) {
        kept.push(line);
        size += add;
        continue;
      }
      if (!kept.length && room > 0) kept.push(line.slice(0, room));
      break;
    }
    const head = kept.join('\n');
    const body = head ? `${head}\n${commandBlock}` : commandBlock;
    const out = `${body}${hintPart}`;
    return out.length <= budget ? out : null;
  };
  return assemble(true) ?? assemble(false) ?? commandBlock;
}

function runtimeNotice(): string | null {
  try {
    const globalVersion = newerGlobalKithVersion();
    if (!globalVersion) return null;
    const pid = resolvePersistentOwnerPid();
    return staleRuntimeNotice({
      home: resolveHomeDir(),
      pid,
      pidStart: FencingAndAgentManager.getProcessStartTime(pid),
      globalVersion,
    });
  } catch {
    return null;
  }
}

/** Prepend the once-per-session stale-runtime line, then apply the total cap. */
export function presentHookMessage(message: string): string {
  const notice = runtimeNotice();
  return boundHookMessage([notice, message].filter(Boolean).join('\n'));
}

const HOOK_SUBCOMMANDS = ['pre', 'post', 'pre-commit', 'session-start', 'stop'] as const;

/** `KITH_HOOKS=off` skips every hook for this process and the children that inherit it. */
export function hooksDisabled(env: NodeJS.ProcessEnv = process.env): boolean {
  return typeof env.KITH_HOOKS === 'string' && env.KITH_HOOKS.trim().toLowerCase() === 'off';
}

function allowDespiteStateError(phase: string, flags: Record<string, string | boolean>, err: unknown): void {
  const detail = err instanceof Error ? err.message : String(err);
  const warning = presentHookMessage(
    `[kith] Could not check coordination state, so this was allowed. ${detail} Run \`kith doctor\`. If it reports a stale WAL, run \`kith repair\`.`
  );
  if (flags.client === 'cursor' && (phase === 'pre' || phase === 'post')) {
    console.log(JSON.stringify(phase === 'pre'
      ? { permission: 'allow', user_message: warning, agent_message: warning }
      : { additional_context: warning }));
  } else if (phase === 'pre') {
    console.error(warning);
    console.log(JSON.stringify({ hookSpecificOutput: { hookEventName: 'PreToolUse', additionalContext: warning } }));
  } else {
    console.error(warning);
  }
  process.exitCode = 0;
}

/** True when the caller presented any Kith identity: an agent ID or session token by flag or environment. */
export function hasKithIdentity(flags: Record<string, string | boolean>): boolean {
  return typeof flags.agent === 'string' || typeof flags['session-token'] === 'string'
    || Boolean(process.env.KITH_AGENT_ID) || Boolean(process.env.KITH_SESSION_TOKEN);
}

function blockUncheckedPre(flags: Record<string, string | boolean>, err: unknown): void {
  const detail = err instanceof Error ? err.message : String(err);
  const denyMsg = presentHookMessage(`[kith] Could not check this edit, so it was blocked: ${detail}`);
  if (flags.client === 'cursor') {
    console.log(JSON.stringify({ permission: 'deny', user_message: denyMsg, agent_message: denyMsg }));
  } else {
    console.error(denyMsg);
  }
  process.exitCode = 2;
}

/** Allow without touching shared state, in the output shape the calling client expects. */
export function passThroughHook(phase: string | undefined, client: string | boolean | undefined): void {
  if (client === 'cursor') {
    console.log(JSON.stringify(phase === 'pre' ? { permission: 'allow' } : { additional_context: '' }));
  }
  process.exitCode = 0;
}

export function runHookPhase(params: {
  engine: KithEngine;
  subCmd: string;
  flags: Record<string, string | boolean>;
  stdinPayload: Record<string, any> | undefined;
  agentId: string;
  promotedNotice?: string;
}): void {
  const { engine, subCmd, flags, stdinPayload, agentId, promotedNotice } = params;
  let adoptionNotice: string | undefined;
  if (subCmd === 'pre' || subCmd === 'post' || subCmd === 'pre-commit') {
    const before = engine.worktrees.registrationFor(agentId);
    try { engine.worktrees.syncRegistration(agentId); } catch { /* A joined session records provenance; a missing one is enforced below. */ }
    const cwd = typeof stdinPayload?.cwd === 'string' && path.isAbsolute(stdinPayload.cwd) && fs.existsSync(stdinPayload.cwd)
      ? stdinPayload.cwd
      : process.cwd();
    const noticeFor = (source: string, worktreePath: string, branch: string | null) => {
      const where = branch ? `${worktreePath} (${branch})` : `${worktreePath} (detached HEAD)`;
      return `[kith] Adopted the existing ${source} worktree ${where}. Claims, kith commit and integration use it. Kith will not delete it.`;
    };
    try {
      const adopted = engine.worktrees.adoptIfUnambiguous({ agentId, cwd });
      if (adopted && !adopted.alreadyRegistered) adoptionNotice = noticeFor(adopted.source, adopted.worktreePath, adopted.branch);
    } catch { /* Ambiguous hook context is not an adoption. */ }
    if (!adoptionNotice && !before) {
      const after = engine.worktrees.registrationFor(agentId);
      if (after?.provenance === 'adopted') adoptionNotice = noticeFor(after.source, after.worktreePath, after.branch);
    }
  }
  const handler = new HookHandler(engine, enforcementMode(flags.enforcement));
  const toolName = String(flags.tool ?? stdinPayload?.tool_name ?? 'Edit');
  const filePath =
    typeof flags.file === 'string'
      ? flags.file
      : stdinPayload?.tool_input?.file_path ??
        stdinPayload?.tool_input?.notebook_path ??
        stdinPayload?.tool_input?.target_file ??
        stdinPayload?.tool_input?.path;
  const command =
    typeof flags.cmd === 'string'
      ? flags.cmd
      : stdinPayload?.tool_input?.command;
  const toolUseId = typeof stdinPayload?.tool_use_id === 'string' && stdinPayload.tool_use_id.trim()
    ? stdinPayload.tool_use_id.trim()
    : undefined;

  if (subCmd === 'pre') {
    const res = handler.handlePreToolUse({ agentId, toolName, filePath, command, toolUseId });
    const msg = presentHookMessage([res.message, res.allowed ? adoptionNotice : undefined, res.allowed ? promotedNotice : undefined].filter(Boolean).join('\n'));
    if (flags.client === 'cursor') {
      console.log(JSON.stringify({ permission: res.allowed ? 'allow' : 'deny', ...(msg ? { user_message: msg, agent_message: msg } : {}) }));
    } else if (!res.allowed) {
      console.error(msg);
    } else if (msg) {
      console.log(JSON.stringify({ hookSpecificOutput: { hookEventName: 'PreToolUse', additionalContext: msg } }));
    }
    process.exitCode = res.exitCode;
    return;
  }

  if (subCmd === 'post') {
    let settledWarnings: string[] = [];
    let settledReverted = false;
    if (command && /\bupdate-ref\b/.test(command)) {
      const agent = engine.fencing.getAgent(agentId);
      const startDir = agent?.worktree_path ?? engine.coordDb.repoRoot;
      // Revert an unsafe deferred update-ref before resyncing the index to the restored HEAD.
      const settled = engine.bashGuard.settleDeferredRefUpdate({ agentId, command });
      settledWarnings = settled.warnings;
      settledReverted = settled.reverted;
      for (const root of refUpdateResyncRoots(command, startDir)) resyncStaleIndexEntries(root);
    }
    const res = handler.handlePostToolUse({ agentId, toolName, filePath, command, toolUseId });
    const allowed = res.allowed && !settledReverted;
    const exitCode = settledReverted ? 2 : res.exitCode;
    const msg = presentHookMessage([adoptionNotice, promotedNotice, ...settledWarnings, ...res.warnings, res.deltaFooter].filter(Boolean).join('\n'));
    if (flags.client === 'cursor') {
      console.log(JSON.stringify({ additional_context: msg }));
      process.exitCode = exitCode;
      return;
    }
    if (msg) {
      if (!allowed) {
        console.error(msg);
      } else {
        console.log(JSON.stringify({
          systemMessage: msg,
          hookSpecificOutput: { hookEventName: 'PostToolUse', additionalContext: msg },
        }));
      }
    }
    process.exitCode = exitCode;
    return;
  }

  if (subCmd === 'pre-commit') {
    const res = handler.handleGitPreCommit(agentId, process.cwd());
    if (res.violations.length) {
      console.error(
        `[KITH GIT PRE-COMMIT ${res.allowed ? 'WARNING' : 'GUARD'}] Files claimed by sibling agents:\n` +
          res.violations.map((v) => `  - ${v}`).join('\n')
      );
    }
    process.exitCode = res.exitCode;
    return;
  }

  if (subCmd === 'stop') {
    const agent = engine.fencing.getAgent(agentId);
    const hasActiveTask = engine.intents.listTasks().some(t => t.status === 'active' && t.owner_agent_id === agentId);
    const dir = agent?.worktree_path ?? engine.coordDb.repoRoot;
    let dirty = false;
    if (hasActiveTask) {
      try {
        dirty = execFileSync('git', ['status', '--porcelain'], {
          cwd: dir,
          encoding: 'utf8',
          stdio: ['ignore', 'pipe', 'pipe'],
        }).trim().length > 0;
      } catch { /* Non-git or unavailable checkout. */ }
    }
    if (dirty && hasActiveTask) {
      try {
        engine.handoffs.write({
          agentId,
          kind: 'progress',
          summary: 'Session stopped with uncommitted changes.',
        });
      } catch { /* No active task or handoff unnecessary. */ }
    }
    engine.fencing.abandonAgentSession(agentId);
    process.exitCode = 0;
  }
}

function handleSessionStartHook(flags: Record<string, string | boolean>): void {
  let payload: Record<string, any> | undefined;
  try {
    payload = HookHandler.readJsonStdinSync() as Record<string, any> | undefined;
  } catch { /* ignore invalid or empty stdin */ }
  const startDir = resolveHookStartDir(flags.repo, payload, process.cwd());
  if (startDir === path.parse(startDir).root) {
    if (flags.client === 'cursor') console.log(JSON.stringify({ additional_context: '' }));
    return;
  }
  try {
    const layout = discoverRepository(startDir);
    const home = resolveHomeDir();
    const sessionKey = extractHookSessionKey(flags.client, payload);
    const clientName = typeof flags.client === 'string' ? flags.client : 'claude';
    const ownerPid = resolvePersistentOwnerPid();

    if (!layout.commonGitDir) {
      const childLayouts = discoverChildRepositories(startDir);
      const childTexts: string[] = [];
      for (const child of childLayouts) {
        const hasState = fs.existsSync(path.join(child.coordDir, 'state.db'));
        const peers = child.commonGitDir ? listRepoPresence(home, child.commonGitDir) : [];
        if (!hasState && peers.length === 0) continue;
        const brief = readBrief(child.checkoutRoot);
        const formatted = formatBrief(brief, { quiet: true });
        if (formatted) childTexts.push(formatted);
      }
      const text = childTexts.length ? presentHookMessage(childTexts.join('\n\n')) : '';
      if (flags.client === 'cursor') console.log(JSON.stringify({ additional_context: text }));
      else if (text) console.log(text);
      return;
    }

    const peers = layout.commonGitDir && sessionKey
      ? recordPresence(home, {
        sessionKey,
        repoCommonDir: layout.commonGitDir,
        checkoutRoot: layout.checkoutRoot,
        client: clientName,
        pid: ownerPid,
      })
      : (layout.commonGitDir ? listRepoPresence(home, layout.commonGitDir) : []);

    const hasState = fs.existsSync(path.join(layout.coordDir, 'state.db'));
    let text = '';
    if (hasState) {
      const brief = readBrief(layout.checkoutRoot);
      text = formatBrief(brief, { quiet: true });
    }
    const otherPeers = sessionKey ? peers.filter(p => p.sessionKey !== sessionKey) : peers;
    if (!text && otherPeers.length > 0) {
      const recentFiles = [...new Set(otherPeers.flatMap(p => p.touchedFiles))].slice(0, 5);
      text = `[kith] ${peers.length} active sessions in ${path.basename(layout.checkoutRoot)}${recentFiles.length ? ` (editing: ${recentFiles.join(', ')})` : ''}. Shared file locks & interface checks will engage automatically on edits; call kith_work to isolate in a worktree.`;
    }
    if (!text) {
      if (flags.client === 'cursor') console.log(JSON.stringify({ additional_context: '' }));
      return;
    }
    const bounded = presentHookMessage(text);
    if (flags.client === 'cursor') console.log(JSON.stringify({ additional_context: bounded }));
    else console.log(bounded);
  } catch {
    if (flags.client === 'cursor') console.log(JSON.stringify({ additional_context: '' }));
  }
}

function handleAutoHook(subCmd: string, flags: Record<string, string | boolean>): void {
  if (!flags.auto || !['pre', 'post', 'stop'].includes(subCmd)) {
    passThroughHook(subCmd, flags.client);
    return;
  }
  let stdinPayload: Record<string, any> | undefined;
  try {
    stdinPayload = HookHandler.readJsonStdinSync() as Record<string, any> | undefined;
  } catch {
    passThroughHook(subCmd, flags.client);
    return;
  }
  const sessionKey = extractHookSessionKey(flags.client, stdinPayload);
  if (!sessionKey) {
    passThroughHook(subCmd, flags.client);
    return;
  }
  const startDir = resolveHookStartDir(flags.repo, stdinPayload, process.cwd());
  const layout = startDir === path.parse(startDir).root ? null : discoverRepository(startDir);
  const home = resolveHomeDir();
  const clientName = typeof flags.client === 'string' ? flags.client : 'auto';
  const ownerPid = resolvePersistentOwnerPid();

  if (subCmd === 'stop') {
    // In Claude Code and Cursor, `Stop` fires at the end of each assistant turn while the client
    // process remains open. Keep presence and session capabilities alive while the process lives,
    // and only release ad-hoc per-turn file locks when the session owns no active Kith task.
    const targets = new Map<string, { repoCommonDir: string; checkoutRoot: string }>();
    if (layout?.commonGitDir) {
      targets.set(layout.commonGitDir, { repoCommonDir: layout.commonGitDir, checkoutRoot: layout.checkoutRoot });
    }
    for (const p of listSessionPresence(home, sessionKey)) {
      if (!targets.has(p.repoCommonDir) && fs.existsSync(p.checkoutRoot)) {
        targets.set(p.repoCommonDir, { repoCommonDir: p.repoCommonDir, checkoutRoot: p.checkoutRoot });
      }
    }
    const scoped = isScopedSessionKey(sessionKey);
    for (const target of targets.values()) {
      const targetLayout = discoverRepository(target.checkoutRoot);
      const cap = getAutoCapability(home, target.repoCommonDir, sessionKey);
      let hasActiveTask = false;
      if (cap && fs.existsSync(path.join(targetLayout.coordDir, 'state.db'))) {
        const autoEngine = new KithEngine(targetLayout.checkoutRoot);
        try {
          try {
            autoEngine.fencing.resumeSession(cap.agentId, cap.sessionToken);
            hasActiveTask = autoEngine.intents
              .listTasks()
              .some((t) => t.status === 'active' && t.owner_agent_id === cap.agentId);
            if (scoped && !hasActiveTask) {
              // Ephemeral scoped subagents finish when their stop hook fires: release claims immediately.
              autoEngine.fencing.abandonAgentSession(cap.agentId);
            } else {
              autoEngine.fencing.heartbeat(cap.agentId, autoSessionLeaseMs(sessionKey));
              if (!hasActiveTask) {
                autoEngine.locks.releaseLocks({ agentId: cap.agentId });
              }
            }
          } catch {
            // Ignore if session was not promoted or already cleared.
          }
        } finally {
          autoEngine.close();
        }
      }
      if (scoped && !hasActiveTask) {
        clearPresenceAndCapability(home, sessionKey, target.repoCommonDir);
      } else {
        recordPresence(home, {
          sessionKey,
          repoCommonDir: target.repoCommonDir,
          checkoutRoot: target.checkoutRoot,
          client: clientName,
          pid: ownerPid,
          clearTouchedFiles: true,
        });
      }
    }
    passThroughHook('stop', flags.client);
    return;
  }

  if (!layout?.commonGitDir) {
    passThroughHook(subCmd, flags.client);
    return;
  }

  const toolName = String(flags.tool ?? stdinPayload?.tool_name ?? 'Edit');
  const rawFile =
    typeof flags.file === 'string'
      ? flags.file
      : stdinPayload?.tool_input?.file_path ??
        stdinPayload?.tool_input?.notebook_path ??
        stdinPayload?.tool_input?.target_file ??
        stdinPayload?.tool_input?.path;
  const isEditTool = Boolean(rawFile && /(edit|write|replace|delete)/i.test(toolName));
  let relFile: string | undefined;
  let outsideRepo = false;
  if (isEditTool && rawFile) {
    try {
      relFile = LockEngine.normalizeFile(layout.checkoutRoot, rawFile);
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      // An absolute path outside this repository (e.g. a scratch script in /tmp) cannot
      // collide with a claim in this repo. Leave symlink/escape checks inside the repo intact.
      if (path.isAbsolute(rawFile) && /outside repository/i.test(msg)) {
        outsideRepo = true;
      }
    }
  }
  if (outsideRepo) {
    passThroughHook(subCmd, flags.client);
    return;
  }
  const presenceFile = subCmd === 'pre' && relFile && !isIgnoredPath(layout.checkoutRoot, relFile) ? relFile : undefined;
  const peers = recordPresence(home, {
    sessionKey,
    repoCommonDir: layout.commonGitDir,
    checkoutRoot: layout.checkoutRoot,
    client: clientName,
    pid: ownerPid,
    filePath: presenceFile,
  });
  const stateExists = fs.existsSync(path.join(layout.coordDir, 'state.db'));
  if (!stateExists && peers.length < 2) {
    passThroughHook(subCmd, flags.client);
    return;
  }

  ensureMachineLocalExclude(layout);
  let autoEngine: KithEngine | undefined;
  try {
    autoEngine = new KithEngine(layout.checkoutRoot);
    let promoted: { agentId: string; sessionToken: string; newlyJoined: boolean };
    try {
      promoted = promoteAutoSession(home, autoEngine, {
        repoCommonDir: layout.commonGitDir,
        sessionKey,
        client: clientName,
        pid: ownerPid,
        peers,
        pendingFile: presenceFile,
      });
    } catch (err) {
      if (!(err instanceof AutoSessionConflictError)) throw err;
      if (subCmd === 'pre' && isEditTool && relFile && !isIgnoredPath(layout.checkoutRoot, relFile)) {
        const now = Date.now();
        const requested = LockEngine.literalScope(relFile);
        const locks = autoEngine.coordDb.db.prepare(
          `SELECT l.pattern, l.owner_agent_id, a.pid, a.pid_start_time FROM locks l
           JOIN agents a ON a.id = l.owner_agent_id
           WHERE l.expires_at > ? AND a.status = 'active' AND a.lease_expires_at > ?`
        ).all(now, now) as Array<{ pattern: string; owner_agent_id: string; pid: number; pid_start_time: string }>;
        const conflict = locks.find((l) =>
          FencingAndAgentManager.isProcessAlive(l.pid, l.pid_start_time) &&
          LockEngine.patternsOverlap(requested, l.pattern)
        );
        if (conflict) {
          const denyMsg = presentHookMessage(`[KITH LOCK GUARD] Write to '${relFile}' conflicts with a claim by '${conflict.owner_agent_id}' (${conflict.pattern}).`);
          if (flags.client === 'cursor') {
            console.log(JSON.stringify({ permission: 'deny', user_message: denyMsg, agent_message: denyMsg }));
          } else {
            console.error(denyMsg);
          }
          process.exitCode = 2;
          return;
        }
      }
      const hint = presentHookMessage(`[kith] ${err.message}. Clear with: kith session clear ${sessionKey}`);
      if (flags.client === 'cursor') {
        console.log(JSON.stringify(subCmd === 'pre' ? { permission: 'allow', user_message: hint, agent_message: hint } : { additional_context: hint }));
      } else {
        console.log(JSON.stringify({ hookSpecificOutput: { hookEventName: subCmd === 'pre' ? 'PreToolUse' : 'PostToolUse', additionalContext: hint } }));
      }
      process.exitCode = 0;
      return;
    }
    runHookPhase({
      engine: autoEngine,
      subCmd,
      flags,
      stdinPayload,
      agentId: promoted.agentId,
      promotedNotice: promoted.newlyJoined
        ? `[kith] ${Math.max(peers.length, 2)} sessions active in ${path.basename(layout.checkoutRoot)}; auto-enforcing file locks and contract alerts.`
        : undefined,
    });
  } catch (err) {
    // A conflict the check actually found still blocks. Kith's own database, schema,
    // fencing, or WAL failure must not block the edit; the user is told to run doctor.
    if (isCoordinationStateError(err)) {
      allowDespiteStateError(subCmd, flags, err);
      return;
    }
    if (subCmd === 'pre') {
      blockUncheckedPre(flags, err);
      return;
    }
    throw err;
  } finally {
    autoEngine?.close();
  }
}

/**
 * Advisory only: an unidentified committer (headless agent shell, plain terminal) gets a stderr
 * note when staged files overlap claims held by live Kith agents. It never blocks: without a
 * session identity Kith cannot prove the committer is an agent, and blocking human commits
 * would be wrong. Real enforcement needs a joined session or `kith run`.
 */
function advisoryPreCommit(repoRoot: string): void {
  try {
    const layout = discoverRepository(repoRoot);
    if (!layout.commonGitDir || !fs.existsSync(path.join(layout.coordDir, 'state.db'))) return;
    const staged = execFileSync('git', ['diff', '--cached', '--name-only', '-z'], {
      cwd: layout.checkoutRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'],
    }).split('\0').filter(Boolean);
    if (!staged.length) return;
    const state = readCoordinationState(layout.checkoutRoot, { coordinationOnly: true });
    if (state.state !== 'ready') return;
    const locks = state.locks as Array<{ owner_agent_id: string; pattern: string }>;
    if (!locks.length) return;
    const hits: string[] = [];
    let truncated = false;
    for (const file of staged) {
      const scope = LockEngine.literalScope(file);
      const hit = locks.find(lock => LockEngine.patternsOverlap(scope, lock.pattern));
      if (hit) {
        if (hits.length >= 5) {
          truncated = true;
          break;
        }
        hits.push(`${file} (${hit.owner_agent_id}: ${hit.pattern})`);
      }
    }
    if (hits.length) {
      console.error(
        `[kith] advisory: staged file(s) overlap claims held by other agents:\n` +
        hits.map(h => `  - ${h}`).join('\n') +
        `\nCommit proceeds unblocked; coordinate through kith status / kith brief if this was an agent.` +
        (truncated ? ' (list truncated)' : '')
      );
    }
  } catch { /* Advisory must never break a commit. */ }
}

export function handleHookCommand(params: {
  subCmd: string | undefined;
  flags: Record<string, string | boolean>;
  repoRoot: string;
}): void {
  const { subCmd, flags, repoRoot } = params;
  if (!subCmd || !(HOOK_SUBCOMMANDS as readonly string[]).includes(subCmd)) {
    throw new Error(`Expected kith hook ${HOOK_SUBCOMMANDS.join('|')}`);
  }
  if (hooksDisabled()) {
    passThroughHook(subCmd, flags.client);
    return;
  }
  if (subCmd === 'session-start') {
    handleSessionStartHook(flags);
    return;
  }
  // Hooks govern sessions that joined; they remain silent to unrelated callers unless --require-session or --auto applies.
  if (!flags['require-session'] && !process.env.KITH_REQUIRE_SESSION && !hasKithIdentity(flags)) {
    if (subCmd === 'pre-commit' && enforcementMode(flags.enforcement) !== 'off') advisoryPreCommit(repoRoot);
    try {
      handleAutoHook(subCmd, flags);
    } catch (err) {
      if (isCoordinationStateError(err)) {
        allowDespiteStateError(subCmd, flags, err);
        return;
      }
      throw err;
    }
    return;
  }

  let engine: KithEngine;
  try {
    engine = new KithEngine(repoRoot);
  } catch (err) {
    if (isCoordinationStateError(err)) {
      allowDespiteStateError(subCmd, flags, err);
      return;
    }
    throw err;
  }
  try {
    const agentId = String(flags.agent ?? process.env.KITH_AGENT_ID ?? `cli-${process.pid}`);
    const sessionToken = typeof flags['session-token'] === 'string' ? flags['session-token']
      : (!process.env.KITH_AGENT_ID || process.env.KITH_AGENT_ID === agentId) ? process.env.KITH_SESSION_TOKEN : undefined;
    const stdinPayload = HookHandler.readJsonStdinSync() as Record<string, any> | undefined;
    const hookAgentId = HookHandler.resolveAgentId(
      stdinPayload,
      typeof flags.agent === 'string' ? flags.agent : undefined
    );
    if (!sessionToken) throw new SessionOwnershipError(hookAgentId);
    engine.fencing.resumeSession(hookAgentId, sessionToken);
    runHookPhase({ engine, subCmd, flags, stdinPayload, agentId: hookAgentId });
  } catch (err) {
    if (isCoordinationStateError(err)) {
      allowDespiteStateError(subCmd, flags, err);
      return;
    }
    throw err;
  } finally {
    engine.close();
  }
}
