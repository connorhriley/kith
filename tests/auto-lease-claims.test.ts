import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { KithEngine } from '../src/index.js';
import { FencingAndAgentManager } from '../src/core/fencing.js';

let temp: string;
const engines: KithEngine[] = [];

beforeEach(() => {
  temp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-auto-lease-')));
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  fs.rmSync(temp, { recursive: true, force: true });
});

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', args, { cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
}

function initRepo(): string {
  const dir = path.join(temp, 'repo');
  fs.mkdirSync(dir, { recursive: true });
  git(dir, 'init', '-b', 'main');
  git(dir, 'config', 'user.email', 'test@example.invalid');
  git(dir, 'config', 'user.name', 'Test');
  fs.writeFileSync(path.join(dir, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(dir, 'src'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'src/file.ts'), 'export const value = 1;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
  return dir;
}

function activeOwners(engine: KithEngine): string[] {
  const now = Date.now();
  return (engine.coordDb.db.prepare(
    'SELECT owner_agent_id FROM locks WHERE expires_at > ? ORDER BY owner_agent_id'
  ).all(now) as Array<{ owner_agent_id: string }>).map((row) => row.owner_agent_id);
}

describe('live auto-session claims', () => {
  it('renews a lock that lapsed together with the auto-session when the process is still alive', () => {
    const engine = new KithEngine(initRepo());
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'auto-holder' });
    engine.fencing.registerAgent({ id: 'other' });
    expect(engine.locks.acquireLocks({
      agentId: 'auto-holder', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(true);
    const past = Date.now() - 1000;
    engine.coordDb.db.prepare('UPDATE locks SET expires_at=? WHERE owner_agent_id=?').run(past, 'auto-holder');
    engine.coordDb.db.prepare('UPDATE agents SET lease_expires_at=? WHERE id=?').run(past, 'auto-holder');

    engine.fencing.heartbeat('auto-holder');

    expect(activeOwners(engine)).toEqual(['auto-holder']);
    expect(engine.locks.acquireLocks({
      agentId: 'other', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(false);
  });

  it('does not bring an expired auto lock back after another agent has acquired it', () => {
    const engine = new KithEngine(initRepo());
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'auto-holder' });
    engine.fencing.registerAgent({ id: 'other' });
    expect(engine.locks.acquireLocks({
      agentId: 'auto-holder', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(true);
    const past = Date.now() - 1000;
    engine.coordDb.db.prepare('UPDATE locks SET expires_at=? WHERE owner_agent_id=?').run(past, 'auto-holder');
    expect(engine.locks.acquireLocks({
      agentId: 'other', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(true);

    engine.coordDb.db.prepare('UPDATE agents SET lease_expires_at=? WHERE id=?').run(past, 'auto-holder');
    engine.fencing.reapDeadAgents();

    expect(activeOwners(engine)).toEqual(['other']);
    expect(engine.fencing.getAgent('auto-holder')?.status).toBe('active');
  });

  it('leaves a lock expired when it timed out while the auto-session lease was still valid', () => {
    const engine = new KithEngine(initRepo());
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'auto-holder' });
    engine.fencing.registerAgent({ id: 'other' });
    expect(engine.locks.acquireLocks({
      agentId: 'auto-holder', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(true);
    const now = Date.now();
    engine.coordDb.db.prepare('UPDATE locks SET expires_at=? WHERE owner_agent_id=?').run(now - 10_000, 'auto-holder');
    engine.coordDb.db.prepare('UPDATE agents SET lease_expires_at=? WHERE id=?').run(now + 60_000, 'auto-holder');

    engine.fencing.heartbeat('auto-holder');

    expect(activeOwners(engine)).toEqual([]);
    expect(engine.locks.acquireLocks({
      agentId: 'other', patterns: ['src/file.ts'], lockType: 'file',
    }).ok).toBe(true);
  });

  it('keeps conflict rows when reap extends a live auto-session whose lease just lapsed', () => {
    const engine = new KithEngine(initRepo());
    engines.push(engine);
    engine.fencing.registerAgent({ id: 'auto-a' });
    const now = Date.now();
    engine.coordDb.db.prepare(
      `INSERT INTO conflicts (id, agent_a, agent_b, file_path, severity, details_json, detected_at)
       VALUES ('c-live', 'auto-a', 'peer', 'src/file.ts', 'text_conflict', '{}', ?)`
    ).run(now);
    engine.coordDb.db.prepare('UPDATE agents SET lease_expires_at=? WHERE id=?').run(now - 1, 'auto-a');

    engine.fencing.reapDeadAgents();

    const remaining = engine.coordDb.db.prepare('SELECT id FROM conflicts WHERE id=?').get('c-live');
    expect(remaining).toBeTruthy();
    const agent = engine.fencing.getAgent('auto-a');
    expect(agent?.status).toBe('active');
    expect(agent!.lease_expires_at).toBeGreaterThan(now);
  });

  it('treats a reused pid as a different process once the cached start time is stale', async () => {
    const start = FencingAndAgentManager.getProcessStartTime(process.pid);
    expect(start).toBeTruthy();
    await new Promise((resolve) => setTimeout(resolve, 300));
    vi.spyOn(FencingAndAgentManager, 'getProcessStartTime').mockReturnValue('replaced-start');
    expect(FencingAndAgentManager.isProcessAlive(process.pid, start!)).toBe(false);
  });

  it('does not let a late start-time refresh restore a replaced process', () => {
    const start = FencingAndAgentManager.getProcessStartTime(process.pid);
    expect(start).toBeTruthy();
    const internal = FencingAndAgentManager as unknown as {
      applyRecheck(pid: number, generation: number, start: string | null): void;
      confirmedStarts: Map<number, { start: string; at: number; generation: number }>;
    };
    const observed = internal.confirmedStarts.get(process.pid);
    expect(observed).toBeTruthy();
    internal.confirmedStarts.set(process.pid, {
      start: 'newer-start', at: Date.now(), generation: observed!.generation + 1,
    });
    internal.applyRecheck(process.pid, observed!.generation, start);
    expect(internal.confirmedStarts.get(process.pid)?.start).toBe('newer-start');
    vi.spyOn(FencingAndAgentManager, 'getProcessStartTime').mockReturnValue('newer-start');
    expect(FencingAndAgentManager.isProcessAlive(process.pid, start!)).toBe(false);
  });

  it('does not treat a Linux zombie as a live auto-session owner', () => {
    if (process.platform !== 'linux') return;
    const start = FencingAndAgentManager.getProcessStartTime(process.pid);
    expect(start).toBeTruthy();
    const original = fs.readFileSync;
    vi.spyOn(fs, 'readFileSync').mockImplementation(((file: fs.PathOrFileDescriptor, ...args: unknown[]) => {
      if (file === `/proc/${process.pid}/stat`) return '1 (zombie) Z 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 0';
      return original.call(fs, file, ...(args as [BufferEncoding?]));
    }) as typeof fs.readFileSync);
    expect(FencingAndAgentManager.isProcessAlive(process.pid, start!)).toBe(false);
  });
});
