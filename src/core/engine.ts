import { execFileSync } from 'node:child_process';
import { discoverRepository, physicalPath, isWithin } from './repository.js';
import { waitForClaim } from './claim-wait.js';
import { KITH_PROTOCOL_VERSION } from '../version.js';
import { isIgnoredPath } from './git-ignore.js';
import { observeWorkspaces, previewIntegration } from './workspace-observation.js';
import fs from 'node:fs';
import path from 'node:path';
import { AstAnalyzer, ExtractedSymbol } from './ast-analyzer.js';
import { BashMerkleGuard } from './bash-guard.js';
import { ResourceBroker } from './broker.js';
import { CoordDatabase, CoordEvent } from './db.js';
import {
  BlastRadiusAlert,
  DependencyAndContractEngine,
  FileModificationReport,
} from './dep-graph.js';
import { FencingAndAgentManager } from './fencing.js';
import { IntentAndTaskEngine } from './intents.js';
import { HandoffEngine, handoffBlock } from './handoffs.js';
import { buildBrief, type Brief } from './brief.js';
import { commitScopedFiles, type CommitParams, type CommitResult } from './commit.js';
import { ADOPT_MAIN_MODE_NOTE, MAIN_MODE_NOTE, parseWorkflowMode, workflowModeFrom, type WorkflowMode } from './mode.js';
import { LockEngine } from './locks.js';
import { SpeculativeMergeTrain, runVerificationCommand } from './merge-train.js';
import { ConflictRecord, ShadowGitEngine } from './shadow-git.js';
import {
  buildSwarmPrompts,
  inspectWorkspaceContracts,
  LinkedWorkspaceContract,
  SwarmPrompts,
  verifyCrossRepoImportsForFile,
  WorkspaceContractReport,
} from './workspace-contracts.js';
import { CoWWorktreeManager } from './worktree-cow.js';
import { isKithOwnedWorktree, type WorktreeBinding } from './worktree-adopt.js';
import { recoverAbandonedRefGuards } from './shared-ref-update.js';
import { sweepStaleKithTempDirsOnce } from './temp-dirs.js';

export interface AgentUnreadDelta {
  events: CoordEvent[];
  activeConflicts: ConflictRecord[];
  formattedFooter: string;
}

export interface PostFileEditHookResult {
  filePath: string;
  contractReport: FileModificationReport;
  dirtyMergeConflicts: ConflictRecord[];
  warnings: string[];
}

export class KithEngine {
  private activeClaimWaits = 0;
  public readonly coordDb: CoordDatabase;
  public readonly fencing: FencingAndAgentManager;
  public readonly locks: LockEngine;
  public readonly intents: IntentAndTaskEngine;
  public readonly depGraph: DependencyAndContractEngine;
  public readonly shadowGit: ShadowGitEngine;
  public readonly worktrees: CoWWorktreeManager;
  public readonly mergeTrain: SpeculativeMergeTrain;
  public readonly bashGuard: BashMerkleGuard;
  public readonly broker: ResourceBroker;
  public readonly handoffs: HandoffEngine;

  constructor(repoRoot = process.cwd(), customDbPath?: string) {
    sweepStaleKithTempDirsOnce();
    this.coordDb = new CoordDatabase(repoRoot, customDbPath);
    this.fencing = new FencingAndAgentManager(this.coordDb);
    this.locks = new LockEngine(this.coordDb, this.fencing);
    this.intents = new IntentAndTaskEngine(this.coordDb, this.fencing, this.locks);
    this.depGraph = new DependencyAndContractEngine(this.coordDb, this.locks, this.fencing);
    this.shadowGit = new ShadowGitEngine(this.coordDb, this.fencing);
    this.worktrees = new CoWWorktreeManager(this.coordDb, this.fencing);
    this.mergeTrain = new SpeculativeMergeTrain(this.coordDb, this.fencing);
    this.bashGuard = new BashMerkleGuard(
      this.coordDb,
      this.fencing,
      this.locks,
      this.depGraph,
      this.shadowGit
    );
    this.broker = new ResourceBroker(this.coordDb, this.fencing);
    this.handoffs = new HandoffEngine(this.coordDb, this.fencing);
    try {
      if (this.fencing.hasIgnoredCleanupTargets()) this.fencing.purgeIgnoredClaims(true);
    } catch { /* Housekeeping must never fail engine startup. */ }
    try { recoverAbandonedRefGuards(this.coordDb.coordDir); } catch { /* A missing git ref is retried by doctor and gc. */ }
  }

