import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { afterEach, expect, it } from 'vitest';
import { KithEngine, readCoordinationState } from '../src/index.js';
import {
  KITH_TEMP_OWNER_FILE, OBSERVE_TEMP_MAX_AGE_MS, createOwnedTempDir, removeOwnedTempDir,
  snapshotCoordinationDatabase, sweepStaleKithTempDirs, withOwnedTempDir,
} from '../src/core/temp-dirs.js';

const scratchDirs: string[] = [];
afterEach(() => {
  for (const dir of scratchDirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function ownedNames(): string[] {
  return fs.readdirSync(os.tmpdir()).filter((name) => /^kith-observe-[A-Za-z0-9]+$/.test(name) || /^kith-merge-probe-[A-Za-z0-9]+$/.test(name));
}

function age(dir: string, ms: number): void {
  const when = new Date(Date.now() - ms);
  fs.utimesSync(dir, when, when);
}

function git(cwd: string, ...args: string[]): void {
  execFileSync('git', args, { cwd, stdio: 'ignore' });
}

async function waitForText(file: string): Promise<string> {
  const deadline = Date.now() + 10_000;
  while (Date.now() < deadline) {
    if (fs.existsSync(file)) {
      const text = fs.readFileSync(file, 'utf8').trim();
      if (text) return text;
    }
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
  throw new Error(`timed out waiting for ${file}`);
}

function runChild(mode: string): Promise<{ code: number | null; dir: string; stderr: string }> {
  const resultFile = path.join(os.tmpdir(), `kith-temp-result-${process.pid}-${Date.now()}-${mode}`);
  scratchDirs.push(resultFile);
  const child = spawn(process.execPath, [path.resolve('tests/observe-temp-child.mjs')], {
    cwd: path.resolve('.'),
    env: { ...process.env, KITH_TEMP_MODE: mode, KITH_TEMP_RESULT: resultFile },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  child.stderr.setEncoding('utf8');
  child.stderr.on('data', (chunk) => { stderr += chunk; });
  const exited = new Promise<number | null>((resolve) => child.on('exit', resolve));
  return waitForText(resultFile).then(async (dir) => {
    if (mode === 'signal') child.kill('SIGTERM');
    const code = await Promise.race([
      exited,
      new Promise<never>((_, reject) => setTimeout(() => {
        child.kill('SIGKILL');
        reject(new Error(`child did not exit\n${stderr}`));
      }, 10_000)),
    ]);
    return { code, dir, stderr };
  });
}

it('removes an owned temp dir after success and after a thrown error', () => {
  let kept = '';
  const value = withOwnedTempDir('kith-observe-', (dir) => {
    kept = dir;
    fs.writeFileSync(path.join(dir, 'note'), 'ok');
    return 'done';
  });
  expect(value).toBe('done');
  expect(fs.existsSync(kept)).toBe(false);

  let failed = '';
  expect(() => withOwnedTempDir('kith-observe-', (dir) => {
    failed = dir;
    throw new Error('boom');
  })).toThrow('boom');
  expect(failed).not.toBe('');
  expect(fs.existsSync(failed)).toBe(false);
});

it('removes the observe dir when the process exits or is killed, including on a thrown error', async () => {
  const exited = await runChild('exit');
  expect(exited.code, exited.stderr).toBe(1);
  expect(fs.existsSync(exited.dir)).toBe(false);

  const thrown = await runChild('throw');
  expect(thrown.code, thrown.stderr).toBe(1);
  expect(fs.existsSync(thrown.dir)).toBe(false);

  const killed = await runChild('signal');
  expect(killed.code, killed.stderr).toBe(143);
  expect(fs.existsSync(killed.dir)).toBe(false);
});

it('sweeps stale kith-observe and merge-probe dirs and keeps fresh or live ones', () => {
  const stale = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-'));
  const fresh = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-'));
  const probe = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-merge-probe-'));
  const other = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-empty-'));
  const live = createOwnedTempDir('kith-observe-');
  scratchDirs.push(stale, fresh, probe, other, live);
  age(stale, OBSERVE_TEMP_MAX_AGE_MS + 60_000);
  age(probe, OBSERVE_TEMP_MAX_AGE_MS + 60_000);
  age(other, OBSERVE_TEMP_MAX_AGE_MS + 60_000);
  const markerPath = path.join(live, KITH_TEMP_OWNER_FILE);
  const marker = JSON.parse(fs.readFileSync(markerPath, 'utf8')) as { createdAt: number };
  marker.createdAt = Date.now() - OBSERVE_TEMP_MAX_AGE_MS - 60_000;
  fs.writeFileSync(markerPath, JSON.stringify(marker));
  age(live, OBSERVE_TEMP_MAX_AGE_MS + 60_000);

  const removed = sweepStaleKithTempDirs(os.tmpdir(), { now: Date.now() });
  expect(removed).toBeGreaterThanOrEqual(2);
  expect(fs.existsSync(stale)).toBe(false);
  expect(fs.existsSync(probe)).toBe(false);
  expect(fs.existsSync(fresh)).toBe(true);
  expect(fs.existsSync(other)).toBe(true);
  expect(fs.existsSync(live)).toBe(true);

  removeOwnedTempDir(live);
  expect(fs.existsSync(live)).toBe(false);
  const deadMarker = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-'));
  scratchDirs.push(deadMarker);
  fs.writeFileSync(path.join(deadMarker, KITH_TEMP_OWNER_FILE), JSON.stringify({
    pid: 2_147_483_646, startTime: 'not-a-live-start', createdAt: Date.now() - OBSERVE_TEMP_MAX_AGE_MS - 60_000,
  }));
  age(deadMarker, OBSERVE_TEMP_MAX_AGE_MS + 60_000);
  sweepStaleKithTempDirs(os.tmpdir(), { now: Date.now() });
  expect(fs.existsSync(deadMarker)).toBe(false);
  expect(fs.existsSync(fresh)).toBe(true);

  const abandoned = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-'));
  scratchDirs.push(abandoned);
  fs.writeFileSync(path.join(abandoned, KITH_TEMP_OWNER_FILE), JSON.stringify({
    pid: -1, startTime: null, createdAt: Date.now(),
  }));
  sweepStaleKithTempDirs(os.tmpdir(), { now: Date.now() });
  expect(fs.existsSync(abandoned)).toBe(false);
  expect(fs.existsSync(fresh)).toBe(true);

  const garbled = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-'));
  scratchDirs.push(garbled);
  fs.writeFileSync(path.join(garbled, KITH_TEMP_OWNER_FILE), JSON.stringify({ pid: 'nope', createdAt: Date.now() }));
  sweepStaleKithTempDirs(os.tmpdir(), { now: Date.now() });
  expect(fs.existsSync(garbled)).toBe(true);
});

it('compacts a checkpoint-blocked WAL instead of keeping a second full copy', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-src-'));
  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-out-'));
  scratchDirs.push(root, scratch);
  const dbPath = path.join(root, 'state.db');
  const writer = new DatabaseSync(dbPath);
  writer.exec("PRAGMA journal_mode=WAL; CREATE TABLE t(id INTEGER PRIMARY KEY, payload TEXT); INSERT INTO t(payload) VALUES ('seed');");
  const reader = new DatabaseSync(dbPath, { readOnly: true });
  reader.exec('BEGIN');
  reader.prepare('SELECT payload FROM t').get();
  const update = writer.prepare('UPDATE t SET payload=? WHERE id=1');
  for (let i = 0; i < 400; i++) {
    writer.exec('BEGIN');
    update.run(`${'v'.repeat(20_000)}${i}`);
    writer.exec('COMMIT');
  }
  const walSize = fs.statSync(`${dbPath}-wal`).size;
  expect(walSize).toBeGreaterThan(1_000_000);
  const sourceBytes = [dbPath, `${dbPath}-wal`, `${dbPath}-shm`].map((file) => fs.readFileSync(file));

  snapshotCoordinationDatabase(dbPath, scratch);

  const snapshotFiles = fs.readdirSync(scratch);
  const snapshotBytes = snapshotFiles.reduce((sum, name) => sum + fs.statSync(path.join(scratch, name)).size, 0);
  expect(snapshotBytes).toBeLessThan(walSize / 4);
  expect(snapshotFiles.some((name) => name.endsWith('-wal'))).toBe(false);
  const snap = new DatabaseSync(path.join(scratch, 'state.db'), { readOnly: true });
  const payload = String((snap.prepare('SELECT payload FROM t').get() as { payload: string }).payload);
  snap.close();
  expect(payload.endsWith('399')).toBe(true);
  [dbPath, `${dbPath}-wal`, `${dbPath}-shm`].forEach((file, index) => {
    expect(fs.readFileSync(file).equals(sourceBytes[index])).toBe(true);
  });
  reader.close();
  writer.close();
});

it('skips WAL VACUUM INTO when compactWal is disabled or when base DB outweighs the WAL', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-large-src-'));
  const scratchA = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-large-a-'));
  const scratchB = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-large-b-'));
  scratchDirs.push(root, scratchA, scratchB);
  const dbPath = path.join(root, 'state.db');
  const writer = new DatabaseSync(dbPath);
  writer.exec('PRAGMA journal_mode=WAL; CREATE TABLE t(id INTEGER PRIMARY KEY, payload TEXT);');
  const insert = writer.prepare('INSERT INTO t(payload) VALUES (?)');
  writer.exec('BEGIN');
  for (let i = 0; i < 80; i++) {
    insert.run('b'.repeat(30_000));
  }
  writer.exec('COMMIT');
  writer.exec('PRAGMA wal_checkpoint(TRUNCATE);');

  const reader = new DatabaseSync(dbPath, { readOnly: true });
  reader.exec('BEGIN');
  reader.prepare('SELECT count(*) FROM t').get();
  writer.exec('BEGIN');
  for (let i = 0; i < 40; i++) {
    insert.run('w'.repeat(30_000));
  }
  writer.exec('COMMIT');

  const dbSize = fs.statSync(dbPath).size;
  const walSize = fs.statSync(`${dbPath}-wal`).size;
  expect(dbSize).toBeGreaterThan(walSize);
  expect(walSize).toBeGreaterThan(1_000_000);

  snapshotCoordinationDatabase(dbPath, scratchA);
  expect(fs.existsSync(path.join(scratchA, 'state.db-wal'))).toBe(true);

  snapshotCoordinationDatabase(dbPath, scratchB, { compactWal: false });
  expect(fs.existsSync(path.join(scratchB, 'state.db-wal'))).toBe(true);

  reader.close();
  writer.close();
});

it('leaves no observe dir after a successful or failed coordination read', () => {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-observe-repo-')));
  scratchDirs.push(root);
  git(root, 'init');
  git(root, 'config', 'user.name', 'Test');
  git(root, 'config', 'user.email', 'test@example.test');
  fs.writeFileSync(path.join(root, 'a.txt'), 'a\n');
  git(root, 'add', '.');
  git(root, 'commit', '-m', 'seed');
  const engine = new KithEngine(root);
  try {
    engine.fencing.registerAgent({ id: 'a' });
    const before = new Set(ownedNames());
    expect(readCoordinationState(root).state).toBe('ready');
    expect(ownedNames().filter((name) => !before.has(name))).toEqual([]);

    engine.coordDb.db.prepare("UPDATE meta SET value='999' WHERE key='schema_version'").run();
    const failed = readCoordinationState(root);
    expect(failed.state).toBe('unavailable');
    expect(ownedNames().filter((name) => !before.has(name))).toEqual([]);
  } finally {
    engine.close();
  }
});
