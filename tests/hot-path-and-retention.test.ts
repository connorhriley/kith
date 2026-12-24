import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import { CoordDatabase } from '../src/core/db.js';
import { KithEngine } from '../src/core/engine.js';
import { gcCoordination } from '../src/core/gc.js';
import { HookHandler } from '../src/cli/hook-handler.js';
import { stableNodeExecPath } from '../src/cli/runtime.js';

const CLI = path.resolve(process.cwd(), 'dist/cli/index.js');

function initRepo(dir: string): void {
  fs.mkdirSync(dir, { recursive: true });
  execFileSync('git', ['init', '-b', 'main', '-q'], { cwd: dir });
  execFileSync('git', ['config', 'user.email', 'test@example.invalid'], { cwd: dir });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd: dir });
  fs.mkdirSync(path.join(dir, 'src'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'src/a.ts'), 'export const a = 1;\n');
  fs.writeFileSync(path.join(dir, 'src/b.ts'), 'export const b = 1;\n');
  execFileSync('git', ['add', '.'], { cwd: dir });
  execFileSync('git', ['commit', '-qm', 'init'], { cwd: dir });
}

describe('hot-path performance, stateless retention, artifact cleanup, and stable node paths', () => {
  const temps: string[] = [];
  afterEach(() => {
    for (const dir of temps.splice(0)) {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it('fast-paths schema-3 database open without taking an exclusive write lock', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-fast-open-'));
    temps.push(repo);
    initRepo(repo);

    const seed = new KithEngine(repo);
    seed.fencing.registerAgent({ id: 'owner' });
    seed.close();

    // Hold a write lock on the DB from a separate connection. Opening a schema-3 CoordDatabase
    // must still succeed without blocking on BEGIN IMMEDIATE inside migrate().
    const holder = new CoordDatabase(repo);
    holder.db.exec('BEGIN IMMEDIATE');
    try {
      const started = Date.now();
      const reader = new CoordDatabase(repo);
      try {
        expect(Date.now() - started).toBeLessThan(2000);
        expect(reader.currentFencingEpoch()).toBeGreaterThanOrEqual(1000);
      } finally {
        reader.close();
      }
    } finally {
      holder.db.exec('ROLLBACK');
      holder.close();
    }
  });

  it('prunes retained events statelessly across short-lived processes and enforces cap in gc', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-event-prune-'));
    temps.push(repo);
    initRepo(repo);

    const db = new CoordDatabase(repo);
    // Insert 10,249 events directly so the next logEvent lands on id 10,250 (divisible by 250).
    const now = Date.now();
    db.withTransaction(() => {
      const stmt = db.db.prepare('INSERT INTO events (id, timestamp, agent_id, event_type, payload_json) VALUES (?, ?, ?, ?, ?)');
      for (let i = 1; i <= 10_249; i++) {
        stmt.run(i, now, 'agent-a', 'test_event', '{"event_v":1}');
      }
      db.db.prepare("UPDATE sqlite_sequence SET seq = 10249 WHERE name = 'events'").run();
    });
    db.close();

    // Fresh short-lived CoordDatabase instance (simulating a hook process) writes just 1 event.
    const hookDb = new CoordDatabase(repo);
    try {
      const newId = hookDb.logEvent('agent-a', 'test_event', { n: 10_250 });
      expect(newId).toBe(10_250);
      const count = Number((hookDb.db.prepare('SELECT COUNT(*) AS n FROM events').get() as { n: number }).n);
      expect(count).toBe(CoordDatabase.MAX_RETAINED_EVENTS);
    } finally {
      hookDb.close();
    }

    // Even if >10k recent rows exist inside staleDays, gcCoordination prunes down to MAX_RETAINED_EVENTS.
    const bulkDb = new CoordDatabase(repo);
    bulkDb.withTransaction(() => {
      const stmt = bulkDb.db.prepare('INSERT INTO events (timestamp, agent_id, event_type, payload_json) VALUES (?, ?, ?, ?)');
      for (let i = 0; i < 600; i++) {
        stmt.run(Date.now(), 'agent-a', 'test_event', '{"event_v":1}');
      }
    });
    bulkDb.close();

    const gc = gcCoordination(repo, { staleDays: 14 });
    expect(gc.prunedOldEvents).toBeGreaterThanOrEqual(600);
    const verify = new CoordDatabase(repo);
    try {
      const remaining = Number((verify.db.prepare('SELECT COUNT(*) AS n FROM events').get() as { n: number }).n);
      expect(remaining).toBeLessThanOrEqual(CoordDatabase.MAX_RETAINED_EVENTS);
    } finally {
      verify.close();
    }
  });

  it('skips duplicate lock re-acquisition on repeated edits and avoids O(N^2) peer re-locks in auto hooks', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-lock-churn-'));
    const home = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-lock-home-'));
    temps.push(repo, home);
    initRepo(repo);

    const engine = new KithEngine(repo);
    try {
      engine.fencing.registerAgent({ id: 'editor' });
      const hook = new HookHandler(engine);
      for (let i = 0; i < 5; i++) {
        const res = hook.handlePreToolUse({ agentId: 'editor', toolName: 'Edit', filePath: 'src/a.ts' });
        expect(res.allowed).toBe(true);
      }
      const acquiredCount = Number(
        (engine.coordDb.db.prepare("SELECT COUNT(*) AS n FROM events WHERE event_type = 'locks_acquired'").get() as { n: number }).n
      );
      expect(acquiredCount).toBe(1);
      engine.fencing.abandonAgentSession('editor');
    } finally {
      engine.close();
    }

    // Two auto-hooked Claude sessions editing separate files must not re-lock each other on every hook.
    const env = { ...process.env, HOME: home, USERPROFILE: home, KITH_HOME: home };
    delete (env as Record<string, string | undefined>).KITH_AGENT_ID;
    delete (env as Record<string, string | undefined>).KITH_SESSION_TOKEN;
    delete (env as Record<string, string | undefined>).KITH_REQUIRE_SESSION;

    const runPre = (sessionId: string, file: string) =>
      spawnSync(process.execPath, [CLI, 'hook', 'pre', '--client', 'claude', '--auto'], {
        cwd: repo,
        env,
        encoding: 'utf8',
        input: JSON.stringify({
          session_id: sessionId,
          cwd: repo,
          tool_name: 'Edit',
          tool_input: { file_path: path.join(repo, file) },
        }),
      });

    expect(runPre('sess-1', 'src/a.ts').status).toBe(0);
    expect(runPre('sess-2', 'src/b.ts').status).toBe(0);
    for (let i = 0; i < 5; i++) {
      expect(runPre('sess-1', 'src/a.ts').status).toBe(0);
      expect(runPre('sess-2', 'src/b.ts').status).toBe(0);
    }
    const db = new CoordDatabase(repo);
    try {
      const autoAcquired = Number(
        (db.db.prepare("SELECT COUNT(*) AS n FROM events WHERE event_type = 'locks_acquired' AND agent_id LIKE 'auto-%'").get() as { n: number }).n
      );
      expect(autoAcquired).toBeLessThanOrEqual(2);
    } finally {
      db.close();
    }
  });

  it('skips Bash snapshots for read-only commands, isolates concurrent tool_use_id snapshots, and cleans dead artifacts', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-snap-clean-'));
    temps.push(repo);
    initRepo(repo);

    const engine = new KithEngine(repo);
    try {
      engine.fencing.registerAgent({ id: 'owner' });
      engine.fencing.registerAgent({ id: 'worker' });
      engine.locks.acquireLocks({ agentId: 'owner', patterns: ['src/a.ts'] });
      const hook = new HookHandler(engine);

      // Read-only Bash command produces zero snapshot files.
      expect(hook.handlePreToolUse({ agentId: 'worker', toolName: 'Bash', command: 'ls -la && git status', toolUseId: 'tu-ro' }).allowed).toBe(true);
      const snapDir = path.join(engine.coordDb.coordDir, 'snapshots');
      expect(fs.readdirSync(snapDir)).toEqual([]);

      // Two concurrent mutating Bash calls with distinct toolUseIds maintain separate snapshots.
      expect(hook.handlePreToolUse({ agentId: 'worker', toolName: 'Bash', command: 'node -e "1"', toolUseId: 'tu-1' }).allowed).toBe(true);
      expect(hook.handlePreToolUse({ agentId: 'worker', toolName: 'Bash', command: 'node -e "2"', toolUseId: 'tu-2' }).allowed).toBe(true);
      expect(fs.readdirSync(snapDir)).toHaveLength(2);

      // Finishing tu-1 removes only tu-1's snapshot, leaving tu-2 intact.
      expect(hook.handlePostToolUse({ agentId: 'worker', toolName: 'Bash', command: 'node -e "1"', toolUseId: 'tu-1' }).allowed).toBe(true);
      expect(fs.readdirSync(snapDir)).toHaveLength(1);
      expect(hook.handlePostToolUse({ agentId: 'worker', toolName: 'Bash', command: 'node -e "2"', toolUseId: 'tu-2' }).allowed).toBe(true);
      expect(fs.readdirSync(snapDir)).toHaveLength(0);

      // Reclaiming an agent removes its shadow-index (.index + .index.base) and delta-seen files.
      engine.processPostFileEdit({ agentId: 'worker', filePath: 'src/b.ts', content: 'export const b = 2;\n' });
      const shadowDir = path.join(engine.coordDb.coordDir, 'shadow-index');
      expect(fs.readdirSync(shadowDir).some((f) => f.startsWith('worker-') && f.endsWith('.index'))).toBe(true);
      expect(fs.readdirSync(shadowDir).some((f) => f.startsWith('worker-') && f.endsWith('.index.base'))).toBe(true);

      engine.fencing.abandonAgentSession('worker');
      expect(fs.readdirSync(shadowDir).some((f) => f.startsWith('worker-'))).toBe(false);

      // gcCoordination also removes stale .index.base orphans and >1h snapshots.
      fs.writeFileSync(path.join(shadowDir, 'orphan-999.index.base'), '0'.repeat(40));
      const oldSnap = path.join(snapDir, 'aborted.json');
      fs.writeFileSync(oldSnap, '{}');
      const twoHoursAgo = (Date.now() - 2 * 60 * 60 * 1000) / 1000;
      fs.utimesSync(oldSnap, twoHoursAgo, twoHoursAgo);
    } finally {
      engine.close();
    }

    const gc = gcCoordination(repo, { staleDays: 14 });
    expect(gc.prunedShadowIndexes).toBeGreaterThanOrEqual(1);
    expect(gc.prunedArtifacts).toBeGreaterThanOrEqual(1);
    expect(fs.existsSync(path.join(repo, '.coord/shadow-index/orphan-999.index.base'))).toBe(false);
    expect(fs.existsSync(path.join(repo, '.coord/snapshots/aborted.json'))).toBe(false);
  });

  it('resolves Homebrew Cellar node paths to the stable prefix bin symlink', () => {
    if (process.platform === 'win32') return;
    const prefix = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-brew-prefix-')));
    temps.push(prefix);
    const cellarBin = path.join(prefix, 'Cellar/node/26.15.1_2/bin');
    const stableBin = path.join(prefix, 'bin');
    fs.mkdirSync(cellarBin, { recursive: true });
    fs.mkdirSync(stableBin, { recursive: true });
    const cellarNode = path.join(cellarBin, 'node');
    const stableNode = path.join(stableBin, 'node');
    fs.writeFileSync(cellarNode, '#!/bin/sh\n', { mode: 0o755 });
    fs.symlinkSync(cellarNode, stableNode);

    expect(stableNodeExecPath(cellarNode)).toBe(stableNode);
    expect(stableNodeExecPath(stableNode)).toBe(stableNode);
  });
});
