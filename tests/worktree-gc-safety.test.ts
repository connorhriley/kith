import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KithEngine, gcCoordination } from '../src/index.js';
import { primaryCheckoutOf, WorktreeListError } from '../src/core/worktree-adopt.js';

let temp: string;
const engines: KithEngine[] = [];
const originalPath = process.env.PATH;

beforeEach(() => {
  temp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-gc-safety-')));
});

afterEach(() => {
  vi.restoreAllMocks();
  process.env.PATH = originalPath;
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  fs.rmSync(temp, { recursive: true, force: true });
});

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', args, { cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
}

function initRepo(): string {
  const dir = path.join(temp, 'repo');
  fs.mkdirSync(dir, { recursive: true });
  git(dir, 'init', '-b', 'main');
  git(dir, 'config', 'user.email', 'test@example.invalid');
  git(dir, 'config', 'user.name', 'Test');
  fs.writeFileSync(path.join(dir, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(dir, 'src'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'src/a.ts'), 'export const a = 1;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
  return dir;
}

function gitThatCannotListWorktrees(): void {
  const real = execFileSync('which', ['git'], { encoding: 'utf8' }).trim();
  const bin = path.join(temp, 'bin');
  fs.mkdirSync(bin);
  const wrapper = path.join(bin, 'git');
  fs.writeFileSync(wrapper, `#!/bin/sh
if [ "$1" = "worktree" ] && [ "$2" = "list" ]; then
  echo "list failed" >&2
  exit 1
fi
exec ${JSON.stringify(real)} "$@"
`);
  fs.chmodSync(wrapper, 0o755);
  process.env.PATH = `${bin}${path.delimiter}${process.env.PATH ?? ''}`;
}

describe('worktree inspection failures', () => {
  it('does not delete a dirty Kith worktree when git worktree list fails', () => {
    const repo = initRepo();
    const engine = new KithEngine(repo);
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'dirty-agent' });
    const created = engine.beginWork({
      agentId: 'dirty-agent', title: 'Keep this', scopeGlobs: ['src/a.ts'], isolateWorktree: true,
    }).worktree!;
    fs.writeFileSync(path.join(created.worktreePath, 'untracked.txt'), 'keep me\n');
    engine.fencing.abandonAgentSession('dirty-agent');
    engine.close();

    gitThatCannotListWorktrees();
    const report = gcCoordination(repo);
    expect(report.ok).toBe(false);
    expect(report.warning).toMatch(/Cannot list Git worktrees/);
    expect(report.removedWorktrees).toEqual([]);
    expect(fs.readFileSync(path.join(created.worktreePath, 'untracked.txt'), 'utf8')).toBe('keep me\n');
  });

  it('does not treat a linked checkout as primary when the worktree list fails', () => {
    const repo = initRepo();
    const linked = path.join(temp, 'linked');
    git(repo, 'worktree', 'add', '-b', 'feature', linked);
    gitThatCannotListWorktrees();
    expect(() => primaryCheckoutOf(linked)).toThrow(WorktreeListError);
  });

  it('does not prune unrelated missing worktrees when staging cleanup cannot remove its directory', async () => {
    const repo = initRepo();
    const linked = path.join(temp, 'linked');
    git(repo, 'worktree', 'add', '-b', 'feature', linked);
    const parked = path.join(temp, 'parked');
    fs.renameSync(linked, parked);

    const engine = new KithEngine(repo);
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'merger' });
    fs.writeFileSync(path.join(repo, 'src/b.ts'), 'export const b = 1;\n');
    git(repo, 'add', 'src/b.ts');
    git(repo, 'commit', '-m', 'feature commit');
    git(repo, 'branch', 'topic');
    git(repo, 'reset', '--hard', 'HEAD~1');

    const real = execFileSync('which', ['git'], { encoding: 'utf8' }).trim();
    const bin = path.join(temp, 'bin');
    const marker = path.join(temp, 'prune-marker');
    fs.mkdirSync(bin);
    const wrapper = path.join(bin, 'git');
    fs.writeFileSync(wrapper, `#!/bin/sh
if [ "$1" = "worktree" ] && [ "$2" = "prune" ]; then
  echo pruned > ${JSON.stringify(marker)}
  exit 0
fi
if [ "$1" = "worktree" ] && [ "$2" = "remove" ]; then
  exit 1
fi
exec ${JSON.stringify(real)} "$@"
`);
    fs.chmodSync(wrapper, 0o755);
    process.env.PATH = `${bin}${path.delimiter}${process.env.PATH ?? ''}`;

    const result = engine.mergeTrain.enqueueAndMerge({
      agentId: 'merger',
      branch: 'topic',
      verificationCmd: 'true',
    });
    expect(result.merged, result.diagnostics).toBe(true);
    expect(fs.existsSync(marker)).toBe(false);
    const listed = execFileSync(real, ['worktree', 'list', '--porcelain'], { cwd: repo, encoding: 'utf8' });
    expect(listed).toContain(linked);
    expect(fs.existsSync(path.join(parked, 'src/a.ts'))).toBe(true);
  });
});
