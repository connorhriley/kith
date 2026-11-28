import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';
import { processLockIsStale } from '../src/core/process-lock.js';

const temps: string[] = [];
const engines: KithEngine[] = [];
afterEach(() => {
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function git(cwd: string, ...args: string[]): void {
  execFileSync('git', args, { cwd, stdio: 'ignore' });
}

function initRepo(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-lock-'));
  temps.push(dir);
  git(dir, 'init', '-b', 'main');
  git(dir, 'config', 'user.email', 'test@example.invalid');
  git(dir, 'config', 'user.name', 'Test');
  fs.writeFileSync(path.join(dir, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(dir, 'src'));
  fs.writeFileSync(path.join(dir, 'src/a.ts'), 'export const a = 1;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
  return dir;
}

function engineFor(repo: string): { engine: KithEngine; token: string } {
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.setWorkflowMode('main');
  const session = engine.fencing.registerAgent({ id: 'caller' });
  engine.locks.acquireLocks({ agentId: 'caller', patterns: ['src/a.ts'], lockType: 'file' });
  return { engine, token: session.sessionToken };
}

it('classifies dead, truncated, and reused-pid locks as stale and keeps a live owner', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-lock-unit-'));
  temps.push(dir);
  const file = path.join(dir, 'lock');
  fs.writeFileSync(file, '{');
  const old = new Date(Date.now() - 10_000);
  fs.utimesSync(file, old, old);
  expect(processLockIsStale(file)).toBe(true);

  fs.writeFileSync(file, JSON.stringify({ pid: 2_147_483_646, startedAt: Date.now() }));
  expect(processLockIsStale(file)).toBe(true);

  fs.writeFileSync(file, JSON.stringify({ pid: process.pid, startedAt: 1 }));
  expect(processLockIsStale(file)).toBe(true);

  fs.writeFileSync(file, JSON.stringify({ pid: process.pid, startedAt: Date.now() }));
  expect(processLockIsStale(file)).toBe(false);

  fs.writeFileSync(file, '{');
  expect(processLockIsStale(file)).toBe(false);
});

it('commits after a truncated or reused commit.lock instead of waiting it out', () => {
  const repo = initRepo();
  const { engine, token } = engineFor(repo);
  const lock = path.join(repo, '.coord', 'commit.lock');
  fs.mkdirSync(path.dirname(lock), { recursive: true });
  fs.writeFileSync(lock, '{');
  const old = new Date(Date.now() - 10_000);
  fs.utimesSync(lock, old, old);
  fs.writeFileSync(path.join(repo, 'src/a.ts'), 'export const a = 2;\n');
  const truncated = engine.commit({
    agentId: 'caller', sessionToken: token, message: 'after truncated lock', files: ['src/a.ts'],
  });
  expect(truncated.ok, truncated.error).toBe(true);

  fs.writeFileSync(lock, JSON.stringify({ pid: process.pid, startedAt: 1 }));
  fs.writeFileSync(path.join(repo, 'src/a.ts'), 'export const a = 3;\n');
  const reused = engine.commit({
    agentId: 'caller', sessionToken: token, message: 'after reused pid', files: ['src/a.ts'],
  });
  expect(reused.ok, reused.error).toBe(true);
  expect(fs.existsSync(lock)).toBe(false);
});

it('does not leave a dead merge-train lock blocking the next integration', () => {
  const repo = initRepo();
  const { engine } = engineFor(repo);
  fs.writeFileSync(path.join(repo, 'src/a.ts'), 'export const a = 2;\n');
  git(repo, 'add', 'src/a.ts');
  git(repo, 'commit', '-m', 'topic work');
  git(repo, 'branch', 'topic');
  git(repo, 'reset', '--hard', 'HEAD~1');
  const lock = path.join(repo, '.coord', 'merge-train.lock');
  fs.writeFileSync(lock, JSON.stringify({ pid: 2_147_483_646, entryId: 'mrg_dead', startedAt: 1 }));
  const result = engine.mergeTrain.enqueueAndMerge({
    agentId: 'caller', branch: 'topic', verificationCmd: 'true',
  });
  expect(result.diagnostics).not.toMatch(/Merge train is busy/);
  expect(result.merged).toBe(true);
  expect(fs.existsSync(lock)).toBe(false);
});