  /** The repository's workflow mode. Shared by every agent and worktree; `worktrees` unless someone chose `main`. */
  public workflowMode(): WorkflowMode {
    const row = this.coordDb.db.prepare("SELECT value FROM meta WHERE key='workflow_mode'").get() as { value: string } | undefined;
    return workflowModeFrom(row?.value);
  }

  /** True when `workflow_mode` was explicitly written to `meta` rather than falling back to the default. */
  public workflowModeConfigured(): boolean {
    const row = this.coordDb.db.prepare("SELECT value FROM meta WHERE key='workflow_mode'").get() as { value: string } | undefined;
    return row?.value === 'main' || row?.value === 'worktrees';
  }

  public setWorkflowMode(mode: WorkflowMode): WorkflowMode {
    const next = parseWorkflowMode(mode);
    this.coordDb.withTransaction(() => {
      this.coordDb.db.prepare("INSERT INTO meta (key, value) VALUES ('workflow_mode', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value").run(next);
      this.coordDb.logEvent(null, 'workflow_mode_changed', { mode: next });
    });
    return next;
  }

  public commit(params: CommitParams): CommitResult {
    const result = commitScopedFiles(this, params);
    if (result.ok) {
      try { this.shadowGit.pruneFalseConflicts(); } catch { /* Hygiene must not fail a commit that already landed. */ }
    }
    return result;
  }

  /** Read-only situational summary from live state: who is active on what, open handoffs, conflicts, claims that overlap a scope. */
  public brief(options: { scopeGlobs?: string[] } = {}): Brief {
    return buildBrief({
      repository: this.coordDb.repoRoot, mode: this.workflowMode(), observedAt: Date.now(), available: true,
      agents: this.fencing.listAgents(true), tasks: this.intents.listTasks().map(task => ({ ...task, updated_at: task.updated_at })), locks: this.locks.listLocks(),
      conflicts: this.shadowGit.listConflicts(), handoffs: this.handoffs.recent(30 * 24 * 3600 * 1000),
    }, {
      scopeGlobs: options.scopeGlobs?.map(glob => { try { return LockEngine.normalizePattern(this.coordDb.repoRoot, glob); } catch { return glob; } }),
    });
  }

