import { createHash } from 'node:crypto';
import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { afterEach, expect, it } from 'vitest';
import { doctorReport } from '../src/cli/doctor.js';
import { KithEngine, readCoordinationState } from '../src/index.js';

const cli = path.resolve('dist/cli/index.js');
const temps: string[] = [];
afterEach(() => {
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

function sha256(file: string): string {
  return createHash('sha256').update(fs.readFileSync(file)).digest('hex');
}

function gitInit(root: string): void {
  execFileSync('git', ['init', '-b', 'main'], { cwd: root, stdio: 'ignore' });
  execFileSync('git', ['config', 'user.email', 'test@example.invalid'], { cwd: root, stdio: 'ignore' });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd: root, stdio: 'ignore' });
}

function plainEnv(extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined && !key.startsWith('KITH_')) env[key] = value;
  }
  return { ...env, ...extra };
}

function observeNames(): string[] {
  return fs.readdirSync(os.tmpdir()).filter((name) => /^kith-observe-[A-Za-z0-9]+$/.test(name));
}

function checkpointTruncate(file: string): void {
  const db = new DatabaseSync(file);
  try { db.exec('PRAGMA wal_checkpoint(TRUNCATE)'); }
  finally { db.close(); }
  fs.rmSync(`${file}-wal`, { force: true });
  fs.rmSync(`${file}-shm`, { force: true });
}

