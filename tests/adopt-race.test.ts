import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';

const temps: string[] = [];
afterEach(() => {
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

it('lets only one of two concurrent adopts register a worktree', async () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-adopt-race-'));
  temps.push(repo);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: repo, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(repo, 'a.txt'), 'a\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  const linked = path.join(repo, 'linked');
  git('worktree', 'add', '-b', 'feature', linked);
  const enginePath = path.resolve('dist/index.js');
  const run = (agentId: string) => new Promise<string>((resolve, reject) => {
    const child = spawn(process.execPath, ['--input-type=module', '-e', `
      import { KithEngine } from ${JSON.stringify(enginePath)};
      const engine = new KithEngine(${JSON.stringify(repo)});
      try {
        engine.fencing.registerAgent({ id: ${JSON.stringify(agentId)} });
        engine.worktrees.adoptWorktree({ agentId: ${JSON.stringify(agentId)}, path: ${JSON.stringify(linked)}, explicit: true });
        console.log('ok');
      } catch (error) {
        console.log(error instanceof Error ? error.message : String(error));
      } finally {
        engine.close();
      }
    `], { stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    child.stdout.on('data', (chunk) => { out += chunk; });
    child.stderr.on('data', (chunk) => { out += chunk; });
    child.on('error', reject);
    child.on('close', () => resolve(out));
  });
  const [first, second] = await Promise.all([run('alpha'), run('beta')]);
  const texts = [first, second];
  expect(texts.filter(text => text.includes('ok'))).toHaveLength(1);
  expect(texts.filter(text => text.includes('already registered'))).toHaveLength(1);
});
