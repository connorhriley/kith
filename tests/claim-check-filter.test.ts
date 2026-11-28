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

it('still sees an exact file claim and a glob claim among many other literals', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-claim-filter-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(repo, 'src'));
  fs.writeFileSync(path.join(repo, 'src/a.ts'), 'export const a = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'holder' });
  engine.fencing.registerAgent({ id: 'reader' });
  const patterns = ['src/held.ts', 'src/area/**'];
  for (let i = 0; i < 40; i++) patterns.push(`src/f${i}.ts`);
  expect(engine.locks.acquireLocks({ agentId: 'holder', patterns, lockType: 'glob' }).ok).toBe(true);
  expect(engine.locks.checkFileWriteAccess({ agentId: 'reader', filePath: 'src/held.ts' }).allowed).toBe(false);
  expect(engine.locks.checkFileWriteAccess({ agentId: 'reader', filePath: 'src/area/nested.ts' }).allowed).toBe(false);
  expect(engine.locks.checkFileWriteAccess({ agentId: 'reader', filePath: 'src/free.ts' }).allowed).toBe(true);
});