  /**
   * Executes the complete PostToolUse pipeline whenever an agent writes or edits a file:
   * 1. Extracts AST exports/imports and updates the Contract Blackboard & Import Graph
   * 2. Computes transitive breaking-change blast radius across downstream dependent files
   * 3. Updates the agent's shadow Git index (`GIT_INDEX_FILE`) and runs `git merge-tree` against sibling dirty trees
   */
  public processPostFileEdit(params: {
    agentId: string;
    filePath: string;
    content?: string;
    worktreeDir?: string;
  }): PostFileEditHookResult {
    this.fencing.heartbeat(params.agentId);
    const targetRoot = params.worktreeDir ?? this.fencing.getAgent(params.agentId)?.worktree_path ?? this.coordDb.repoRoot;
    const file = LockEngine.normalizeFile(targetRoot, params.filePath);
    const access = this.locks.checkFileWriteAccess({ agentId: params.agentId, filePath: file });
    if (!access.allowed) throw new Error(access.reason);
    if (isIgnoredPath(targetRoot, file)) {
      return {
        filePath: file,
        contractReport: { filePath: file, upsertedContracts: [], removedSymbols: [], breakingChanges: [], transitiveDependents: [] },
        dirtyMergeConflicts: [],
        warnings: [],
      };
    }
    const content = params.content ?? (fs.existsSync(path.join(targetRoot, file)) ? fs.readFileSync(path.join(targetRoot, file), 'utf8') : '');

    const contractReport = this.depGraph.recordFileModification(
      params.agentId,
      file,
      content
    );

    const mergeProbe = this.shadowGit.probeAllActiveConflicts(
      params.agentId,
      [{ filePath: file, content }],
      targetRoot
    );

    const warnings: string[] = [];
    // Advisory only: matching names do not establish equivalent behavior.
    const existingSymbols = this.coordDb.db.prepare(`
      SELECT peer.symbol_name, peer.kind, peer.file_path
      FROM contracts AS edited JOIN contracts AS peer
        ON peer.symbol_name = edited.symbol_name COLLATE BINARY AND peer.kind = edited.kind
      WHERE edited.file_path = ? AND peer.file_path != edited.file_path
      ORDER BY peer.symbol_name, peer.file_path
    `).all(file) as Array<{ symbol_name: string; kind: string; file_path: string }>;
    for (const symbol of existingSymbols) {
      warnings.push(`[EXISTING SYMBOL] '${symbol.symbol_name}' (${symbol.kind}) is also recorded in '${symbol.file_path}'. Consider reuse if it serves the same purpose.`);
    }

    for (const brk of contractReport.breakingChanges) {
      const targetWho = brk.affectedAgentId
        ? ` (actively locked by agent '${brk.affectedAgentId}')`
        : '';
      warnings.push(
        `[BLAST RADIUS ALERT] Breaking signature change on '${brk.symbolName}' in '${brk.modifiedFile}' impacts downstream consumer '${brk.affectedDownstreamFile}' (${brk.hopDistance} hop(s) away)${targetWho}.`
      );
    }

    for (const conf of mergeProbe.conflicts) {
      const peer = conf.agent_a === params.agentId ? conf.agent_b : conf.agent_a;
      warnings.push(
        `[LIVE DIRTY-TREE CONFLICT] Uncommitted changes in '${conf.file_path}' conflict with active agent '${peer}' (${conf.severity}: ${conf.details.reason}).`
      );
    }

    const crossRepoWarnings = verifyCrossRepoImportsForFile({
      repoRoot: this.coordDb.repoRoot,
      worktreeDir: targetRoot,
      filePath: file,
      content,
    });
    warnings.push(...crossRepoWarnings);

    return {
      filePath: file,
      contractReport,
      dirtyMergeConflicts: mergeProbe.conflicts,
      warnings,
    };
  }

