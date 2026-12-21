import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KithEngine } from '../src/index.js';
import { HookHandler } from '../src/cli/hook-handler.js';
import { carryOverWorktreeEnvFiles } from '../src/core/worktree-cow.js';

const git = (cwd: string, ...args: string[]) =>
  execFileSync('git', args, {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

function initGitRepo(dir: string): void {
  fs.mkdirSync(dir, { recursive: true });
  git(dir, 'init', '-b', 'main');
  git(dir, 'config', 'user.email', 'test@kith.dev');
  git(dir, 'config', 'user.name', 'Kith Test');
  fs.writeFileSync(path.join(dir, '.gitignore'), '.coord/\n.env\n.env.local\n.env.development.local\n');
  fs.mkdirSync(path.join(dir, 'src'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'src/shared.ts'), 'export const shared = 1;\n');
  fs.writeFileSync(path.join(dir, 'src/unrelated.ts'), 'export const unrelated = 1;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
}

describe('automatic .env carryover on Kith-created worktrees', () => {
  let tempRoot: string;
  let repoRoot: string;
  let engine: KithEngine;

  beforeEach(() => {
    tempRoot = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-env-qol-')));
    repoRoot = path.join(tempRoot, 'repo');
    initGitRepo(repoRoot);
    engine = new KithEngine(repoRoot);
  });

  afterEach(() => {
    vi.unstubAllEnvs();
    vi.restoreAllMocks();
    engine.close();
    fs.rmSync(tempRoot, { recursive: true, force: true });
  });

  it('copies untracked and gitignored root env files into a freshly spawned worktree', () => {
    fs.writeFileSync(path.join(repoRoot, '.env'), 'DATABASE_URL=postgres://localhost/app\n');
    fs.writeFileSync(path.join(repoRoot, '.env.local'), 'API_KEY=secret-local\n');
    fs.writeFileSync(path.join(repoRoot, '.env.development'), 'NODE_ENV=development\n');
    fs.writeFileSync(path.join(repoRoot, '.env.development.local'), 'DEBUG=1\n');
    fs.writeFileSync(path.join(repoRoot, '.env.production'), 'PROD_SECRET=skip-me\n');
    fs.mkdirSync(path.join(repoRoot, 'sub'), { recursive: true });
    fs.writeFileSync(path.join(repoRoot, 'sub/.env'), 'SUB_SECRET=skip-me\n');

    engine.fencing.registerAgent({ id: 'worker-env' });
    const wt = engine.worktrees.spawnWorktree({ agentId: 'worker-env' });

    expect(wt.copiedEnvFiles).toEqual([
      '.env',
      '.env.local',
      '.env.development',
      '.env.development.local',
    ]);
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env'), 'utf8')).toBe('DATABASE_URL=postgres://localhost/app\n');
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env.local'), 'utf8')).toBe('API_KEY=secret-local\n');
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env.development'), 'utf8')).toBe('NODE_ENV=development\n');
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env.development.local'), 'utf8')).toBe('DEBUG=1\n');
    expect(fs.existsSync(path.join(wt.worktreePath, '.env.production'))).toBe(false);
    expect(fs.existsSync(path.join(wt.worktreePath, 'sub/.env'))).toBe(false);
  });

  it('never overwrites existing files in the worktree and skips tracked env files', () => {
    const baseCommit = git(repoRoot, 'rev-parse', 'HEAD');
    // Force-track .env in HEAD with committed content, then edit locally in repoRoot.
    fs.writeFileSync(path.join(repoRoot, '.env'), 'COMMITTED=1\n');
    git(repoRoot, 'add', '-f', '.env');
    git(repoRoot, 'commit', '-m', 'track env');
    fs.writeFileSync(path.join(repoRoot, '.env'), 'LOCAL_MODIFICATION=2\n');
    // Also create a gitignored .env.local that should still be copied.
    fs.writeFileSync(path.join(repoRoot, '.env.local'), 'UNTRACKED_LOCAL=yes\n');

    engine.fencing.registerAgent({ id: 'worker-tracked' });
    const wt = engine.worktrees.spawnWorktree({ agentId: 'worker-tracked' });
    // Tracked .env checked out by git must not be overwritten with repoRoot's dirty copy.
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env'), 'utf8')).toBe('COMMITTED=1\n');
    expect(fs.readFileSync(path.join(wt.worktreePath, '.env.local'), 'utf8')).toBe('UNTRACKED_LOCAL=yes\n');
    expect(wt.copiedEnvFiles).toEqual(['.env.local']);

    // Even when spawning from baseCommit (before .env was tracked), .env is tracked in repoRoot so it is skipped.
    engine.fencing.registerAgent({ id: 'worker-older' });
    const olderWt = engine.worktrees.spawnWorktree({ agentId: 'worker-older', baseRef: baseCommit });
    expect(fs.existsSync(path.join(olderWt.worktreePath, '.env'))).toBe(false);
    expect(fs.readFileSync(path.join(olderWt.worktreePath, '.env.local'), 'utf8')).toBe('UNTRACKED_LOCAL=yes\n');

    // Direct helper safety: never overwrite an already-present destination file.
    const destDir = path.join(tempRoot, 'existing-dest');
    fs.mkdirSync(destDir, { recursive: true });
    fs.writeFileSync(path.join(destDir, '.env.local'), 'EXISTING_WORKTREE_VALUE=keep\n');
    const copied = carryOverWorktreeEnvFiles(repoRoot, destDir);
    expect(copied).toEqual([]);
    expect(fs.readFileSync(path.join(destDir, '.env.local'), 'utf8')).toBe('EXISTING_WORKTREE_VALUE=keep\n');
  });

  it('refuses symlinks, directories, and files larger than 256 KB', () => {
    const externalSecret = path.join(tempRoot, 'outside-secret.txt');
    fs.writeFileSync(externalSecret, 'OUTSIDE=do-not-follow\n');
    fs.symlinkSync(externalSecret, path.join(repoRoot, '.env'));
    fs.symlinkSync(path.join(tempRoot, 'does-not-exist'), path.join(repoRoot, '.env.local'));
    fs.mkdirSync(path.join(repoRoot, '.env.development'));
    fs.writeFileSync(path.join(repoRoot, '.env.development.local'), 'A'.repeat(256 * 1024 + 1));

    engine.fencing.registerAgent({ id: 'worker-safe' });
    const wt = engine.worktrees.spawnWorktree({ agentId: 'worker-safe' });

    expect(wt.copiedEnvFiles).toEqual([]);
    expect(fs.existsSync(path.join(wt.worktreePath, '.env'))).toBe(false);
    expect(fs.existsSync(path.join(wt.worktreePath, '.env.local'))).toBe(false);
    expect(fs.existsSync(path.join(wt.worktreePath, '.env.development'))).toBe(false);
    expect(fs.existsSync(path.join(wt.worktreePath, '.env.development.local'))).toBe(false);
  });

  it('supports KITH_COPY_ENV=0 and KITH_COPY_ENV=false opt-out', () => {
    fs.writeFileSync(path.join(repoRoot, '.env'), 'SECRET=1\n');
    fs.writeFileSync(path.join(repoRoot, '.env.local'), 'SECRET=2\n');

    vi.stubEnv('KITH_COPY_ENV', '0');
    engine.fencing.registerAgent({ id: 'worker-optout-0' });
    const wtZero = engine.worktrees.spawnWorktree({ agentId: 'worker-optout-0' });
    expect(wtZero.copiedEnvFiles).toEqual([]);
    expect(fs.existsSync(path.join(wtZero.worktreePath, '.env'))).toBe(false);
    expect(fs.existsSync(path.join(wtZero.worktreePath, '.env.local'))).toBe(false);

    vi.stubEnv('KITH_COPY_ENV', 'false');
    engine.fencing.registerAgent({ id: 'worker-optout-false' });
    const wtFalse = engine.worktrees.spawnWorktree({ agentId: 'worker-optout-false' });
    expect(wtFalse.copiedEnvFiles).toEqual([]);
    expect(fs.existsSync(path.join(wtFalse.worktreePath, '.env'))).toBe(false);
    expect(fs.existsSync(path.join(wtFalse.worktreePath, '.env.local'))).toBe(false);
  });

  it('does not copy env files into adopted external worktrees and keeps copy errors non-fatal', () => {
    fs.writeFileSync(path.join(repoRoot, '.env'), 'SECRET=root\n');
    const externalWt = path.join(tempRoot, 'external-wt');
    git(repoRoot, 'worktree', 'add', '-b', 'ext-branch', externalWt);

    engine.fencing.registerAgent({ id: 'worker-adopted' });
    const adopted = engine.worktrees.adoptWorktree({ agentId: 'worker-adopted', path: externalWt });
    expect(adopted.provenance).toBe('adopted');
    expect(fs.existsSync(path.join(externalWt, '.env'))).toBe(false);

    // Non-fatal when destination directory does not exist / cannot be written.
    expect(() => carryOverWorktreeEnvFiles(repoRoot, path.join(tempRoot, 'missing-dir', 'nested'))).not.toThrow();
    expect(carryOverWorktreeEnvFiles(repoRoot, path.join(tempRoot, 'missing-dir', 'nested'))).toEqual([]);
  });
});

describe('automatic HEAD drift whisper in hooks', () => {
  let tempRoot: string;
  let repoRoot: string;
  let engine: KithEngine;

  beforeEach(() => {
    tempRoot = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-head-drift-')));
    repoRoot = path.join(tempRoot, 'repo');
    initGitRepo(repoRoot);
    engine = new KithEngine(repoRoot);
  });

  afterEach(() => {
    vi.unstubAllEnvs();
    vi.restoreAllMocks();
    engine.close();
    fs.rmSync(tempRoot, { recursive: true, force: true });
  });

  it('fires once in delta when HEAD changes an overlapping claimed file and does not repeat', () => {
    engine.fencing.registerAgent({ id: 'agent-a' });
    engine.locks.acquireLocks({ agentId: 'agent-a', patterns: ['src/shared.ts'], lockType: 'file' });
    const hook = new HookHandler(engine);

    // First turn baselines lastSeenHead without emitting a whisper.
    const baseline = hook.handlePostToolUse({ agentId: 'agent-a', toolName: 'Read', filePath: 'src/shared.ts' });
    expect(baseline.deltaFooter).toBe('');

    const seenFile = path.join(engine.coordDb.coordDir, 'delta-seen', 'agent-a.json');
    const initialSeen = JSON.parse(fs.readFileSync(seenFile, 'utf8')) as { lastSeenHead?: string };
    expect(initialSeen.lastSeenHead).toBe(git(repoRoot, 'rev-parse', 'HEAD'));

    // Peer advances HEAD modifying src/shared.ts.
    fs.writeFileSync(path.join(repoRoot, 'src/shared.ts'), 'export const shared = 2;\n');
    git(repoRoot, 'add', 'src/shared.ts');
    git(repoRoot, 'commit', '-m', 'peer updates shared');
    const newHead = git(repoRoot, 'rev-parse', 'HEAD');
    const shortSha = newHead.slice(0, 7);

    // Next turn emits the concise 1-line notice once.
    const afterMove = hook.handlePostToolUse({ agentId: 'agent-a', toolName: 'Bash', command: 'echo ok' });
    expect(afterMove.deltaFooter).toContain(
      `[kith] HEAD moved (${shortSha}): src/shared.ts changed since your last turn; re-read before editing.`
    );

    const updatedSeen = JSON.parse(fs.readFileSync(seenFile, 'utf8')) as { lastSeenHead?: string };
    expect(updatedSeen.lastSeenHead).toBe(newHead);

    // Subsequent turns at the same HEAD stay silent.
    const repeatPost = hook.handlePostToolUse({ agentId: 'agent-a', toolName: 'Bash', command: 'echo again' });
    expect(repeatPost.deltaFooter).toBe('');
    const repeatPre = hook.handlePreToolUse({ agentId: 'agent-a', toolName: 'Edit', filePath: 'src/shared.ts' });
    expect(repeatPre.message).toBe('');
    expect(engine.consumeAgentDelta('agent-a').formattedFooter).toBe('');
  });

  it('whispers once on PreToolUse and does not repeat on the paired PostToolUse', () => {
    engine.fencing.registerAgent({ id: 'agent-pre' });
    const hook = new HookHandler(engine);

    // Turn 1: agent edits src/shared.ts (baselines HEAD and acquires lock).
    expect(hook.handlePreToolUse({ agentId: 'agent-pre', toolName: 'Edit', filePath: 'src/shared.ts' }).message).toBe('');
    expect(hook.handlePostToolUse({ agentId: 'agent-pre', toolName: 'Edit', filePath: 'src/shared.ts' }).deltaFooter).toBe('');

    // External commit modifies src/shared.ts.
    fs.writeFileSync(path.join(repoRoot, 'src/shared.ts'), 'export const shared = 99;\n');
    git(repoRoot, 'add', 'src/shared.ts');
    git(repoRoot, 'commit', '-m', 'external edit to shared');
    const shortSha = git(repoRoot, 'rev-parse', 'HEAD').slice(0, 7);

    // Turn 2: PreToolUse delivers the whisper right before editing; paired PostToolUse does not repeat it.
    const pre = hook.handlePreToolUse({ agentId: 'agent-pre', toolName: 'Edit', filePath: 'src/shared.ts' });
    expect(pre.allowed).toBe(true);
    expect(pre.message).toBe(
      `[kith] HEAD moved (${shortSha}): src/shared.ts changed since your last turn; re-read before editing.`
    );
    const post = hook.handlePostToolUse({ agentId: 'agent-pre', toolName: 'Edit', filePath: 'src/shared.ts' });
    expect(post.deltaFooter).toBe('');
  });

  it('stays silent for unrelated commits and advances lastSeenHead', () => {
    engine.fencing.registerAgent({ id: 'agent-b' });
    engine.locks.acquireLocks({ agentId: 'agent-b', patterns: ['src/shared.ts'], lockType: 'file' });
    expect(engine.consumeAgentDelta('agent-b').formattedFooter).toBe('');

    // Unrelated file changes on HEAD.
    fs.writeFileSync(path.join(repoRoot, 'src/unrelated.ts'), 'export const unrelated = 2;\n');
    git(repoRoot, 'add', 'src/unrelated.ts');
    git(repoRoot, 'commit', '-m', 'unrelated change');
    const unrelatedHead = git(repoRoot, 'rev-parse', 'HEAD');

    expect(engine.consumeAgentDelta('agent-b').formattedFooter).toBe('');
    const seenFile = path.join(engine.coordDb.coordDir, 'delta-seen', 'agent-b.json');
    const seen = JSON.parse(fs.readFileSync(seenFile, 'utf8')) as { lastSeenHead?: string };
    expect(seen.lastSeenHead).toBe(unrelatedHead);
  });

  it('detects changes to files imported by or recently touched by the agent', () => {
    fs.writeFileSync(path.join(repoRoot, 'src/types.ts'), 'export type Id = string;\n');
    fs.writeFileSync(path.join(repoRoot, 'src/consumer.ts'), "import type { Id } from './types';\nexport const id: Id = 'a';\n");
    git(repoRoot, 'add', '.');
    git(repoRoot, 'commit', '-m', 'add consumer and types');

    engine.fencing.registerAgent({ id: 'agent-imp' });
    engine.locks.acquireLocks({ agentId: 'agent-imp', patterns: ['src/consumer.ts'], lockType: 'file' });
    engine.processPostFileEdit({ agentId: 'agent-imp', filePath: 'src/consumer.ts' });
    expect(engine.consumeAgentDelta('agent-imp').formattedFooter).toBe('');

    // Peer modifies imported file src/types.ts.
    fs.writeFileSync(path.join(repoRoot, 'src/types.ts'), 'export type Id = number;\n');
    git(repoRoot, 'add', 'src/types.ts');
    git(repoRoot, 'commit', '-m', 'change imported types');
    const shortSha = git(repoRoot, 'rev-parse', 'HEAD').slice(0, 7);

    const delta = engine.consumeAgentDelta('agent-imp');
    expect(delta.formattedFooter).toContain(
      `[kith] HEAD moved (${shortSha}): src/types.ts changed since your last turn; re-read before editing.`
    );
    expect(engine.consumeAgentDelta('agent-imp').formattedFooter).toBe('');
  });

  it('excludes commits authored by the calling agent and owned files with identical content', () => {
    engine.setWorkflowMode('main');
    const session = engine.fencing.registerAgent({ id: 'agent-self' });
    engine.locks.acquireLocks({ agentId: 'agent-self', patterns: ['src/shared.ts'], lockType: 'file' });
    expect(engine.consumeAgentDelta('agent-self').formattedFooter).toBe('');

    // 1. Scoped commit recorded for agent-self should not trigger a self-whisper.
    fs.writeFileSync(path.join(repoRoot, 'src/shared.ts'), 'export const shared = 10;\n');
    const committed = engine.commit({
      agentId: 'agent-self',
      sessionToken: session.sessionToken,
      message: 'self scoped commit',
      files: ['src/shared.ts'],
    });
    expect(committed.ok, committed.error).toBe(true);
    expect(engine.consumeAgentDelta('agent-self').formattedFooter).toBe('');

    // 2. Owned file edited via processPostFileEdit then committed with plain git commit has identical content.
    const nextContent = 'export const shared = 20;\n';
    fs.writeFileSync(path.join(repoRoot, 'src/shared.ts'), nextContent);
    engine.processPostFileEdit({ agentId: 'agent-self', filePath: 'src/shared.ts', content: nextContent });
    expect(engine.consumeAgentDelta('agent-self').formattedFooter).toBe('');
    git(repoRoot, 'add', 'src/shared.ts');
    git(repoRoot, 'commit', '-m', 'plain git commit with identical content');
    expect(engine.consumeAgentDelta('agent-self').formattedFooter).toBe('');
  });

  it('bounds long file lists well within the 2000-char hook budget and preserves conflict seen-state', () => {
    engine.fencing.registerAgent({ id: 'agent-many' });
    engine.fencing.registerAgent({ id: 'peer' });
    engine.locks.acquireLocks({ agentId: 'agent-many', patterns: ['src/**'], lockType: 'glob' });

    // Record an existing conflict seen-state alongside lastSeenHead.
    engine.coordDb.db
      .prepare(
        `INSERT INTO conflicts (id, agent_a, agent_b, file_path, severity, details_json, detected_at)
         VALUES ('c_existing', 'agent-many', 'peer', 'src/shared.ts', 'text_conflict', ?, ?)`
      )
      .run(JSON.stringify({ reason: 'overlap' }), Date.now());
    const first = engine.consumeAgentDelta('agent-many');
    expect(first.formattedFooter).toContain('ACTIVE CONFLICT');

    for (let i = 0; i < 30; i++) {
      fs.writeFileSync(path.join(repoRoot, `src/module-${String(i).padStart(2, '0')}.ts`), `export const n = ${i};\n`);
    }
    git(repoRoot, 'add', 'src');
    git(repoRoot, 'commit', '-m', 'many overlapping files');

    const delta = engine.consumeAgentDelta('agent-many');
    expect(delta.formattedFooter).toContain('[kith] HEAD moved (');
    expect(delta.formattedFooter).toContain('more)');
    expect(delta.formattedFooter).not.toContain('ACTIVE CONFLICT');
    expect(delta.formattedFooter.length).toBeLessThan(600);
  });

  it('never fails hooks when git is unavailable', () => {
    engine.fencing.registerAgent({ id: 'agent-nogit' });
    engine.locks.acquireLocks({ agentId: 'agent-nogit', patterns: ['src/shared.ts'], lockType: 'file' });
    const hook = new HookHandler(engine);

    const emptyBin = path.join(tempRoot, 'empty-bin');
    fs.mkdirSync(emptyBin);
    vi.stubEnv('PATH', emptyBin);

    expect(() => hook.handlePreToolUse({ agentId: 'agent-nogit', toolName: 'Read', filePath: 'src/shared.ts' })).not.toThrow();
    expect(() => hook.handlePostToolUse({ agentId: 'agent-nogit', toolName: 'Read', filePath: 'src/shared.ts' })).not.toThrow();
    expect(() => engine.consumeAgentDelta('agent-nogit')).not.toThrow();
  });
});
