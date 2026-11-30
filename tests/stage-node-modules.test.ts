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

it('keeps the primary node_modules intact when verification deletes the staged copy', () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-stage-nm-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, '.gitignore'), '.coord/\nnode_modules/\n');
  fs.writeFileSync(path.join(repo, 'file.ts'), 'export const value = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  fs.mkdirSync(path.join(repo, 'node_modules'));
  fs.writeFileSync(path.join(repo, 'node_modules', 'keep.txt'), 'primary install\n');

  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'worker' });
  const wt = engine.worktrees.spawnWorktree({ agentId: 'worker' });
  fs.writeFileSync(path.join(wt.worktreePath, 'file.ts'), 'export const value = 2;\n');
  const result = engine.mergeTrain.enqueueAndMerge({
    agentId: 'worker',
    branch: wt.branch!,
    worktreePath: wt.worktreePath,
    verificationCmd: 'node -e "const fs=require(\'node:fs\'); if(!fs.existsSync(\'node_modules/keep.txt\')) process.exit(3); fs.rmSync(\'node_modules\',{recursive:true,force:true}); fs.writeFileSync(\'node_modules-destroyed\',\'1\')"',
  });
  expect(result.merged, result.diagnostics).toBe(false);
  expect(fs.readFileSync(path.join(repo, 'node_modules', 'keep.txt'), 'utf8')).toBe('primary install\n');
  expect(fs.existsSync(path.join(repo, 'node_modules-destroyed'))).toBe(false);
});