  /**
   * Consumes unread coordination events and active conflicts for `agentId` since its last tool call
   * and formats a concise context-delta footer to append to MCP/CLI responses.
   */
  public consumeAgentDelta(agentId: string): AgentUnreadDelta {
    this.fencing.assertSession(agentId);
    const agent = this.fencing.getAgent(agentId);
    const sinceId = agent?.last_seen_event_id ?? 0;
    const page = this.coordDb.getEventsSince(sinceId, 50);
    const allNewEvents = page.filter((e) => e.agent_id !== agentId);

    const deliveredId = page.at(-1)?.id ?? sinceId;
    if (agent && deliveredId > sinceId) {
      this.coordDb.withTransaction(() => {
        this.fencing.assertSession(agentId);
        this.coordDb.db.prepare(`UPDATE agents SET last_seen_event_id = ? WHERE id = ?`).run(deliveredId, agentId);
      });
    }

    const activeConflicts = this.shadowGit
      .listConflicts()
      .filter(
        (c) =>
          c.agent_a === agentId || c.agent_b === agentId
      );

    const lines: string[] = [];
    for (const ev of allNewEvents) {
      if (
        ev.event_type === 'contracts_updated' ||
        ev.event_type === 'contract_published' ||
        ev.event_type === 'contract_breaking_change' ||
        ev.event_type === 'handoff_written' ||
        ev.event_type === 'intent_declared'
      ) {
        lines.push(`• [${ev.event_type}] by ${ev.agent_id ?? 'system'}: ${JSON.stringify(ev.payload)}`);
      }
    }

    // Conflicts matter to this agent only on files it edited (it probed them) or holds a lock on.
    // Everything else is a count. Only what changed since its last call is printed.
    const held = (this.coordDb.db.prepare(`SELECT pattern FROM locks WHERE owner_agent_id = ?`).all(agentId) as Array<{ pattern: string }>)
      .map((l) => l.pattern.replace(/^file:/, ''));
    const mine = activeConflicts.filter((c) =>
      c.agent_a === agentId || held.some((p) => c.file_path === p || LockEngine.patternsOverlap(p, c.file_path)));
    const keyOf = (c: ConflictRecord) => `${c.file_path}\0${c.agent_a === agentId ? c.agent_b : c.agent_a}`;
    const seenFile = path.join(this.coordDb.coordDir, 'delta-seen', `${agentId.replace(/[^a-zA-Z0-9_-]/g, '_')}.json`);
    let seen: { keys: string[]; others: number } = { keys: [], others: 0 };
    try { seen = JSON.parse(fs.readFileSync(seenFile, 'utf8')); } catch { /* First delta for this agent. */ }
    const seenKeys = new Set(seen.keys);
    const fresh = mine.filter((c) => !seenKeys.has(keyOf(c)));
    const others = activeConflicts.length - mine.length;
    for (const c of fresh) {
      lines.push(`• [ACTIVE CONFLICT] ${c.file_path} with agent '${keyOf(c).split('\0')[1]}' (${c.severity}: ${c.details.reason})`);
    }
    if (others !== seen.others && (others > 0 || seen.others > 0)) {
      lines.push(`• [CONFLICTS ON OTHER FILES] ${others} (not files you edited or hold)`);
    }
    try {
      const keys = mine.map(keyOf).sort();
      if (fresh.length || others !== seen.others || keys.length !== seen.keys.length) {
        fs.mkdirSync(path.dirname(seenFile), { recursive: true });
        fs.writeFileSync(seenFile, JSON.stringify({ keys, others }));
      }
    } catch { /* Dedup state is best effort. */ }

    const CAP = 1500;
    const kept: string[] = [];
    let size = 0;
    for (const line of lines) {
      if (size + line.length > CAP - 120) break;
      kept.push(line);
      size += line.length + 1;
    }
    if (kept.length < lines.length) kept.push(`• … ${lines.length - kept.length} more; run \`kith status\``);
    else if (fresh.length || others > 0) kept.push('• Details: `kith status`');

    const formattedFooter =
      lines.length > 0
        ? `\n\n--- KITH LIVE SIBLING DELTA ---\n${kept.join('\n')}`
        : '';

    return {
      events: allNewEvents,
      activeConflicts,
      formattedFooter,
    };
  }

  public getStatus() {
    const agents = this.fencing.listAgents(true);
    const workspaceContracts = inspectWorkspaceContracts(this.coordDb.repoRoot);
    return {
      protocolVersion: KITH_PROTOCOL_VERSION,
      repository: { root: this.coordDb.repoRoot, commonGitDir: this.coordDb.commonGitDir, coordDir: this.coordDb.coordDir },
      runtime: { node: process.version }, fencingEpoch: this.coordDb.currentFencingEpoch(),
      agents, locks: this.locks.listLocks(), tasks: this.intents.listTasks(),
      conflicts: this.shadowGit.listConflicts(), contracts: this.depGraph.listContracts(),
      linkedContracts: workspaceContracts.linkedContracts,
      crossRepoWarnings: workspaceContracts.warnings,
      crossRepoComplete: workspaceContracts.complete,
      resources: this.broker.listResources(),
      workflowMode: this.workflowMode(),
      workflowModeConfigured: this.workflowModeConfigured(),
      mergeQueue: this.mergeTrain.listQueue(), quarantined: this.bashGuard.listQuarantined(),
      handoffs: handoffBlock(this.handoffs.unresolved(10), { summaryMax: 300, filesMax: 5 }),
      mutexWaiters: this.coordDb.db.prepare('SELECT ticket,mutex_name,owner_agent_id,session_epoch,expires_at FROM mutex_waiters ORDER BY ticket').all(),
      commandGuards: this.coordDb.db.prepare('SELECT mutex_name,owner_agent_id,worker_pid,supervisor_pid FROM mutex_runs ORDER BY mutex_name').all(),
      workspaces: observeWorkspaces(this.coordDb.repoRoot, agents),
      worktreeRegistrations: this.worktrees.listRegistrations(),
    };
  }

