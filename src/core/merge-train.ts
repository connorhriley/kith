import { discoverRepository, isWithin, physicalPath } from './repository.js';
import { execFileSync, execSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { FencingAndAgentManager } from './fencing.js';
import { processLockIsStale } from './process-lock.js';
import { redactSecrets, sessionSecrets } from './redact.js';
import { cloneDirectoryIsolated } from './worktree-cow.js';
import { CoordDatabase } from './db.js';
import { AstAnalyzer } from './ast-analyzer.js';

export interface MergeTrainEntry {
  id: string;
  agent_id: string;
  branch: string;
  worktree_path: string | null;
  status: 'queued' | 'testing' | 'merged' | 'failed';
  fencing_token: number;
  verification_cmd: string | null;
  diagnostics_output: string | null;
  created_at: number;
  updated_at: number;
}

export interface SpeculativeMergeResult {
  merged: boolean;
  entry: MergeTrainEntry;
  mergedCommitSha: string | null;
  diagnostics: string;
}

export function runVerificationCommand(
  command: string,
  cwd: string,
  env: NodeJS.ProcessEnv,
  timeoutMs = Number(process.env.KITH_MERGE_VERIFY_TIMEOUT_MS) || 300_000
): string {
  const redact = (text: string) => redactSecrets(text, sessionSecrets(env));
  try {
    const out = execSync(command, {
      cwd,
      env,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
      timeout: timeoutMs,
    });
    return redact(`Verification passed (${command}):\n${out.trim()}`).trim();
  } catch (verifyErr: unknown) {
    const stdout = (verifyErr as { stdout?: string })?.stdout ?? '';
    const stderr = (verifyErr as { stderr?: string })?.stderr ?? '';
    const combined = redact(`${stdout}\n${stderr}`.trim());
    throw new Error(`Speculative verification failed ('${command}'):\n${combined}`);
  }
}

export class SpeculativeMergeTrain {
  constructor(private readonly coordDb: CoordDatabase, private readonly fencing: FencingAndAgentManager) {}

  /**
   * Enqueues and executes a Bors-style speculative integration test in an isolated staging
   * worktree before advancing the main repository branch.
   * Refuses Git conflicts and runs `verificationCmd` (e.g. `tsc --noEmit` or `npm test`) before fast-forwarding `main`.
   */
  public enqueueAndMerge(params: {
    agentId: string;
    branch: string;
    worktreePath?: string | null;
    verificationCmd?: string | null;
    commitMessage?: string;
    waitTimeoutMs?: number;
    verificationTimeoutMs?: number;
  }): SpeculativeMergeResult {
    this.fencing.assertSession(params.agentId);
    const sessionEnv = this.fencing.sessionEnvironment(params.agentId);
    const now = Date.now();
    const id = `mrg_${crypto.randomBytes(6).toString('hex')}`;
    const token = this.coordDb.nextFencingToken();

    this.coordDb.withTransaction(() => {
      this.fencing.assertSession(params.agentId);
      this.coordDb.db
        .prepare(`
          INSERT INTO merge_queue (
            id, agent_id, branch, worktree_path, status,
            fencing_token, verification_cmd, diagnostics_output,
            created_at, updated_at
          )
          VALUES (?, ?, ?, ?, 'testing', ?, ?, NULL, ?, ?)
        `)
        .run(
          id,
          params.agentId,
          params.branch,
          params.worktreePath ?? null,
          token,
          params.verificationCmd ?? null,
          now,
          now
        );
    });

    const stageDir = path.join(this.coordDb.coordDir, 'worktrees', `_merge_train_${id}`);
    const lockPath = path.join(this.coordDb.coordDir, 'merge-train.lock');
    let lockFd: number | undefined;
    const waitMs = Math.max(0, params.waitTimeoutMs ?? 0);
    const lockDeadline = Date.now() + waitMs;

    try {
      while (lockFd === undefined) {
        try {
          lockFd = fs.openSync(lockPath, 'wx', 0o600);
          fs.writeFileSync(lockFd, JSON.stringify({ pid: process.pid, entryId: id, startedAt: Date.now() }));
        } catch {
          if (processLockIsStale(lockPath)) {
            try { fs.unlinkSync(lockPath); continue; } catch { /* raced */ }
          }
          if (Date.now() >= lockDeadline) {
            throw new Error('Merge train is busy. If its owner crashed, inspect .coord/merge-train.lock before removing it.');
          }
          Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, Math.min(100, Math.max(10, lockDeadline - Date.now())));
        }
      }
      const baseHead = this.gitHead(this.coordDb.repoRoot);
      const targetBranch = this.gitBranch(this.coordDb.repoRoot);
      if (!targetBranch) throw new Error('Merge target must be on a branch, not a detached HEAD.');
      // Validate ownership and repository/branch identity before staging any source bytes.
      if (params.worktreePath) {
        const registered = this.fencing.getAgent(params.agentId)?.worktree_path;
        if (!registered || physicalPath(registered) !== physicalPath(params.worktreePath)) {
          throw new Error("Source checkout must be the agent's registered worktree.");
        }
        const source = discoverRepository(params.worktreePath);
        if (source.commonGitDir !== this.coordDb.commonGitDir || source.checkoutRoot !== physicalPath(params.worktreePath)
          || this.gitBranch(source.checkoutRoot) !== params.branch.replace(/^refs\/heads\//, '')) {
          throw new Error('Source checkout repository or branch does not match the requested integration.');
        }
      }
      // 1. If the agent's worktree has uncommitted changes, commit them to its branch first
      if (params.worktreePath) {
        const statusOut = execFileSync('git', ['status', '--porcelain'], {
          cwd: params.worktreePath,
          encoding: 'utf8',
        }).trim();
        if (statusOut.length > 0) {
          execFileSync('git', ['add', '-A'], { cwd: params.worktreePath, env: sessionEnv, stdio: 'ignore' });
          execFileSync(
            'git',
            [
              'commit',
              '-m',
              params.commitMessage ?? `feat(${params.agentId}): automated worktree checkpoint`,
            ],
            { cwd: params.worktreePath, env: sessionEnv, stdio: 'ignore' }
          );
        }
      }

      // Freeze the source ref after its checkpoint; never interpret a user ref as merge options.
      const sourceSha = execFileSync('git', ['rev-parse', '--verify', '--end-of-options', `${params.branch}^{commit}`], {
        cwd: this.coordDb.repoRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
      }).trim();
      // Fail fast, before staging or verification: local edits elsewhere in the target are fine (a shared
      // checkout is normally dirty with other agents' work), but edits to files this merge changes are not.
      const changedFiles = this.pathsChangedBySource(sourceSha);
      this.requireNoTargetOverlap(changedFiles);
      // Clean up any previous staging worktree
      this.cleanupStageWorktree(stageDir);

      // Create detached staging worktree at repoRoot's HEAD
      execFileSync('git', ['worktree', 'add', '--detach', stageDir, baseHead], {
        cwd: this.coordDb.repoRoot,
        stdio: 'ignore',
      });

      // Hydrate node_modules into staging worktree if present
      const rootNodeModules = path.join(this.coordDb.repoRoot, 'node_modules');
      const stageNodeModules = path.join(stageDir, 'node_modules');
      const hydratedNodeModules = fs.existsSync(rootNodeModules) && !fs.existsSync(stageNodeModules);
      if (hydratedNodeModules) {
        // An independent tree. A directory symlink would let `rm -rf node_modules/*` delete the primary install.
        cloneDirectoryIsolated(rootNodeModules, stageNodeModules);
      }

      // 2. Attempt merge of `params.branch` into detached HEAD in `stageDir`
      try {
        execFileSync(
          'git',
          ['merge', '--no-ff', '-m', `Merge branch '${params.branch}' (${params.agentId})`, sourceSha],
          {
            cwd: stageDir, env: sessionEnv,
            encoding: 'utf8',
            stdio: ['ignore', 'pipe', 'pipe'],
          }
        );
      } catch {
        const conflictedFiles = execFileSync('git', ['diff', '--name-only', '--diff-filter=U', '-z'], {
          cwd: stageDir, encoding: 'utf8',
        }).split('\0').filter(Boolean);
        throw new Error(conflictedFiles.length
          ? `Merge conflicts in ${conflictedFiles.map(file => JSON.stringify(file)).join(', ')}. Resolve conflicts in '${params.branch}' before merging.`
          : `git merge failed on branch '${params.branch}'.`);
      }

      const verifiedSha = this.gitHead(stageDir);

      // Advisory contract delta: exported signatures that appeared, changed or disappeared
      // relative to the merge base. Reported in diagnostics; verification still decides.
      const contractNotes = this.contractDeltaNotes(changedFiles, stageDir, baseHead);
      const contractSection = contractNotes.length
        ? `Contract changes detected (advisory):\n${contractNotes.map(note => `  - ${note}`).join('\n')}`
        : '';

      // 3. Run verification command inside the speculative staging tree if specified
      let diagnostics = contractSection || 'Speculative merge clean.';
      if (params.verificationCmd) {
        try {
          const verifyOut = runVerificationCommand(params.verificationCmd, stageDir, sessionEnv, params.verificationTimeoutMs);
          diagnostics = contractSection ? `${contractSection}\n\n${verifyOut}` : verifyOut;
        } catch (err) {
          const detail = err instanceof Error ? err.message : String(err);
          throw new Error(contractSection ? `${detail}\n\n${contractSection}` : detail);
        }
      }

      // 4. Advance the main repository to the verified speculative commit
      const stageChanges = execFileSync('git', ['status', '--porcelain', '-z', '--untracked-files=normal'], {
        cwd: stageDir, encoding: 'utf8',
      }).split('\0').filter(Boolean);
      const hydrationNoise = (change: string) => {
        const file = change.slice(3);
        return hydratedNodeModules && (file === 'node_modules' || file === 'node_modules/' || file.startsWith('node_modules/'));
      };
      if (this.gitHead(stageDir) !== verifiedSha || stageChanges.some(change => !hydrationNoise(change))) {
        throw new Error('Verification changed the staging checkout. Apply fixes in the source worktree and retry with a read-only check.');
      }

      if (this.gitHead(this.coordDb.repoRoot) !== baseHead ||
          this.gitBranch(this.coordDb.repoRoot) !== targetBranch) {
        throw new Error('Merge target changed during verification. Retry against the new target.');
      }
      this.fencing.assertSession(params.agentId);
      // Exact check against what the fast-forward will write; git itself also refuses to overwrite local edits.
      this.requireNoTargetOverlap(this.pathsBetween(baseHead, verifiedSha));
      execFileSync('git', ['merge', '--ff-only', verifiedSha], {
        cwd: this.coordDb.repoRoot,
        stdio: 'ignore',
      });

      this.cleanupStageWorktree(stageDir);

      const updatedAt = Date.now();
      this.coordDb.withTransaction(() => {
        this.coordDb.db
          .prepare(`
            UPDATE merge_queue
            SET status = 'merged', diagnostics_output = ?, updated_at = ?
            WHERE id = ?
          `)
          .run(diagnostics, updatedAt, id);

        this.coordDb.logEvent(params.agentId, 'merge_train_succeeded', {
          id,
          branch: params.branch,
          verifiedSha,
        });
      });

      return {
        merged: true,
        entry: this.getEntry(id)!,
        mergedCommitSha: verifiedSha,
        diagnostics,
      };
    } catch (err: unknown) {
      this.cleanupStageWorktree(stageDir);
      const diagnostics = err instanceof Error ? err.message : String(err);
      const updatedAt = Date.now();

      this.coordDb.withTransaction(() => {
        this.coordDb.db
          .prepare(`
            UPDATE merge_queue
            SET status = 'failed', diagnostics_output = ?, updated_at = ?
            WHERE id = ?
          `)
          .run(diagnostics, updatedAt, id);

        this.coordDb.logEvent(params.agentId, 'merge_train_failed', {
          id,
          branch: params.branch,
          diagnostics,
        });
      });

      return {
        merged: false,
        entry: this.getEntry(id)!,
        mergedCommitSha: null,
        diagnostics,
      };
    } finally {
      if (lockFd !== undefined) {
        fs.closeSync(lockFd);
        fs.unlinkSync(lockPath);
      }
    }
  }

  /**
   * Compares exported symbol signatures between the merge base and the staged merge for each
   * changed source file. Advisory only: dependents are looked up in `file_deps` when present.
   */
  private contractDeltaNotes(changedFiles: string[], stageDir: string, baseHead: string): string[] {
    const notes: string[] = [];
    const sourceFiles = changedFiles.filter(file => /\.(?:ts|tsx|js|jsx|mjs|cjs)$/.test(file));
    for (const file of sourceFiles.slice(0, 50)) {
      let merged: string | null = null;
      try { merged = fs.readFileSync(path.join(stageDir, file), 'utf8'); } catch { /* deleted by the merge */ }
      let base: string | null = null;
      try {
        base = execFileSync('git', ['show', `${baseHead}:${file}`], {
          cwd: this.coordDb.repoRoot, encoding: 'utf8',
          stdio: ['ignore', 'pipe', 'ignore'], maxBuffer: 4 * 1024 * 1024,
        });
      } catch { /* added by the merge, binary, or unreadable */ }
      if (merged === null && base === null) continue;
      if (merged !== null && base !== null && merged === base) continue;
      const before = new Map((base !== null ? AstAnalyzer.extractExports(base) : []).map(s => [s.symbolName, s]));
      const after = new Map((merged !== null ? AstAnalyzer.extractExports(merged) : []).map(s => [s.symbolName, s]));
      const changes: string[] = [];
      for (const [name, sym] of after) {
        const prev = before.get(name);
        if (!prev) changes.push(`+${name}`);
        else if (prev.signature !== sym.signature || prev.kind !== sym.kind) changes.push(`~${name}`);
      }
      for (const name of before.keys()) if (!after.has(name)) changes.push(`-${name}`);
      if (!changes.length) continue;
      let dependents: string[] = [];
      try {
        dependents = (this.coordDb.db
          .prepare('SELECT DISTINCT source_file FROM file_deps WHERE target_file = ? LIMIT 5')
          .all(file) as Array<{ source_file: string }>).map(row => row.source_file);
      } catch { /* Advisory lookup only. */ }
      notes.push(`${file}: ${changes.slice(0, 8).join(', ')}${changes.length > 8 ? ` +${changes.length - 8} more` : ''}${dependents.length ? ` (imported by ${dependents.join(', ')})` : ''}`);
      if (notes.length >= 10) {
        notes.push('… more files with contract changes omitted');
        break;
      }
    }
    return notes;
  }

  private gitHead(cwd: string): string {
    return execFileSync('git', ['rev-parse', 'HEAD'], { cwd, encoding: 'utf8' }).trim();
  }

  private gitBranch(cwd: string): string | null {
    try {
      const branch = execFileSync('git', ['symbolic-ref', '--quiet', '--short', 'HEAD'], {
        cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'],
      }).trim();
      return branch || null;
    } catch (error) {
      // Detached HEAD exits 1. A missing git directory or a killed command still surfaces.
      if ((error as { status?: number }).status === 1) return null;
      throw error;
    }
  }

  /** Paths with uncommitted changes in the target checkout. Untracked directories end in `/`. Kith's own state is excluded. */
  private dirtyTargetPaths(): string[] {
    const records = execFileSync('git', ['status', '--porcelain', '-z', '--untracked-files=normal'], {
      cwd: this.coordDb.repoRoot, encoding: 'utf8',
    }).split('\0').filter(Boolean);
    const paths: string[] = [];
    for (let i = 0; i < records.length; i++) {
      const status = records[i].slice(0, 2), file = records[i].slice(3);
      // With -z a rename or copy is followed by a record holding its origin path, which is also dirty.
      if (/[RC]/.test(status)) paths.push(records[++i]);
      if (file !== '.coord/' && !file.startsWith('.coord/')) paths.push(file);
    }
    return paths;
  }

  private diffNames(...refs: string[]): string[] {
    return execFileSync('git', ['diff', '--name-only', '-z', '--no-renames', ...refs], {
      cwd: this.coordDb.repoRoot, encoding: 'utf8',
    }).split('\0').filter(Boolean);
  }

  /** Paths a merge of `sourceSha` will bring into the target: the source's own changes since the merge base. */
  private pathsChangedBySource(sourceSha: string): string[] {
    try {
      const base = execFileSync('git', ['merge-base', 'HEAD', sourceSha], {
        cwd: this.coordDb.repoRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'],
      }).trim();
      return this.diffNames(base, sourceSha);
    } catch {
      return this.diffNames('HEAD', sourceSha); // Unrelated histories: the conservative superset.
    }
  }

  private pathsBetween(from: string, to: string): string[] {
    return this.diffNames(from, to);
  }

  /** Refuse only when the target has uncommitted edits to a file the integration will write. */
  private requireNoTargetOverlap(changed: string[]): void {
    const dirty = this.dirtyTargetPaths();
    if (!dirty.length) return;
    const hits = new Set<string>();
    for (const d of dirty) {
      for (const c of changed) {
        // Same file; an untracked directory containing a changed file; or a changed file replacing a directory.
        if (c === d || (d.endsWith('/') && c.startsWith(d)) || d.startsWith(c + '/')) hits.add(c);
      }
    }
    if (hits.size) {
      const shown = [...hits].sort();
      throw new Error(`Merge target has local changes to files this integration also changes: ${shown.slice(0, 10).map(file => JSON.stringify(file)).join(', ')}${shown.length > 10 ? `, and ${shown.length - 10} more` : ''}. Commit or preserve them before integrating.`);
    }
  }

  private cleanupStageWorktree(stageDir: string): void {
    if (!fs.existsSync(stageDir)) return;
    let admin: string | null = null;
    try {
      const text = fs.readFileSync(path.join(stageDir, '.git'), 'utf8');
      const match = /^gitdir:\s*(.+)\s*$/m.exec(text);
      if (match?.[1]) admin = path.resolve(stageDir, match[1].trim());
    } catch { /* The directory may already be gone. */ }
    try {
      execFileSync('git', ['worktree', 'remove', '--force', stageDir], {
        cwd: this.coordDb.repoRoot,
        stdio: 'ignore',
      });
      return;
    } catch { /* Fall through to deleting only this directory and its own git metadata. */ }
    fs.rmSync(stageDir, { recursive: true, force: true });
    if (!admin) return;
    try {
      const layout = discoverRepository(this.coordDb.repoRoot);
      if (!layout.commonGitDir) return;
      const adminPath = physicalPath(admin);
      const worktreesAdmin = physicalPath(path.join(layout.commonGitDir, 'worktrees'));
      // Never `git worktree prune`: that drops metadata for every missing worktree, including ones this merge did not create.
      if (isWithin(worktreesAdmin, adminPath) && adminPath !== worktreesAdmin) fs.rmSync(adminPath, { recursive: true, force: true });
    } catch { /* Leave metadata in place rather than pruning every worktree. */ }
  }

  public getEntry(id: string): MergeTrainEntry | null {
    const row = this.coordDb.db
      .prepare(`SELECT * FROM merge_queue WHERE id = ?`)
      .get(id) as MergeTrainEntry | undefined;
    return row ?? null;
  }

  public listQueue(): MergeTrainEntry[] {
    return this.coordDb.db
      .prepare(`SELECT * FROM merge_queue ORDER BY created_at DESC`)
      .all() as unknown as MergeTrainEntry[];
  }
}
