import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { ignoredPaths, isIgnoredPath } from '../src/core/git-ignore.js';

const temps: string[] = [];
afterEach(() => {
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function initRepo(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-ignore-literal-'));
  temps.push(dir);
  const git = (...args: string[]) => execFileSync('git', args, { cwd: dir, stdio: 'ignore' });
  git('init', '-b', 'main');
  git('config', 'user.email', 'test@example.invalid');
  git('config', 'user.name', 'Test');
  fs.writeFileSync(path.join(dir, '.gitignore'), '*.log\n');
  fs.writeFileSync(path.join(dir, 'keep.ts'), 'export const keep = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
  return dir;
}

it('asks git about ignored filenames that contain glob characters', () => {
  const root = initRepo();
  const ignored = ignoredPaths(root, ['trace[1].log', 'src/[id]/page.ts', 'keep.ts', 'notes.log']);
  expect(ignored.has('trace[1].log')).toBe(true);
  expect(ignored.has('notes.log')).toBe(true);
  expect(ignored.has('src/[id]/page.ts')).toBe(false);
  expect(ignored.has('keep.ts')).toBe(false);
  expect(isIgnoredPath(root, 'trace[1].log')).toBe(true);
  expect(isIgnoredPath(root, 'src/[id]/page.ts')).toBe(false);
});