  public previewIntegration(agentId: string) {
    this.fencing.assertSession(agentId);
    return previewIntegration(this.coordDb.repoRoot, this.fencing.getAgent(agentId)!);
  }

  public beginWork(params: Parameters<IntentAndTaskEngine['declareIntent']>[0] & {
    isolateWorktree?: boolean; adoptWorktree?: boolean; worktreePath?: string;
  }) {
    this.worktrees.syncRegistration(params.agentId);
    // In main-checkout mode there are no worktrees: honour the repository's workflow, and say so, rather than the request.
    // Adopting a checkout the agent is already in is not creation, so main mode still records it.
    const mode = this.workflowMode();
    const adopting = Boolean(params.adoptWorktree || params.worktreePath);
    const isolate = mode === 'main' ? false : Boolean(params.isolateWorktree) && !adopting;
    const notes = [
      ...(mode === 'main' && params.isolateWorktree && !adopting ? [MAIN_MODE_NOTE] : []),
      ...(mode === 'main' && adopting ? [ADOPT_MAIN_MODE_NOTE] : []),
    ];
    const intent = this.intents.declareIntent(params);
    let worktree: WorktreeBinding | ReturnType<CoWWorktreeManager['spawnWorktree']> | null = null;
    if (intent.ok && (isolate || adopting) && intent.task) {
      try {
        worktree = adopting
          ? this.worktrees.adoptWorktree({ agentId: params.agentId, path: params.worktreePath, explicit: true })
          : this.claimWorktree(params.agentId);
      } catch (err) {
        this.coordDb.withTransaction(() => {
          this.coordDb.db.prepare('DELETE FROM locks WHERE task_id = ?').run(intent.task!.id);
          this.coordDb.db.prepare('DELETE FROM tasks WHERE id = ?').run(intent.task!.id);
        });
        throw err;
      }
    }
    const workspaceContracts = inspectWorkspaceContracts(
      this.coordDb.repoRoot,
      worktree?.worktreePath ?? this.fencing.getAgent(params.agentId)?.worktree_path ?? undefined
    );
    if (worktree && 'notes' in worktree && Array.isArray(worktree.notes)) {
      for (const note of worktree.notes) if (!notes.includes(note)) notes.push(note);
    }
    return {
      ...intent,
      worktree,
      workflowMode: mode,
      notes,
      handoffs: handoffBlock(intent.ok && intent.task
        ? this.handoffs.relevantTo({ taskId: intent.task.id, scopeGlobs: intent.task.scope_globs }) : []),
      linkedContracts: workspaceContracts.linkedContracts,
      crossRepoWarnings: workspaceContracts.warnings,
      crossRepoComplete: workspaceContracts.complete,
    };
  }

  public claimNextTask(params: { agentId: string; isolateWorktree?: boolean; adoptWorktree?: boolean; worktreePath?: string }) {
    this.worktrees.syncRegistration(params.agentId);
    const mode = this.workflowMode();
    const adopting = Boolean(params.adoptWorktree || params.worktreePath);
    const isolate = mode === 'main' ? false : Boolean(params.isolateWorktree) && !adopting;
    const notes = [
      ...(mode === 'main' && params.isolateWorktree && !adopting ? [MAIN_MODE_NOTE] : []),
      ...(mode === 'main' && adopting ? [ADOPT_MAIN_MODE_NOTE] : []),
    ];
    // Claim ownership quickly under SQLite lock, then perform Git/CoW filesystem work outside
    // the transaction so concurrent writers aren't stalled; roll back ownership on spawn error.
    const claimedRes = this.intents.claimNextTask(params.agentId);
    let worktree: ReturnType<KithEngine['claimWorktree']> | null = null;
    if (claimedRes.claimed && (isolate || adopting) && claimedRes.task) {
      try {
        worktree = adopting
          ? this.worktrees.adoptWorktree({ agentId: params.agentId, path: params.worktreePath, explicit: true })
          : this.claimWorktree(params.agentId);
      } catch (err) {
        this.coordDb.withTransaction(() => {
          this.coordDb.db.prepare('DELETE FROM locks WHERE task_id = ?').run(claimedRes.task!.id);
          this.coordDb.db
            .prepare("UPDATE tasks SET status = 'queued', owner_agent_id = NULL, fencing_token = NULL WHERE id = ?")
            .run(claimedRes.task!.id);
        });
        throw err;
      }
    }
    const publishedContracts = this.depGraph.listContracts().slice(0, 30);
    const workspaceContracts = inspectWorkspaceContracts(
      this.coordDb.repoRoot,
      worktree?.worktreePath ?? this.fencing.getAgent(params.agentId)?.worktree_path ?? undefined
    );
    if (worktree && 'notes' in worktree && Array.isArray(worktree.notes)) {
      for (const note of worktree.notes) if (!notes.includes(note)) notes.push(note);
    }
    return {
      ...claimedRes,
      worktree,
      workflowMode: mode,
      notes,
      handoffs: handoffBlock(claimedRes.claimed && claimedRes.task
        ? this.handoffs.relevantTo({ taskId: claimedRes.task.id, scopeGlobs: claimedRes.task.scope_globs }) : []),
      publishedContracts,
      linkedContracts: workspaceContracts.linkedContracts,
      crossRepoWarnings: workspaceContracts.warnings,
      crossRepoComplete: workspaceContracts.complete,
    };
  }

