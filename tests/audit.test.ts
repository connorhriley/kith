import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { formatAuditHuman, runAudit } from '../src/core/audit.js';
import { KithEngine } from '../src/index.js';

const cli = path.resolve('dist/cli/index.js');
let root: string;
let engine: KithEngine | undefined;
const git = (...args: string[]) => execFileSync('git', args, { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();

beforeEach(() => {
  root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-audit-')));
  git('init', '-b', 'main');
  git('config', 'user.email', 't@example.test');
  git('config', 'user.name', 'T');
  fs.writeFileSync(path.join(root, '.gitignore'), '.coord/\n');
  fs.mkdirSync(path.join(root, 'src'), { recursive: true });
  fs.writeFileSync(path.join(root, 'src/shared.ts'), 'export const a = 1;\n');
  fs.writeFileSync(path.join(root, 'src/only-main.ts'), 'export const b = 1;\n');
  git('add', '.');
  git('commit', '-m', 'seed');
});
afterEach(() => { try { engine?.close(); } catch { /* Already closed. */ } engine = undefined; fs.rmSync(root, { recursive: true, force: true }); });

const commitFile = (file: string, content: string, message: string) => {
  fs.writeFileSync(path.join(root, file), content);
  git('add', file);
  git('commit', '-m', message);
};

describe('kith audit', () => {
  it('reports git churn and cross-branch overlap without any coordination state', () => {
    commitFile('src/shared.ts', 'export const a = 2;\n', 'main edit one');
    git('checkout', '-b', 'feature');
    commitFile('src/shared.ts', 'export const a = 3;\n', 'feature edit');
    commitFile('src/feature.ts', 'export const c = 1;\n', 'feature file');
    git('checkout', 'main');

    const report = runAudit(root, { windowDays: 30 });
    expect(report.ok).toBe(true);
    expect(report.git.available).toBe(true);
    expect(report.git.commits).toBe(2); // HEAD-only count; feature commits live on the unmerged branch
    expect(report.git.unmergedBranches).toEqual([{ branch: 'feature', ahead: 2 }]);
    expect(report.coordination.available).toBe(false);

    const shared = report.git.crossBranchFiles.find(row => row.file === 'src/shared.ts');
    expect(shared?.branches.sort()).toEqual(['feature', 'main']);
    // Shared ancestor files never touched on `feature` must NOT be flagged as cross-branch rework.
    expect(report.git.crossBranchFiles.find(row => row.file === 'src/only-main.ts')).toBeUndefined();
    expect(report.git.hotFiles[0]?.file).toBe('src/shared.ts');

    const text = formatAuditHuman(report);
    expect(text).toContain('Kith audit');
    expect(text).toContain('src/shared.ts');
    expect(report.coordination.state).toBe('missing');
    expect(text).toContain('Coordination state: none yet');
    expect(text).not.toContain('unavailable: unknown');
  });

  it('surfaces real LockEngine conflicts, dirty merge conflicts and merge failures when state exists', () => {
    engine = new KithEngine(root);
    engine.fencing.registerAgent({ id: 'alpha', client: 'test' });
    engine.fencing.registerAgent({ id: 'beta', client: 'test' });
    expect(engine.locks.acquireLocks({ agentId: 'alpha', patterns: ['src/shared.ts'], lockType: 'file' }).ok).toBe(true);
    // Trigger a genuine lock_conflict event through LockEngine (requestedPatterns + conflicts[]).
    expect(engine.locks.acquireLocks({ agentId: 'beta', patterns: ['src/shared.ts'], lockType: 'file' }).ok).toBe(false);
    engine.coordDb.logEvent('alpha', 'dirty_merge_conflict', { peerAgent: 'beta', files: ['src/dirty.ts'] });
    engine.coordDb.logEvent('alpha', 'merge_train_failed', { branch: 'kith/alpha' });

    const report = runAudit(root, { windowDays: 30 });
    expect(report.coordination.available).toBe(true);
    expect(report.coordination.deniedClaims).toBe(1);
    expect(report.coordination.mergeFailures).toBe(1);
    expect(report.coordination.eventsByType.lock_conflict).toBe(1);
    expect(report.coordination.topConflictFiles.map(r => r.file)).toContain('src/shared.ts');
    expect(report.coordination.topConflictFiles.map(r => r.file)).toContain('src/dirty.ts');
  });

  it('is read-only: audit never creates .coord state in an uninitialised repo', () => {
    runAudit(root);
    expect(fs.existsSync(path.join(root, '.coord'))).toBe(false);
  });

  it('works through the CLI in human and JSON modes', () => {
    const env = Object.fromEntries(Object.entries(process.env).filter(([key, value]) => value !== undefined && !key.startsWith('KITH_'))) as Record<string, string>;
    const human = spawnSync(process.execPath, [cli, '--repo', root, 'audit'], { cwd: root, env, encoding: 'utf8' });
    expect(human.status).toBe(0);
    expect(human.stdout).toContain('Kith audit');
    const json = spawnSync(process.execPath, [cli, '--repo', root, 'audit', '--json'], { cwd: root, env, encoding: 'utf8' });
    expect(json.status).toBe(0);
    const parsed = JSON.parse(json.stdout);
    expect(parsed.git.available).toBe(true);
    expect(parsed.windowDays).toBe(14);
  });

  it('kith events tails the log with since/limit/type filters without mutating state', () => {
    engine = new KithEngine(root);
    engine.fencing.registerAgent({ id: 'evt-agent', client: 'test' });
    engine.locks.acquireLocks({ agentId: 'evt-agent', patterns: ['src/shared.ts'] });
    engine.coordDb.logEvent('evt-agent', 'locks_acquired', { patterns: ['src/shared.ts'] });
    engine.coordDb.logEvent('evt-agent', 'merge_train_succeeded', { branch: 'kith/evt' });
    const before = fs.statSync(path.join(root, '.coord/state.db')).mtimeMs;

    const env = Object.fromEntries(Object.entries(process.env).filter(([key, value]) => value !== undefined && !key.startsWith('KITH_'))) as Record<string, string>;
    const all = spawnSync(process.execPath, [cli, '--repo', root, 'events', '--limit', '2'], { cwd: root, env, encoding: 'utf8' });
    expect(all.status).toBe(0);
    expect(all.stdout).toContain('locks_acquired');
    expect(all.stdout).toContain('merge_train_succeeded');
    expect(all.stdout).toContain('--since');

    const filtered = spawnSync(process.execPath, [cli, '--repo', root, 'events', '--type', 'merge', '--json'], { cwd: root, env, encoding: 'utf8' });
    const parsed = JSON.parse(filtered.stdout);
    expect(parsed.ok).toBe(true);
    expect(parsed.events.every((e: { event_type: string }) => e.event_type.startsWith('merge'))).toBe(true);
    expect(parsed.events.length).toBeGreaterThanOrEqual(1);

    const since = parsed.nextSince;
    const resumed = spawnSync(process.execPath, [cli, '--repo', root, 'events', '--since', String(since), '--json'], { cwd: root, env, encoding: 'utf8' });
    expect(JSON.parse(resumed.stdout).events).toEqual([]);

    // Read-only: the database file itself is untouched by the query path beyond atime.
    expect(fs.statSync(path.join(root, '.coord/state.db')).mtimeMs).toBe(before);

    // Reject malformed --since (boolean or non-numeric) and --limit 0 with exit code 2.
    expect(spawnSync(process.execPath, [cli, '--repo', root, 'events', '--since', '--json'], { cwd: root, env, encoding: 'utf8' }).status).toBe(2);
    expect(spawnSync(process.execPath, [cli, '--repo', root, 'events', '--limit', '0', '--json'], { cwd: root, env, encoding: 'utf8' }).status).toBe(2);

    // Corrupt payload_json and invalid timestamp must not crash kith events.
    engine.coordDb.db.prepare(
      'INSERT INTO events (timestamp, agent_id, event_type, payload_json) VALUES (?, ?, ?, ?)'
    ).run(1e20, 'evt-agent', 'corrupt_row', '{not-json');
    const corruptHuman = spawnSync(process.execPath, [cli, '--repo', root, 'events', '--limit', '1'], { cwd: root, env, encoding: 'utf8' });
    expect(corruptHuman.status).toBe(0);
    expect(corruptHuman.stdout).toContain('corrupt_row');
  });

  it('kith events reports unavailable when state.db is missing but sidecars remain', () => {
    const coordDir = path.join(root, '.coord');
    fs.mkdirSync(coordDir, { recursive: true });
    fs.writeFileSync(path.join(coordDir, 'state.db-wal'), 'retained sidecar');
    const env = Object.fromEntries(Object.entries(process.env).filter(([key, value]) => value !== undefined && !key.startsWith('KITH_'))) as Record<string, string>;
    const res = spawnSync(process.execPath, [cli, '--repo', root, 'events', '--json'], { cwd: root, env, encoding: 'utf8' });
    expect(res.status).toBe(1);
    const parsed = JSON.parse(res.stdout);
    expect(parsed.ok).toBe(false);
    expect(parsed.state).toBe('unavailable');
  });
});
