import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, beforeEach, expect, it } from 'vitest';
import { KithEngine, gcCoordination } from '../src/index.js';

let temp: string;
const engines: KithEngine[] = [];

beforeEach(() => {
  temp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-index-')));
});

afterEach(() => {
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
  fs.writeFileSync(path.join(dir, 'src/mine.ts'), 'export const mine = 0;\n');
  fs.writeFileSync(path.join(dir, 'src/other.ts'), 'export const other = 0;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
  return dir;
}

it('keeps a sibling staged blob when a scoped commit refreshes the index', () => {
  const repo = initRepo();
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.setWorkflowMode('main');
  const session = engine.fencing.registerAgent({ id: 'caller' });
  engine.locks.acquireLocks({ agentId: 'caller', patterns: ['src/mine.ts'], lockType: 'file' });
  fs.writeFileSync(path.join(repo, 'src/other.ts'), 'export const staged = 1;\n');
  git(repo, 'add', 'src/other.ts');
  fs.writeFileSync(path.join(repo, 'src/other.ts'), 'export const worktree = 2;\n');
  fs.writeFileSync(path.join(repo, 'src/mine.ts'), 'export const mine = 1;\n');

  const result = engine.commit({
    agentId: 'caller',
    sessionToken: session.sessionToken,
    message: 'commit mine only',
    files: ['src/mine.ts'],
  });
  expect(result.ok, result.error).toBe(true);
  expect(git(repo, 'show', 'HEAD:src/mine.ts')).toBe('export const mine = 1;');
  expect(git(repo, 'show', ':src/other.ts')).toBe('export const staged = 1;');
  expect(fs.readFileSync(path.join(repo, 'src/other.ts'), 'utf8')).toBe('export const worktree = 2;\n');
});

it('does not unstage an unrelated index entry during gc', () => {
  const repo = initRepo();
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.close();
  fs.writeFileSync(path.join(repo, 'src/other.ts'), 'export const staged = 1;\n');
  git(repo, 'add', 'src/other.ts');
  fs.writeFileSync(path.join(repo, 'src/other.ts'), 'export const worktree = 2;\n');

  const report = gcCoordination(repo);
  expect(report.ok).toBe(true);
  expect(git(repo, 'show', ':src/other.ts')).toBe('export const staged = 1;');
  expect(fs.readFileSync(path.join(repo, 'src/other.ts'), 'utf8')).toBe('export const worktree = 2;\n');
});
