import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync, spawnSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';

const cli = path.resolve('dist/cli/index.js');
const temps: string[] = [];
afterEach(() => {
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function git(cwd: string, ...args: string[]): void {
  execFileSync('git', args, { cwd, stdio: 'ignore' });
}

it('allows an auto pre-hook when the coordination database cannot be read', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-hook-closed-'));
  temps.push(repo);
  git(repo, 'init', '-b', 'main');
  git(repo, 'config', 'user.email', 'test@example.invalid');
  git(repo, 'config', 'user.name', 'Test');
  fs.mkdirSync(path.join(repo, 'src'));
  fs.writeFileSync(path.join(repo, 'src/a.ts'), 'export const a = 1;\n');
  git(repo, 'add', '.');
  git(repo, 'commit', '-m', 'seed');
  const engine = new KithEngine(repo);
  engine.fencing.registerAgent({ id: 'holder' });
  engine.locks.acquireLocks({ agentId: 'holder', patterns: ['src/a.ts'], lockType: 'file' });
  engine.close();
  const db = path.join(repo, '.coord', 'state.db');
  for (const suffix of ['', '-wal', '-shm']) {
    try { fs.rmSync(db + suffix); } catch { /* absent */ }
  }
  fs.writeFileSync(db, 'not a sqlite database');

  const home = path.join(repo, 'home');
  fs.mkdirSync(home, { recursive: true });
  const result = spawnSync(process.execPath, [cli, 'hook', 'pre', '--client', 'claude', '--auto'], {
    cwd: repo,
    encoding: 'utf8',
    input: JSON.stringify({
      session_id: 'sess-b',
      cwd: repo,
      tool_name: 'Edit',
      tool_input: { file_path: path.join(repo, 'src/a.ts') },
    }),
    env: {
      ...Object.fromEntries(Object.entries(process.env).filter((entry): entry is [string, string] => entry[1] !== undefined && !entry[0].startsWith('KITH_'))),
      HOME: home,
      USERPROFILE: home,
      KITH_HOME: home,
    },
  });
  expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
  expect(`${result.stdout}\n${result.stderr}`).toMatch(/kith doctor/);
  expect(`${result.stdout}\n${result.stderr}`).not.toMatch(/blocked/i);
});
