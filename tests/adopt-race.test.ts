import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';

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
  const prepared = new KithEngine(repo);
  prepared.close();
  const readyDir = path.join(repo, 'ready');
  const start = path.join(repo, 'start');
  fs.mkdirSync(readyDir);
  const enginePath = path.resolve('dist/index.js');
  const run = (agentId: string) => new Promise<string>((resolve, reject) => {
    const child = spawn(process.execPath, ['--input-type=module', '-e', `
      import fs from 'node:fs';
      import { KithEngine } from ${JSON.stringify(enginePath)};
      const pause = (ms) => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
      const open = () => {
        for (let attempt = 0; attempt < 40; attempt++) {
          try { return new KithEngine(${JSON.stringify(repo)}); }
          catch (error) {
            const message = error instanceof Error ? error.message : String(error);
            if (!message.includes('database is locked') && !message.includes('SQLITE_BUSY')) throw error;
            pause(25);
          }
        }
        throw new Error('database stayed locked');
      };
      const engine = open();
      try {
        engine.fencing.registerAgent({ id: ${JSON.stringify(agentId)} });
        fs.writeFileSync(${JSON.stringify(path.join(readyDir, agentId))}, 'ready\\n');
        const deadline = Date.now() + 10000;
        while (!fs.existsSync(${JSON.stringify(start)})) {
          if (Date.now() > deadline) throw new Error('start signal missing');
          pause(5);
        }
        engine.worktrees.adoptWorktree({ agentId: ${JSON.stringify(agentId)}, path: ${JSON.stringify(linked)}, explicit: true });
        console.log('adopted');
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
  const pending = [run('alpha'), run('beta')];
  const started = Date.now();
  while (fs.readdirSync(readyDir).length < 2) {
    if (Date.now() - started > 15000) break;
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  expect(fs.readdirSync(readyDir).sort(), `ready after ${Date.now() - started}ms`).toEqual(['alpha', 'beta']);
  fs.writeFileSync(start, 'go\n');
  const texts = await Promise.all(pending);
  const detail = texts.join('\n---\n');
  const engine = new KithEngine(repo);
  try {
    const owners = engine.coordDb.db.prepare('SELECT agent_id FROM worktree_registrations').all() as Array<{ agent_id: string }>;
    expect(owners, detail).toHaveLength(1);
  } finally { engine.close(); }
  expect(texts.filter(text => text.includes('adopted')), detail).toHaveLength(1);
  expect(texts.filter(text => text.includes('already registered')), detail).toHaveLength(1);
});
