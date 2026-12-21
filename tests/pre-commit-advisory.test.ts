import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';

const cli = path.resolve('dist/cli/index.js');
let root: string;
let engine: KithEngine | undefined;
const git = (...args: string[]) => execFileSync('git', args, { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();

beforeEach(() => {
  root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-precommit-')));
  git('init', '-b', 'main');
  git('config', 'user.email', 't@example.test');
  git('config', 'user.name', 'T');
  fs.writeFileSync(path.join(root, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(root, 'src'), { recursive: true });
  fs.writeFileSync(path.join(root, 'src/claimed.ts'), 'export const a = 1;\n');
  fs.writeFileSync(path.join(root, 'src/free.ts'), 'export const b = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
});
afterEach(() => { try { engine?.close(); } catch { /* Already closed. */ } engine = undefined; fs.rmSync(root, { recursive: true, force: true }); });

const plainEnv = () => Object.fromEntries(Object.entries(process.env).filter(([key, value]) => value !== undefined && !key.startsWith('KITH_'))) as Record<string, string>;
const hook = (args: string[] = []) => spawnSync(process.execPath, [cli, 'hook', 'pre-commit', ...args], { cwd: root, env: plainEnv(), encoding: 'utf8' });
const stage = (file: string, content: string) => {
  fs.writeFileSync(path.join(root, file), content);
  git('add', file);
};

describe('pre-commit advisory for unidentified committers', () => {
  it('warns on stderr without blocking when staged files overlap a live claim', () => {
    engine = new KithEngine(root);
    engine.fencing.registerAgent({ id: 'alpha', client: 'test' });
    engine.locks.acquireLocks({ agentId: 'alpha', patterns: ['src/claimed.ts'] });
    stage('src/claimed.ts', 'export const a = 2;\n');

    const res = hook();
    expect(res.status).toBe(0);
    expect(res.stderr).toContain('advisory');
    expect(res.stderr).toContain('src/claimed.ts');
    expect(res.stderr).toContain('alpha');
  });

  it('stays silent for files outside every claim and for enforcement off', () => {
    engine = new KithEngine(root);
    engine.fencing.registerAgent({ id: 'alpha', client: 'test' });
    engine.locks.acquireLocks({ agentId: 'alpha', patterns: ['src/claimed.ts'] });
    stage('src/free.ts', 'export const b = 2;\n');
    expect(hook().stderr).not.toContain('advisory');

    stage('src/claimed.ts', 'export const a = 2;\n');
    const off = hook(['--enforcement', 'off']);
    expect(off.status).toBe(0);
    expect(off.stderr).not.toContain('advisory');
  });

  it('does not claim truncation when extra staged files are unclaimed, and truncates only past 5 overlaps', () => {
    engine = new KithEngine(root);
    engine.fencing.registerAgent({ id: 'alpha', client: 'test' });
    engine.locks.acquireLocks({ agentId: 'alpha', patterns: ['src/claimed.ts', 'src/many/**'] });
    stage('src/claimed.ts', 'export const a = 2;\n');
    stage('src/free.ts', 'export const b = 2;\n');

    const singleHit = hook();
    expect(singleHit.status).toBe(0);
    expect(singleHit.stderr).toContain('src/claimed.ts');
    expect(singleHit.stderr).not.toContain('(list truncated)');

    fs.mkdirSync(path.join(root, 'src/many'), { recursive: true });
    for (let i = 1; i <= 5; i++) stage(`src/many/f${i}.ts`, `export const x${i} = ${i};\n`);
    const manyHits = hook();
    expect(manyHits.status).toBe(0);
    expect(manyHits.stderr).toContain('(list truncated)');
  });

  it('does nothing in a repository without coordination state', () => {
    const res = hook();
    expect(res.status).toBe(0);
    expect(res.stderr).not.toContain('advisory');
  });
});