  private claimWorktree(agentId: string) {
    this.fencing.assertSession(agentId);
    const agent = this.fencing.getAgent(agentId)!;
    if (!agent.worktree_path) return this.worktrees.spawnWorktree({ agentId });
    const registration = this.worktrees.registrationFor(agentId);
    const adopted = registration?.provenance === 'adopted'
      || (!registration && !isKithOwnedWorktree(this.coordDb, agent.worktree_path));
    if (adopted) return this.worktrees.adoptWorktree({ agentId, path: agent.worktree_path, explicit: true });
    const root = physicalPath(agent.worktree_path);
    const owner = discoverRepository(this.coordDb.repoRoot);
    const layout = discoverRepository(root);
    const git = (...args: string[]) => execFileSync('git', args, {
      cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 5000,
    }).trim();
    if (!isWithin(physicalPath(path.join(this.coordDb.coordDir, 'worktrees')), root)
      || !layout.isLinkedWorktree || layout.checkoutRoot !== root
      || layout.commonGitDir !== owner.commonGitDir || !agent.branch
      || git('symbolic-ref', '--short', 'HEAD') !== agent.branch
      || !this.worktrees.listWorktrees().some(w => physicalPath(w.path) === root && w.branch === agent.branch)
      || this.fencing.listAgents(true).some(a => a.id !== agentId && a.worktree_path && physicalPath(a.worktree_path) === root)) {
      throw new Error('Saved worktree identity or ownership changed; inspect and preserve it before claiming another task.');
    }
    if (git('status', '--porcelain', '--untracked-files=normal')) {
      throw new Error('Saved worktree has unfinished changes; preserve or finish them before claiming another task.');
    }
    const head = execFileSync('git', ['rev-parse', 'HEAD'], {cwd: this.coordDb.repoRoot, encoding: 'utf8'}).trim();
    if (git('rev-parse', 'HEAD') !== head) {
      throw new Error('Saved worktree is ahead or behind the current checkout; integrate or replace it explicitly before claiming another task.');
    }
    return {
      agentId, worktreePath: root, branch: agent.branch, hydrationMethod: 'none' as const, hydratedDirs: [] as string[], durationMs: 0,
      provenance: 'created' as const, source: 'kith' as const, detached: false, dirty: false, branchCheckedOutElsewhere: false,
      alreadyRegistered: true, notes: [] as string[],
    };
  }

  public async claimNextTaskWhenAvailable(params: {
    agentId: string;
    isolateWorktree?: boolean;
    adoptWorktree?: boolean;
    worktreePath?: string;
    waitTimeoutMs: number;
    signal?: AbortSignal;
  }) {
    return this.waitForOwnedClaim(params, () => this.claimNextTask(params));
  }

