import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';
import { StaleFencingTokenError } from '../src/core/fencing.js';

const temps: string[] = [];
const engines: KithEngine[] = [];
afterEach(() => {
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

it('accepts the newest fencing token when one agent holds overlapping locks', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-fence-overlap-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.mkdirSync(path.join(repo, 'src'));
  fs.writeFileSync(path.join(repo, 'src', 'a.ts'), 'export const a = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'owner' });
  const broad = engine.locks.acquireLocks({ agentId: 'owner', patterns: ['src/**'] });
  const narrow = engine.locks.acquireLocks({ agentId: 'owner', patterns: ['src/a.ts'], lockType: 'file' });
  expect(broad.ok && narrow.ok).toBe(true);
  expect(narrow.fencingToken).toBeGreaterThan(broad.fencingToken);
  expect(engine.locks.checkFileWriteAccess({
    agentId: 'owner', filePath: 'src/a.ts', fencingToken: narrow.fencingToken,
  }).allowed).toBe(true);
  expect(() => engine.locks.checkFileWriteAccess({
    agentId: 'owner', filePath: 'src/a.ts', fencingToken: broad.fencingToken,
  })).toThrow(StaleFencingTokenError);
});
