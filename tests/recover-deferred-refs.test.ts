import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine, gcCoordination } from '../src/index.js';
import { doctorReport } from '../src/cli/doctor.js';

const temps: string[] = [];
const engines: KithEngine[] = [];
afterEach(() => {
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', args, { cwd, encoding: 'utf8' }).trim();
}

function repoWithMovedHead(): { repo: string; oldSha: string; newSha: string } {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-ref-guard-'));
  temps.push(repo);
  const run = (...args: string[]) => git(repo, ...args);
  run('init', '-b', 'main');
  run('config', 'user.email', 'test@example.invalid');
  run('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, 'a.txt'), 'one\n');
  run('add', '.');
  run('commit', '-m', 'one');
  const oldSha = run('rev-parse', 'HEAD');
  fs.writeFileSync(path.join(repo, 'a.txt'), 'two\n');
  run('add', '.');
  run('commit', '-m', 'two');
  const newSha = run('rev-parse', 'HEAD');
  return { repo, oldSha, newSha };
}

function writeExpiredGuard(repo: string, oldSha: string): void {
  const coord = path.join(repo, '.coord', 'ref-guards');
  fs.mkdirSync(coord, { recursive: true });
  const name = crypto.createHash('sha256').update('owner').digest('hex') + '.json';
  fs.writeFileSync(path.join(coord, name), JSON.stringify({
    agentId: 'owner',
    command: 'git update-ref HEAD "$NEW" "' + oldSha + '"',
    createdAt: 1,
    expiresAt: 1,
    updates: [{ dir: repo, ref: 'HEAD', old: oldSha, noDeref: false }],
  }));
}

it('reverts an abandoned shared-checkout update when the engine starts', () => {
  const { repo, oldSha, newSha } = repoWithMovedHead();
  writeExpiredGuard(repo, oldSha);
  expect(git(repo, 'rev-parse', 'HEAD')).toBe(newSha);
  engines.push(new KithEngine(repo));
  expect(git(repo, 'rev-parse', 'HEAD')).toBe(oldSha);
  expect(fs.readdirSync(path.join(repo, '.coord', 'ref-guards')).filter(name => name.endsWith('.json'))).toEqual([]);
});

it('reverts an abandoned shared-checkout update from doctor without opening the engine first', () => {
  const { repo, oldSha } = repoWithMovedHead();
  writeExpiredGuard(repo, oldSha);
  const report = doctorReport(repo);
  expect(git(repo, 'rev-parse', 'HEAD')).toBe(oldSha);
  expect(report.checks.some((check: { name: string; ok: boolean }) => check.name === 'shared-ref-recovery' && check.ok)).toBe(true);
});

it('reverts an abandoned shared-checkout update during gc', () => {
  const { repo, oldSha } = repoWithMovedHead();
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.close();
  writeExpiredGuard(repo, oldSha);
  const report = gcCoordination(repo);
  expect(report.recoveredRefUpdates).toBe(1);
  expect(git(repo, 'rev-parse', 'HEAD')).toBe(oldSha);
});
