import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';
import { canonicalGitPath } from '../src/core/shadow-git.js';

const nfc = 'docs/caf\u00e9.ts';
const nfd = 'docs/cafe\u0301.ts';
const quoted = '"docs/caf\\303\\251.ts"';
const temps: string[] = [];
const savedConfig = {
  count: process.env.GIT_CONFIG_COUNT,
  key: process.env.GIT_CONFIG_KEY_0,
  value: process.env.GIT_CONFIG_VALUE_0,
};

afterEach(() => {
  if (savedConfig.count === undefined) delete process.env.GIT_CONFIG_COUNT;
  else process.env.GIT_CONFIG_COUNT = savedConfig.count;
  if (savedConfig.key === undefined) delete process.env.GIT_CONFIG_KEY_0;
  else process.env.GIT_CONFIG_KEY_0 = savedConfig.key;
  if (savedConfig.value === undefined) delete process.env.GIT_CONFIG_VALUE_0;
  else process.env.GIT_CONFIG_VALUE_0 = savedConfig.value;
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

it('decodes Git octal path quoting and composes Unicode', () => {
  expect(canonicalGitPath(quoted)).toBe(nfc);
  expect(canonicalGitPath(nfd)).toBe(nfc);
  expect(canonicalGitPath('"quote\\"me.ts"')).toBe('quote"me.ts');
  expect(canonicalGitPath(nfc)).toBe(nfc);
});

it('records one NFC path when quotePath is on and the edit used NFD', () => {
  delete process.env.GIT_CONFIG_COUNT;
  delete process.env.GIT_CONFIG_KEY_0;
  delete process.env.GIT_CONFIG_VALUE_0;
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-utf8-'));
  temps.push(root);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: root, encoding: 'utf8' });
  git('init');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  git('config', 'core.quotePath', 'true');
  fs.mkdirSync(path.join(root, 'docs'));
  fs.writeFileSync(path.join(root, ...nfc.split('/')), 'export const cafe = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  expect(git('-c', 'core.quotePath=true', 'ls-files')).toContain('\\303\\251');

  const engine = new KithEngine(root);
  try {
    engine.fencing.registerAgent({ id: 'nfc' });
    engine.fencing.registerAgent({ id: 'nfd' });
    engine.processPostFileEdit({ agentId: 'nfd', filePath: nfd, content: 'export const cafe = 2;\n' });
    const edited = engine.fencing.getAgent('nfd')!.shadow_tree_sha!;
    const listed = git('ls-tree', '-z', '-r', edited);
    expect(listed).toContain(nfc);
    expect(listed).not.toContain('\\303');
    expect(git('cat-file', 'blob', git('rev-parse', `${edited}:${nfc}`).trim())).toBe('export const cafe = 2;\n');

    const conflict = engine.processPostFileEdit({ agentId: 'nfc', filePath: nfc, content: 'export const cafe = 3;\n' });
    expect(conflict.dirtyMergeConflicts.map((row) => row.file_path)).toEqual([nfc]);
    expect(engine.shadowGit.listConflicts().map((row) => row.file_path)).toEqual([nfc]);
  } finally { engine.close(); }
});