  public async beginWorkWhenAvailable(params: Parameters<KithEngine['beginWork']>[0] & {
    waitTimeoutMs: number; signal?: AbortSignal;
  }) {
    return this.waitForOwnedClaim(params, () => this.beginWork(params));
  }

  public async acquireLocksWhenAvailable(params: Parameters<LockEngine['acquireLocks']>[0] & {
    waitTimeoutMs: number; signal?: AbortSignal;
  }) {
    return this.waitForOwnedClaim(params, () => this.locks.acquireLocks(params));
  }

  private async waitForOwnedClaim<T extends { ok: boolean }>(params: {
    agentId: string; waitTimeoutMs: number; signal?: AbortSignal;
  }, attempt: () => T) {
    this.activeClaimWaits++;
    try {
      return await waitForClaim({ ...params, attempt, heartbeat: () => { this.fencing.heartbeat(params.agentId); } });
    } finally { this.activeClaimWaits--; }
  }

  public completeWork(params: {
    agentId: string; taskId?: string; fencingToken?: number;
    mergeBranch?: string; verificationCmd?: string; waitTimeoutMs?: number;
  }) {
    this.fencing.assertSession(params.agentId);
    const agent = this.fencing.getAgent(params.agentId);
    const adoption = this.worktrees.liveAdoption(agent);
    if (this.workflowMode() === 'main' && adoption) {
      if (params.verificationCmd) {
        try {
          runVerificationCommand(params.verificationCmd, adoption.worktreePath, this.fencing.sessionEnvironment(params.agentId));
        } catch (err) {
          return { ok: false, mergeResult: null, error: err instanceof Error ? err.message : String(err) };
        }
      }
      const completedTasks = this.intents.completeTask(params);
      this.fencing.completeAgentSession(params.agentId);
      this.shadowGit.pruneStaleShadowIndexes();
      return { ok: true, completedTasks, mergeResult: null, notes: [ADOPT_MAIN_MODE_NOTE] };
    }
    if (adoption?.integrationError) {
      return { ok: false, mergeResult: null, error: adoption.integrationError };
    }
    const branch = params.mergeBranch ?? adoption?.branch ?? agent?.branch;
    const mergeResult = branch ? this.mergeTrain.enqueueAndMerge({
      agentId: params.agentId, branch, worktreePath: agent?.worktree_path,
      verificationCmd: params.verificationCmd, waitTimeoutMs: params.waitTimeoutMs,
    }) : null;
    if (mergeResult && !mergeResult.merged) return {
      ok: false, mergeResult,
      error: 'Speculative merge train failed. Fix the reported issues before completing work.',
    };
    if (!branch && params.verificationCmd) {
      try {
        runVerificationCommand(params.verificationCmd, this.coordDb.repoRoot, this.fencing.sessionEnvironment(params.agentId));
      } catch (err) {
        return {
          ok: false,
          mergeResult: null,
          error: err instanceof Error ? err.message : String(err),
        };
      }
    }
    // Retain worktrees for inspection; release ownership only after integration succeeds.
    const completedTasks = this.intents.completeTask(params);
    this.fencing.completeAgentSession(params.agentId);
    this.shadowGit.pruneStaleShadowIndexes();
    return { ok: true, completedTasks, mergeResult };
  }

  public close(): void {
    if (this.activeClaimWaits) throw new Error('Await or cancel active file claim waits before closing Kith');
    if (this.broker.hasActiveCommands()) throw new Error('Await or cancel active mutex commands before closing Kith');
    this.coordDb.close();
  }
}

export {
  AstAnalyzer,
  ExtractedSymbol,
  BashMerkleGuard,
  ResourceBroker,
  CoordDatabase,
  CoordEvent,
  DependencyAndContractEngine,
  BlastRadiusAlert,
  FileModificationReport,
  FencingAndAgentManager,
  IntentAndTaskEngine,
  LockEngine,
  SpeculativeMergeTrain,
  ShadowGitEngine,
  ConflictRecord,
  CoWWorktreeManager,
  buildSwarmPrompts,
  inspectWorkspaceContracts,
  verifyCrossRepoImportsForFile,
  LinkedWorkspaceContract,
  SwarmPrompts,
  WorkspaceContractReport,
};
