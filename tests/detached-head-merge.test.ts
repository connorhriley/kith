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

it('reports a detached merge target instead of a raw symbolic-ref failure', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-detach-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, '.gitignore'), '.coord/\n');
  fs.writeFileSync(path.join(repo, 'a.ts'), 'export const a = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  git('checkout', '--detach');

  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'merger' });
  const result = engine.mergeTrain.enqueueAndMerge({
    agentId: 'merger', branch: 'main', verificationCmd: 'true',
  });
  expect(result.merged).toBe(false);
  expect(result.diagnostics).toBe('Merge target must be on a branch, not a detached HEAD.');
});
