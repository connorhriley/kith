import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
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
import { canonicalGitPath, ConflictRecord, ShadowGitEngine } from './shadow-git.js';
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

const MAX_DELTA_TOUCHED_FILES = 64;
const MAX_DELTA_OWNED_HASHES = 128;
const MAX_HEAD_DRIFT_COMMITS = 50;
const MAX_HEAD_DRIFT_DISPLAY_FILES = 5;
const MAX_HEAD_DRIFT_FILES_CHARS = 160;
const HEAD_DRIFT_GIT_TIMEOUT_MS = 500;
const HEAD_DRIFT_LOG_TIMEOUT_MS = 1_000;
const DELETED_FILE_SENTINEL = '__deleted__';

interface AgentDeltaSeenState {
  keys: string[];
  others: number;
  lastSeenHead?: string;
  touchedFiles?: string[];
  ownedFileHashes?: Record<string, string>;
}

interface CommitFileChange {
  sha: string;
  files: string[];
}

function computeGitBlobHash(content: string | Buffer, shaLength = 40): string {
  const algorithm = shaLength === 64 ? 'sha256' : 'sha1';
  const buf = typeof content === 'string' ? Buffer.from(content, 'utf8') : content;
  return crypto.createHash(algorithm).update(`blob ${buf.byteLength}\0`).update(buf).digest('hex');
}

function readGitHeadSha(cwd: string): string | null {
  try {
    const sha = execFileSync('git', ['rev-parse', '--verify', 'HEAD'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
      timeout: HEAD_DRIFT_GIT_TIMEOUT_MS,
      env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' },
    }).trim();
    return /^[0-9a-f]{40,64}$/i.test(sha) ? sha : null;
  } catch {
    return null;
  }
}

function listCommitsBetween(
  cwd: string,
  lastSeenHead: string,
  currentHead: string
): CommitFileChange[] | null {
  try {
    const out = execFileSync(
      'git',
      [
        '-c',
        'core.quotePath=false',
        'log',
        '--first-parent',
        '-m',
        '--no-renames',
        '--name-only',
        '-z',
        `--max-count=${MAX_HEAD_DRIFT_COMMITS}`,
        '--format=%x1e%H',
        `${lastSeenHead}..${currentHead}`,
      ],
      {
        cwd,
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'ignore'],
        timeout: HEAD_DRIFT_LOG_TIMEOUT_MS,
        maxBuffer: 2 * 1024 * 1024,
        env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' },
      }
    );
    const commits: CommitFileChange[] = [];
    for (const record of out.split('\u001e')) {
      if (!record) continue;
      const tokens = record.split('\0');
      const sha = tokens[0]?.trim();
      if (!sha || !/^[0-9a-f]{40,64}$/i.test(sha)) continue;
      const files: string[] = [];
      for (let i = 1; i < tokens.length; i++) {
        let entry = tokens[i];
        if (!entry) continue;
        if (i === 1 && entry.startsWith('\r\n')) entry = entry.slice(2);
        else if (i === 1 && entry.startsWith('\n')) entry = entry.slice(1);
        if (!entry) continue;
        files.push(canonicalGitPath(entry));
      }
      commits.push({ sha, files });
    }
    return commits;
  } catch {
    return null;
  }
}

function readBlobsAtCommit(
  cwd: string,
  commitSha: string,
  files: string[]
): Map<string, string> | null {
  if (!files.length) return new Map();
  try {
    const out = execFileSync(
      'git',
      ['-c', 'core.quotePath=false', '--literal-pathspecs', 'ls-tree', '-z', commitSha, '--', ...files],
      {
        cwd,
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'ignore'],
        timeout: HEAD_DRIFT_GIT_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
        env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' },
      }
    );
    const blobs = new Map<string, string>();
    for (const entry of out.split('\0')) {
      if (!entry) continue;
      const match = /^\d+ blob ([0-9a-f]+)\t([\s\S]+)$/.exec(entry);
      if (match) blobs.set(canonicalGitPath(match[2]), match[1]);
    }
    return blobs;
  } catch {
    return null;
  }
}

