import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';

const temps: string[] = [];
const engines: KithEngine[] = [];
afterEach(() => {
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

it('refuses a second glob when the alias walk exceeds its directory budget', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-alias-budget-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, 'a.txt'), 'a\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  const crowded = path.join(repo, 'packages', 'a');
  fs.mkdirSync(crowded, { recursive: true });
  for (let i = 0; i < 10_001; i++) fs.mkdirSync(path.join(crowded, `d${i}`));
  fs.mkdirSync(path.join(repo, 'packages', 'b'));
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'holder' });
  engine.fencing.registerAgent({ id: 'other' });
  expect(engine.locks.acquireLocks({ agentId: 'holder', patterns: ['packages/a/**'] }).ok).toBe(true);
  expect(engine.locks.acquireLocks({ agentId: 'other', patterns: ['packages/b/**'] }).ok).toBe(false);
});