function readEpoch(file: string): number {
  const db = new DatabaseSync(file, { readOnly: true });
  try {
    return Number((db.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value);
  } finally { db.close(); }
}

/** A checkpointed Kith database with a copied older WAL planted beside the newer main file. */
function plantStaleWal(): { root: string; db: string; newerEpoch: number; walBytes: Buffer } {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-stale-wal-'));
  temps.push(root);
  gitInit(root);
  const engine = new KithEngine(root);
  engine.fencing.registerAgent({ id: 'owner' });
  for (let i = 0; i < 6; i++) engine.locks.acquireLocks({ agentId: 'owner', patterns: [`old-${i}.ts`], lockType: 'file' });
  const db = engine.coordDb.dbPath;
  engine.close();
  checkpointTruncate(db);
  const base = path.join(root, 'base.db');
  fs.copyFileSync(db, base);

  const newer = new KithEngine(root);
  newer.fencing.registerAgent({ id: 'later' });
  const acquired = newer.locks.acquireLocks({ agentId: 'later', patterns: ['keep-newer.ts'], lockType: 'file' });
  expect(acquired.ok).toBe(true);
  newer.close();
  checkpointTruncate(db);
  const newerEpoch = readEpoch(db);

  const oldPath = path.join(root, 'old.db');
  fs.copyFileSync(base, oldPath);
  const old = new DatabaseSync(oldPath);
  try {
    const current = Number((old.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value);
    old.exec('BEGIN IMMEDIATE');
    old.prepare("UPDATE meta SET value=? WHERE key='fencing_epoch'").run(String(current + 1));
    old.exec('COMMIT');
    const walBytes = fs.readFileSync(`${oldPath}-wal`);
    fs.writeFileSync(`${db}-wal`, walBytes);
    fs.writeFileSync(path.join(path.dirname(db), 'state (1).db-wal'), walBytes);
    return { root, db, newerEpoch, walBytes };
  } finally { old.close(); }
}

function runCli(root: string, args: string[], env: NodeJS.ProcessEnv = plainEnv(), input = ''): ReturnType<typeof spawnSync> {
  return spawnSync(process.execPath, [cli, ...args], { cwd: root, env, input, encoding: 'utf8' });
}

it('does not block a Bash hook when a stale WAL regresses the fencing counter', () => {
  const { root, db, newerEpoch } = plantStaleWal();
  const probe = new DatabaseSync(db, { readOnly: true });
  let message = '';
  try {
    probe.exec('BEGIN');
    const epoch = Number((probe.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value);
    const token = (probe.prepare('SELECT max(fencing_token) AS token FROM locks').get() as { token: number }).token;
    expect(epoch).toBeLessThan(newerEpoch);
    expect(token).toBeGreaterThan(epoch);
  } catch (error) {
    message = error instanceof Error ? error.message : String(error);
  } finally { probe.close(); }
  expect(message === '' || /malformed|fencing/i.test(message)).toBe(true);

  const before = new Set(observeNames());
  const result = runCli(root, ['hook', 'pre', '--client', 'claude', '--auto'], plainEnv(), JSON.stringify({
    session_id: 'sess-stale',
    cwd: root,
    tool_name: 'Bash',
    tool_input: { command: 'echo hello' },
  }));
  const output = `${result.stdout}\n${result.stderr}`;
  expect(result.status, output).toBe(0);
  expect(output).toMatch(/kith doctor/);
  expect(output).not.toMatch(/so it was blocked/i);
  expect(observeNames().filter((name) => !before.has(name))).toEqual([]);

  const doctor = doctorReport(root, root);
  const wal = doctor.checks.find((check) => check.name === 'wal-sidecars');
  expect(wal?.ok).toBe(false);
  expect(wal?.detail).toMatch(/kith repair/);
  expect(wal?.detail).toMatch(/stale|older/i);
  expect(observeNames().filter((name) => !before.has(name))).toEqual([]);
  expect(readCoordinationState(root).state).toBe('unavailable');
  expect(observeNames().filter((name) => !before.has(name))).toEqual([]);
});

it('still blocks a genuine file conflict', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-conflict-'));
  temps.push(root);
  fs.writeFileSync(path.join(root, 'protected.ts'), 'export const original = 1;\n');
  const engine = new KithEngine(root);
  try {
    engine.fencing.registerAgent({ id: 'owner' });
    engine.fencing.registerAgent({ id: 'worker' });
    engine.locks.acquireLocks({ agentId: 'owner', patterns: ['protected.ts'], lockType: 'file' });
    const session = engine.fencing.sessionEnvironment('worker');
    const result = runCli(root, ['hook', 'pre', '--client', 'claude', '--agent', 'worker', '--tool', 'Edit', '--file', 'protected.ts'], plainEnv({
      KITH_AGENT_ID: String(session.KITH_AGENT_ID),
      KITH_SESSION_TOKEN: String(session.KITH_SESSION_TOKEN),
    }));
    expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(2);
    expect(`${result.stdout}\n${result.stderr}`).toMatch(/LOCK GUARD|conflict/i);
  } finally { engine.close(); }
});

it('turns hooks off for the process when KITH_HOOKS=off', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-hooks-off-'));
  temps.push(root);
  fs.writeFileSync(path.join(root, 'protected.ts'), 'export const original = 1;\n');
  const engine = new KithEngine(root);
  try {
    engine.fencing.registerAgent({ id: 'owner' });
    engine.fencing.registerAgent({ id: 'worker' });
    engine.locks.acquireLocks({ agentId: 'owner', patterns: ['protected.ts'], lockType: 'file' });
    const session = engine.fencing.sessionEnvironment('worker');
    const result = runCli(root, ['hook', 'pre', '--client', 'claude', '--agent', 'worker', '--tool', 'Edit', '--file', 'protected.ts'], plainEnv({
      KITH_AGENT_ID: String(session.KITH_AGENT_ID),
      KITH_SESSION_TOKEN: String(session.KITH_SESSION_TOKEN),
      KITH_HOOKS: 'off',
    }));
    expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
    expect(`${result.stdout}\n${result.stderr}`).not.toMatch(/LOCK GUARD/);
    expect(engine.locks.listLocks().some((lock) => lock.pattern === 'protected.ts' && lock.owner_agent_id === 'owner')).toBe(true);
  } finally { engine.close(); }
});

it('backs up a stale WAL and moves it aside without losing the newer main file', () => {
  const { root, db, newerEpoch, walBytes } = plantStaleWal();
  const mainHash = sha256(db);
  const before = new Set(observeNames());
  const result = runCli(root, ['repair', '--json']);
  expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
  const report = JSON.parse(result.stdout) as {
    action: string; backupDir?: string; asideDir?: string; moved: string[]; kept: string[];
  };
  expect(report.action).toBe('moved-sidecars');
  expect(report.moved).toEqual(expect.arrayContaining(['state.db-wal', 'state (1).db-wal']));
  expect(report.backupDir && fs.existsSync(path.join(report.backupDir, 'state.db-wal'))).toBe(true);
  expect(fs.readFileSync(path.join(report.backupDir!, 'state.db-wal'))).toEqual(walBytes);
  expect(fs.readFileSync(path.join(report.backupDir!, 'state (1).db-wal'))).toEqual(walBytes);
  expect(fs.existsSync(`${db}-wal`)).toBe(false);
  expect(fs.existsSync(path.join(path.dirname(db), 'state (1).db-wal'))).toBe(false);
  expect(report.asideDir && fs.readFileSync(path.join(report.asideDir, 'state.db-wal'))).toEqual(walBytes);
  expect(sha256(db)).toBe(mainHash);
  const opened = new KithEngine(root);
  try {
    expect(opened.coordDb.currentFencingEpoch()).toBe(newerEpoch);
    expect(opened.locks.listLocks().some((lock) => lock.pattern === 'keep-newer.ts')).toBe(true);
  } finally { opened.close(); }
  expect(observeNames().filter((name) => !before.has(name))).toEqual([]);
});

it('preserves a backup and does not discard a WAL that holds newer data', () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-newer-wal-'));
  temps.push(root);
  gitInit(root);
  const engine = new KithEngine(root);
  engine.fencing.registerAgent({ id: 'owner' });
  engine.locks.acquireLocks({ agentId: 'owner', patterns: ['kept.ts'], lockType: 'file' });
  const db = engine.coordDb.dbPath;
  engine.close();
  checkpointTruncate(db);
  const raw = new DatabaseSync(db);
  const newerEpoch = Number((raw.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value) + 1;
  raw.exec('BEGIN IMMEDIATE');
  raw.prepare("UPDATE meta SET value=? WHERE key='fencing_epoch'").run(String(newerEpoch));
  raw.prepare('INSERT INTO events (timestamp, agent_id, event_type, payload_json) VALUES (?, ?, ?, ?)').run(1, 'owner', 'note', 'precious-wal-only');
  raw.exec('COMMIT');
  // Closing the last connection can checkpoint. Keep the stopped pair where the new row exists only in the WAL.
  const mainBefore = fs.readFileSync(db);
  const walBefore = fs.readFileSync(`${db}-wal`);
  raw.close();
  fs.writeFileSync(db, mainBefore);
  fs.writeFileSync(`${db}-wal`, walBefore);
  fs.rmSync(`${db}-shm`, { force: true });
  const walHash = sha256(`${db}-wal`);
  const alone = path.join(root, 'alone.db');
  fs.writeFileSync(alone, mainBefore);
  const aloneDb = new DatabaseSync(alone, { readOnly: true });
  const aloneHasPrecious = Boolean(aloneDb.prepare("SELECT 1 FROM events WHERE payload_json='precious-wal-only'").get());
  aloneDb.close();
  expect(aloneHasPrecious).toBe(false);
  const mainHash = sha256(db);

  const result = runCli(root, ['repair', '--json']);
  expect(result.status, `${result.stdout}\n${result.stderr}`).toBe(0);
  const report = JSON.parse(result.stdout) as { action: string; backupDir?: string; moved: string[] };
  expect(report.action).not.toBe('moved-sidecars');
  expect(report.moved).not.toContain('state.db-wal');
  expect(fs.existsSync(`${db}-wal`)).toBe(true);
  expect(sha256(db)).toBe(mainHash);
  expect(sha256(`${db}-wal`)).toBe(walHash);
  expect(report.backupDir && sha256(path.join(report.backupDir, 'state.db-wal'))).toBe(walHash);
  const check = new DatabaseSync(db, { readOnly: true });
  try {
    expect((check.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string }).value).toBe(String(newerEpoch));
    expect(check.prepare("SELECT payload_json FROM events WHERE payload_json='precious-wal-only'").get()).toEqual({ payload_json: 'precious-wal-only' });
  } finally { check.close(); }
});

it('refuses to repair while another process has the database open', () => {
  const { root, db, walBytes } = plantStaleWal();
  const holder = new DatabaseSync(db);
  try {
    holder.prepare('SELECT 1').get();
    const result = runCli(root, ['repair', '--json']);
    expect(result.status, `${result.stdout}\n${result.stderr}`).not.toBe(0);
    const report = JSON.parse(result.stdout) as { action: string; moved: string[] };
    expect(report.action).toBe('refused');
    expect(report.moved).toEqual([]);
    expect(fs.readFileSync(`${db}-wal`)).toEqual(walBytes);
  } finally { holder.close(); }
});

it('prints repair in help', () => {
  const result = execFileSync(process.execPath, [cli, 'help', 'repair'], { encoding: 'utf8' });
  expect(result).toMatch(/kith repair/);
  expect(result).toMatch(/KITH_HOOKS=off/);
});