function readCommitFirstParent(cwd: string, commitSha: string): string | null {
  try {
    const parent = execFileSync('git', ['rev-parse', '--verify', `${commitSha}^`], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
      timeout: HEAD_DRIFT_GIT_TIMEOUT_MS,
      env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' },
    }).trim();
    return /^[0-9a-f]{40,64}$/i.test(parent) ? parent : null;
  } catch {
    return null;
  }
}

function formatHeadDriftNotice(currentHead: string, changedFiles: string[]): string {
  const shortSha = currentHead.slice(0, 7);
  const sorted = [...new Set(changedFiles)]
    .map((file) => file.replace(/[\r\n]+/g, ' ').trim())
    .filter(Boolean)
    .sort();
  const shown: string[] = [];
  let usedChars = 0;
  for (const file of sorted) {
    if (shown.length >= MAX_HEAD_DRIFT_DISPLAY_FILES) break;
    const separator = shown.length > 0 ? 2 : 0;
    if (shown.length > 0 && usedChars + separator + file.length > MAX_HEAD_DRIFT_FILES_CHARS) {
      break;
    }
    const clipped =
      file.length > MAX_HEAD_DRIFT_FILES_CHARS
        ? `${file.slice(0, MAX_HEAD_DRIFT_FILES_CHARS - 3)}...`
        : file;
    shown.push(clipped);
    usedChars += separator + clipped.length;
  }
  const remaining = sorted.length - shown.length;
  const fileSummary = remaining > 0 ? `${shown.join(', ')} (+${remaining} more)` : shown.join(', ');
  return `[kith] HEAD moved (${shortSha}): ${fileSummary} changed since your last turn; re-read before editing.`;
}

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
    const fileExists = fs.existsSync(path.join(targetRoot, file));
    const content = params.content ?? (fileExists ? fs.readFileSync(path.join(targetRoot, file), 'utf8') : '');
    this.recordAgentFileTouch(params.agentId, file, {
      content,
      deleted: params.content === undefined && !fileExists,
    });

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

  private deltaSeenPath(agentId: string): string {
    return path.join(this.coordDb.coordDir, 'delta-seen', `${agentId.replace(/[^a-zA-Z0-9_-]/g, '_')}.json`);
  }

  private readDeltaSeen(agentId: string): AgentDeltaSeenState {
    const seenFile = this.deltaSeenPath(agentId);
    try {
      const parsed = JSON.parse(fs.readFileSync(seenFile, 'utf8')) as Partial<AgentDeltaSeenState>;
      const touchedFiles = Array.isArray(parsed.touchedFiles)
        ? parsed.touchedFiles.filter((file): file is string => typeof file === 'string' && file.length > 0)
        : undefined;
      const ownedFileHashes =
        parsed.ownedFileHashes && typeof parsed.ownedFileHashes === 'object' && !Array.isArray(parsed.ownedFileHashes)
          ? Object.fromEntries(
              Object.entries(parsed.ownedFileHashes).filter(
                (entry): entry is [string, string] => typeof entry[0] === 'string' && typeof entry[1] === 'string'
              )
            )
          : undefined;
      return {
        keys: Array.isArray(parsed.keys) ? parsed.keys.filter((k): k is string => typeof k === 'string') : [],
        others: typeof parsed.others === 'number' ? parsed.others : 0,
        ...(typeof parsed.lastSeenHead === 'string' && parsed.lastSeenHead ? { lastSeenHead: parsed.lastSeenHead } : {}),
        ...(touchedFiles && touchedFiles.length ? { touchedFiles } : {}),
        ...(ownedFileHashes && Object.keys(ownedFileHashes).length ? { ownedFileHashes } : {}),
      };
    } catch {
      return { keys: [], others: 0 };
    }
  }

  private writeDeltaSeen(agentId: string, state: AgentDeltaSeenState): void {
    try {
      const seenFile = this.deltaSeenPath(agentId);
      fs.mkdirSync(path.dirname(seenFile), { recursive: true });
      fs.writeFileSync(seenFile, JSON.stringify(state));
    } catch {
      /* Dedup state is best effort. */
    }
  }

  private checkoutDirForAgent(agentId: string): string {
    const worktreePath = this.fencing.getAgent(agentId)?.worktree_path;
    return worktreePath && fs.existsSync(worktreePath) ? worktreePath : this.coordDb.repoRoot;
  }

  private appendTouchedFile(state: AgentDeltaSeenState, rawFile: string): boolean {
    const file = rawFile.replace(/\\/g, '/').replace(/^\.\//, '').trim();
    if (!file || file.startsWith('.coord/') || file.startsWith('.git/')) return false;
    const list = state.touchedFiles ? [...state.touchedFiles] : [];
    const existingIdx = list.indexOf(file);
    if (existingIdx === list.length - 1) return false;
    if (existingIdx >= 0) list.splice(existingIdx, 1);
    list.push(file);
    if (list.length > MAX_DELTA_TOUCHED_FILES) {
      list.splice(0, list.length - MAX_DELTA_TOUCHED_FILES);
    }
    state.touchedFiles = list;
    return true;
  }

  private seedAgentHeadIfUnset(agentId: string): void {
    try {
      const seen = this.readDeltaSeen(agentId);
      if (seen.lastSeenHead) return;
      const head = readGitHeadSha(this.checkoutDirForAgent(agentId));
      if (!head) return;
      seen.lastSeenHead = head;
      this.writeDeltaSeen(agentId, seen);
    } catch {
      /* Best effort; never fail tool or work setup. */
    }
  }

  private recordAgentFileTouch(
    agentId: string,
    filePath: string,
    snapshot?: { content: string; deleted: boolean }
  ): void {
    try {
      const seen = this.readDeltaSeen(agentId);
      let changed = false;
      if (!seen.lastSeenHead) {
        const head = readGitHeadSha(this.checkoutDirForAgent(agentId));
        if (head) {
          seen.lastSeenHead = head;
          changed = true;
        }
      }
      if (this.appendTouchedFile(seen, filePath)) changed = true;
      if (snapshot) {
        const shaLength = seen.lastSeenHead?.length ?? 40;
        const hash = snapshot.deleted ? DELETED_FILE_SENTINEL : computeGitBlobHash(snapshot.content, shaLength);
        const hashes = seen.ownedFileHashes ? { ...seen.ownedFileHashes } : {};
        if (hashes[filePath] !== hash) {
          delete hashes[filePath];
          hashes[filePath] = hash;
          const hashKeys = Object.keys(hashes);
          if (hashKeys.length > MAX_DELTA_OWNED_HASHES) {
            for (const stale of hashKeys.slice(0, hashKeys.length - MAX_DELTA_OWNED_HASHES)) {
              delete hashes[stale];
            }
          }
          seen.ownedFileHashes = hashes;
          changed = true;
        }
      }
      if (changed) this.writeDeltaSeen(agentId, seen);
    } catch {
      /* Best effort; never fail file indexing. */
    }
  }

  private getAgentSelfCommitShas(agentId: string): Set<string> {
    const shas = new Set<string>();
    try {
      const rows = this.coordDb.db
        .prepare(
          `SELECT payload_json FROM events
           WHERE agent_id = ? AND event_type IN ('scoped_commit', 'merge_train_succeeded')
           ORDER BY id DESC LIMIT 100`
        )
        .all(agentId) as Array<{ payload_json: string }>;
      for (const row of rows) {
        try {
          const payload = JSON.parse(row.payload_json) as { commit?: unknown; verifiedSha?: unknown };
          if (typeof payload.commit === 'string' && payload.commit) shas.add(payload.commit);
          if (typeof payload.verifiedSha === 'string' && payload.verifiedSha) shas.add(payload.verifiedSha);
        } catch {
          /* Ignore malformed event payload. */
        }
      }
    } catch {
      /* Best effort. */
    }
    return shas;
  }

  private evaluateHeadDrift(
    agentId: string,
    seen: AgentDeltaSeenState,
    extraTouchedFile?: string
  ): { notice: string | null; stateChanged: boolean } {
    const priorTouchedFiles = seen.touchedFiles ? [...seen.touchedFiles] : [];
    let stateChanged = false;
    if (extraTouchedFile && this.appendTouchedFile(seen, extraTouchedFile)) {
      stateChanged = true;
    }

    const checkoutDir = this.checkoutDirForAgent(agentId);
    const currentHead = readGitHeadSha(checkoutDir);
    if (!currentHead) return { notice: null, stateChanged };

    if (!seen.lastSeenHead) {
      seen.lastSeenHead = currentHead;
      return { notice: null, stateChanged: true };
    }

    if (seen.lastSeenHead === currentHead) {
      return { notice: null, stateChanged };
    }

    const previousHead = seen.lastSeenHead;
    seen.lastSeenHead = currentHead;
    stateChanged = true;

    const commits = listCommitsBetween(checkoutDir, previousHead, currentHead);
    if (!commits || commits.length === 0) {
      return { notice: null, stateChanged };
    }

    const selfCommits = this.getAgentSelfCommitShas(agentId);
    const candidateFiles = new Set<string>();
    for (const commit of commits) {
      if (selfCommits.has(commit.sha)) continue;
      for (const file of commit.files) candidateFiles.add(file);
    }
    if (candidateFiles.size === 0) {
      return { notice: null, stateChanged };
    }

    const now = Date.now();
    const ownedPatterns: string[] = [];
    const lockRows = this.coordDb.db
      .prepare(`SELECT pattern FROM locks WHERE owner_agent_id = ? AND expires_at > ?`)
      .all(agentId, now) as Array<{ pattern: string }>;
    for (const row of lockRows) {
      if (row.pattern && row.pattern !== '**') ownedPatterns.push(row.pattern);
    }

    const taskRows = this.coordDb.db
      .prepare(`SELECT scope_globs_json FROM tasks WHERE owner_agent_id = ? AND status = 'active'`)
      .all(agentId) as Array<{ scope_globs_json: string }>;
    for (const row of taskRows) {
      try {
        const globs = JSON.parse(row.scope_globs_json) as unknown;
        if (Array.isArray(globs)) {
          for (const glob of globs) {
            if (typeof glob === 'string' && glob && glob !== '**') ownedPatterns.push(glob);
          }
        }
      } catch {
        /* Ignore malformed scope_globs_json. */
      }
    }

    const touchedSet = new Set<string>(priorTouchedFiles);
    const contractRows = this.coordDb.db
      .prepare(`SELECT DISTINCT file_path FROM contracts WHERE owner_agent_id = ?`)
      .all(agentId) as Array<{ file_path: string }>;
    for (const row of contractRows) touchedSet.add(row.file_path);

    const isOwnedByAgent = (file: string): boolean => {
      if (!ownedPatterns.length) return false;
      const literal = LockEngine.literalScope(file);
      return ownedPatterns.some((pattern) => LockEngine.patternsOverlap(literal, pattern));
    };
    const isDirectlyRelevant = (file: string): boolean =>
      touchedSet.has(file) || isOwnedByAgent(file);

    const changedList = [...candidateFiles];
    const importedChangedFiles = new Set<string>();
    for (let i = 0; i < changedList.length; i += 200) {
      const chunk = changedList.slice(i, i + 200);
      const placeholders = chunk.map(() => '?').join(', ');
      const depRows = this.coordDb.db
        .prepare(`SELECT source_file, target_file FROM file_deps WHERE target_file IN (${placeholders})`)
        .all(...chunk) as Array<{ source_file: string; target_file: string }>;
      for (const dep of depRows) {
        if (isDirectlyRelevant(dep.source_file)) {
          importedChangedFiles.add(dep.target_file);
        }
      }
    }

    const overlapping = changedList.filter(
      (file) => isDirectlyRelevant(file) || importedChangedFiles.has(file)
    );
    if (overlapping.length === 0) {
      return { notice: null, stateChanged };
    }

    const ownedOverlap = overlapping.filter((file) => isOwnedByAgent(file));
    const agent = this.fencing.getAgent(agentId);
    const recordedHashes = seen.ownedFileHashes ?? {};
    const needsContentCheck = ownedOverlap.some(
      (file) => Boolean(recordedHashes[file]) || Boolean(agent?.shadow_tree_sha)
    );

    let finalFiles = overlapping;
    if (needsContentCheck && ownedOverlap.length > 0) {
      const headBlobs = readBlobsAtCommit(checkoutDir, currentHead, ownedOverlap);
      if (headBlobs) {
        const fallbackFiles = ownedOverlap.filter((file) => !recordedHashes[file]);
        let shadowBlobs: Map<string, string> | null = null;
        let prevBlobs: Map<string, string> | null = null;
        if (
          fallbackFiles.length > 0 &&
          agent?.shadow_tree_sha &&
          readCommitFirstParent(checkoutDir, agent.shadow_tree_sha) === previousHead
        ) {
          shadowBlobs = readBlobsAtCommit(checkoutDir, agent.shadow_tree_sha, fallbackFiles);
          prevBlobs = readBlobsAtCommit(checkoutDir, previousHead, fallbackFiles);
        }

        const identicalOwned = new Set<string>();
        for (const file of ownedOverlap) {
          const headBlob = headBlobs.get(file);
          const recorded = recordedHashes[file];
          if (recorded) {
            if (recorded === DELETED_FILE_SENTINEL) {
              if (!headBlob) identicalOwned.add(file);
            } else if (recorded.length === currentHead.length && headBlob === recorded) {
              identicalOwned.add(file);
            }
          } else if (shadowBlobs && prevBlobs) {
            const shadowBlob = shadowBlobs.get(file);
            const prevBlob = prevBlobs.get(file);
            if (shadowBlob !== prevBlob && shadowBlob === headBlob) {
              identicalOwned.add(file);
            }
          }
        }
        if (identicalOwned.size > 0) {
          finalFiles = overlapping.filter((file) => !identicalOwned.has(file));
        }
      }
    }

    if (finalFiles.length === 0) {
      return { notice: null, stateChanged };
    }

    return {
      notice: formatHeadDriftNotice(currentHead, finalFiles),
      stateChanged,
    };
  }

  /**
   * Checks whether HEAD moved since `agentId`'s last seen commit and modified any files overlapping
   * the agent's active claims, locks, touched files, or imported files. Never repeats for the same
   * HEAD SHA and fails open silently if Git is unavailable.
   */
  public consumeHeadDriftNotice(agentId: string, extraTouchedFile?: string): string | null {
    this.fencing.assertSession(agentId);
    try {
      const seen = this.readDeltaSeen(agentId);
      const { notice, stateChanged } = this.evaluateHeadDrift(agentId, seen, extraTouchedFile);
      if (stateChanged) this.writeDeltaSeen(agentId, seen);
      return notice;
    } catch {
      return null;
    }
  }

  /**
   * Consumes unread coordination events and active conflicts for `agentId` since its last tool call
   * and formats a concise context-delta footer to append to MCP/CLI responses.
   */
  public consumeAgentDelta(
    agentId: string,
    options?: { headDriftNotice?: string | null; touchedFile?: string }
  ): AgentUnreadDelta {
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
    const seen = this.readDeltaSeen(agentId);
    const prevKeysCount = seen.keys.length;
    const prevOthers = seen.others;
    const seenKeys = new Set(seen.keys);
    const fresh = mine.filter((c) => !seenKeys.has(keyOf(c)));
    const others = activeConflicts.length - mine.length;

    let headDriftNotice: string | null = null;
    let driftStateChanged = false;
    try {
      if (options?.headDriftNotice !== undefined) {
        headDriftNotice = options.headDriftNotice;
        if (options.touchedFile && this.appendTouchedFile(seen, options.touchedFile)) {
          driftStateChanged = true;
        }
      } else {
        const drift = this.evaluateHeadDrift(agentId, seen, options?.touchedFile);
        headDriftNotice = drift.notice;
        driftStateChanged = drift.stateChanged;
      }
    } catch {
      headDriftNotice = null;
    }

    if (headDriftNotice) {
      lines.unshift(headDriftNotice);
    }
    for (const c of fresh) {
      lines.push(`• [ACTIVE CONFLICT] ${c.file_path} with agent '${keyOf(c).split('\0')[1]}' (${c.severity}: ${c.details.reason})`);
    }
    if (others !== prevOthers && (others > 0 || prevOthers > 0)) {
      lines.push(`• [CONFLICTS ON OTHER FILES] ${others} (not files you edited or hold)`);
    }
    const keys = mine.map(keyOf).sort();
    const conflictStateChanged = fresh.length > 0 || others !== prevOthers || keys.length !== prevKeysCount;
    if (conflictStateChanged || driftStateChanged) {
      seen.keys = keys;
      seen.others = others;
      this.writeDeltaSeen(agentId, seen);
    }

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
    if (intent.ok) {
      this.seedAgentHeadIfUnset(params.agentId);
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
    if (claimedRes.claimed) {
      this.seedAgentHeadIfUnset(params.agentId);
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
