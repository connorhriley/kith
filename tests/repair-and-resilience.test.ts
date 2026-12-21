import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  detectCloudSyncProvider,
  discoverRepository,
  findCloudSyncConflictSidecars,
  KithEngine,
  readCoordinationState,
  repairCoordinationState,
} from '../src/index.js';
import { doctorReport } from '../src/cli/doctor.js';

const CLI = path.resolve(process.cwd(), 'dist/cli/index.js');

function initRepo(dir: string): void {
  fs.mkdirSync(dir, { recursive: true });
  execFileSync('git', ['init', '-q'], { cwd: dir });
  execFileSync('git', ['config', 'user.email', 'test@example.com'], { cwd: dir });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd: dir });
  fs.writeFileSync(path.join(dir, 'README.md'), '# test\n');
  execFileSync('git', ['add', '.'], { cwd: dir });
  execFileSync('git', ['commit', '-qm', 'init'], { cwd: dir });
}

describe('WAL skew repair, bounded event payloads, cloud-sync safety, and fail-open hooks', () => {
  const dirs: string[] = [];

  afterEach(() => {
    vi.restoreAllMocks();
    delete process.env.KITH_EXTERNAL_STATE;
    delete process.env.KITH_STATE_DIR;
    for (const d of dirs.splice(0)) {
      fs.rmSync(d, { recursive: true, force: true });
    }
  });

  it('bounds contract_breaking_change event payloads instead of writing Cartesian dumps', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-event-bound-'));
    dirs.push(repo);
    initRepo(repo);

    fs.mkdirSync(path.join(repo, 'src/consumers'), { recursive: true });
    // Create a shared module with 15 exported functions and 40 downstream importers (600 raw pairs)
    const exportsSrc = Array.from({ length: 15 }, (_, i) =>
      `export function fn${i}(a: string): string {\n  return a + '${i}';\n}`
    ).join('\n');
    fs.writeFileSync(path.join(repo, 'src/shared.ts'), exportsSrc + '\n');

    for (let j = 0; j < 40; j++) {
      fs.writeFileSync(
        path.join(repo, `src/consumers/c${j}.ts`),
        `import { fn0, fn1, fn2, fn3, fn4 } from '../shared.js';\nexport const x${j} = fn0('ok');\n`
      );
    }
    execFileSync('git', ['add', '.'], { cwd: repo });
    execFileSync('git', ['commit', '-qm', 'add modules'], { cwd: repo });

    const engine = new KithEngine(repo);
    try {
      engine.depGraph.indexRepositoryFiles(engine.coordDb.repoRoot);
      engine.fencing.registerAgent({ id: 'writer' });
      engine.fencing.registerAgent({ id: 'reader' });
      engine.locks.acquireLocks({ agentId: 'reader', patterns: ['src/consumers/c39.ts'] });

      // Mutate all 15 exported signatures
      const updated = Array.from({ length: 15 }, (_, i) =>
        `export function fn${i}(a: number, b: boolean): number {\n  return a + ${i};\n}`
      ).join('\n');
      fs.writeFileSync(path.join(repo, 'src/shared.ts'), updated + '\n');

      engine.processPostFileEdit({ agentId: 'writer', filePath: 'src/shared.ts', content: updated });

      const ev = engine.coordDb.db
        .prepare("SELECT payload_json FROM events WHERE event_type = 'contract_breaking_change' ORDER BY id DESC LIMIT 1")
        .get() as { payload_json: string };

      expect(ev).toBeDefined();
      expect(ev.payload_json.length).toBeLessThan(16_384);
      const parsed = JSON.parse(ev.payload_json);
      expect(Array.isArray(parsed.breakingChanges)).toBe(true);
      // Agent-affected consumer (c39.ts owned by 'reader') must be prioritized inside the bounded affected list.
      const hasReaderConsumer = parsed.breakingChanges.some((g: any) =>
        Array.isArray(g.affected) && g.affected.some((a: any) => a.affectedDownstreamFile === 'src/consumers/c39.ts' && a.affectedAgentId === 'reader')
      );
      expect(hasReaderConsumer).toBe(true);
    } finally {
      engine.close();
    }
  });

  it('repairs a skewed older WAL sidecar + Google Drive conflict files while backing up outside the repo', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-repair-'));
    dirs.push(repo);
    initRepo(repo);

    const engine = new KithEngine(repo);
    engine.fencing.registerAgent({ id: 'a1' });
    engine.coordDb.db.exec('PRAGMA wal_checkpoint(TRUNCATE)');
    engine.close();

    const coordDir = path.join(repo, '.coord');
    const dbPath = path.join(coordDir, 'state.db');
    const walPath = `${dbPath}-wal`;
    const shmPath = `${dbPath}-shm`;
    const conflictWal = path.join(coordDir, 'state (1).db-wal');

    // Simulate a skewed/corrupted older WAL sidecar (older mtime than state.db) + Google Drive conflict file
    fs.writeFileSync(walPath, Buffer.alloc(64 * 1024, 0xaa));
    fs.writeFileSync(shmPath, Buffer.alloc(32 * 1024, 0x00));
    fs.writeFileSync(conflictWal, Buffer.alloc(1024, 0xbb));
    const now = Date.now() / 1000;
    fs.utimesSync(walPath, now - 3600, now - 3600);
    fs.utimesSync(dbPath, now, now);

    // Doctor must flag cloud-sync conflict sidecars
    const doc = doctorReport(repo, repo);
    const syncCheck = doc.checks.find((c) => c.name === 'cloud-sync-safety');
    expect(syncCheck).toBeDefined();
    expect(syncCheck?.ok).toBe(false);
    expect(findCloudSyncConflictSidecars(coordDir)).toEqual(['state (1).db-wal']);

    // Dry run does not mutate files
    const dry = repairCoordinationState(repo, { dryRun: true });
    expect(dry.ok).toBe(true);
    expect(dry.action).toBe('repaired');
    expect(fs.existsSync(conflictWal)).toBe(true);

    // Real repair moves conflict + skewed sidecars to an external backup in os.tmpdir() and leaves DB healthy
    const repaired = repairCoordinationState(repo);
    expect(repaired.ok).toBe(true);
    expect(repaired.action).toBe('repaired');
    expect(repaired.backupDir).toBeTruthy();
    if (repaired.backupDir) dirs.push(repaired.backupDir);
    expect(repaired.backupDir!.startsWith(repo)).toBe(false);
    expect(fs.existsSync(conflictWal)).toBe(false);
    expect(fs.existsSync(path.join(repaired.backupDir!, 'state (1).db-wal'))).toBe(true);

    // Subsequent repair sees a healthy DB
    const healthy = repairCoordinationState(repo);
    expect(healthy.ok).toBe(true);
    expect(healthy.action).toBe('healthy');
  });

  it('detects cloud-sync paths and supports KITH_STATE_DIR / KITH_EXTERNAL_STATE', () => {
    expect(detectCloudSyncProvider('/Users/alice/Library/CloudStorage/GoogleDrive-a@b.com/My Drive/repo/.coord')).toBe('Google Drive');
    expect(detectCloudSyncProvider('/Users/alice/Library/Mobile Documents/com~apple~CloudDocs/repo/.coord')).toBe('iCloud Drive');
    expect(detectCloudSyncProvider('/Users/alice/Dropbox/repo/.coord')).toBe('Dropbox');
    expect(detectCloudSyncProvider('/Users/alice/Projects/repo/.coord')).toBeNull();

    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-ext-repo-'));
    const extRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-ext-state-'));
    dirs.push(repo, extRoot);
    initRepo(repo);

    process.env.KITH_STATE_DIR = extRoot;
    const layout = discoverRepository(repo);
    expect(layout.externalState).toBe(true);
    expect(layout.coordDir.startsWith(fs.realpathSync.native(extRoot))).toBe(true);
    const engine = new KithEngine(repo);
    try {
      engine.fencing.registerAgent({ id: 'ext-agent' });
      expect(fs.existsSync(path.join(layout.coordDir, 'state.db'))).toBe(true);
      expect(fs.existsSync(path.join(repo, '.coord'))).toBe(false);
      // Even if a legacy .coord/state.db also exists in the checkout, external-state reads must succeed.
      fs.mkdirSync(path.join(repo, '.coord'), { recursive: true });
      fs.writeFileSync(path.join(repo, '.coord/state.db'), 'legacy local copy');
      const observed = readCoordinationState(repo);
      expect(observed.state).toBe('ready');
      expect(observed.agents.some((a) => a.id === 'ext-agent')).toBe(true);
    } finally {
      engine.close();
    }
  });

  it('falls back to copy and unlink when moving sidecars across devices throws EXDEV', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-exdev-'));
    dirs.push(repo);
    initRepo(repo);

    const engine = new KithEngine(repo);
    engine.fencing.registerAgent({ id: 'a1' });
    engine.coordDb.db.exec('PRAGMA wal_checkpoint(TRUNCATE)');
    engine.close();

    const coordDir = path.join(repo, '.coord');
    const conflictWal = path.join(coordDir, 'state (1).db-wal');
    fs.writeFileSync(conflictWal, Buffer.from('conflict-wal-bytes'));

    vi.spyOn(fs, 'renameSync').mockImplementation(() => {
      const err = new Error('EXDEV: cross-device link not permitted') as NodeJS.ErrnoException;
      err.code = 'EXDEV';
      throw err;
    });

    const repaired = repairCoordinationState(repo);
    expect(repaired.ok).toBe(true);
    expect(repaired.action).toBe('repaired');
    expect(repaired.backupDir).toBeTruthy();
    if (repaired.backupDir) dirs.push(repaired.backupDir);
    expect(fs.existsSync(conflictWal)).toBe(false);
    expect(fs.readFileSync(path.join(repaired.backupDir!, 'state (1).db-wal'), 'utf8')).toBe('conflict-wal-bytes');
  });

  it('auto-isolates new repositories inside cloud-synced folders without any env var', () => {
    const fakeCloud = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-cloud-'));
    const fakeHome = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-cloud-home-'));
    const repo = path.join(fakeCloud, 'Google Drive', 'my-app');
    dirs.push(fakeCloud, fakeHome);
    initRepo(repo);

    const prevKithHome = process.env.KITH_HOME;
    process.env.KITH_HOME = fakeHome;
    try {
      const layout = discoverRepository(repo);
      expect(layout.coordDir.startsWith(fs.realpathSync.native(fakeHome))).toBe(true);
      expect(layout.coordDir.includes('Google Drive')).toBe(false);
    } finally {
      if (prevKithHome === undefined) delete process.env.KITH_HOME;
      else process.env.KITH_HOME = prevKithHome;
    }
  });

  it('honors KITH_HOOKS=off and fails open on damaged DB state during hooks', () => {
    const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-failopen-'));
    const fakeHome = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-home-'));
    dirs.push(repo, fakeHome);
    initRepo(repo);

    // Corrupt .coord/state.db
    fs.mkdirSync(path.join(repo, '.coord'), { recursive: true });
    fs.writeFileSync(path.join(repo, '.coord', 'state.db'), 'not a sqlite file at all');

    const payload = JSON.stringify({ session_id: 's-1', cwd: repo, tool_name: 'Bash', tool_input: { command: 'echo hi' } });

    // 1. KITH_HOOKS=off exits 0 immediately without touching DB
    const offOut = execFileSync(process.execPath, [CLI, 'hook', 'pre', '--client', 'cursor', '--auto'], {
      cwd: repo,
      input: payload,
      encoding: 'utf8',
      env: { ...process.env, HOME: fakeHome, KITH_HOME: fakeHome, KITH_HOOKS: 'off' },
    });
    expect(JSON.parse(offOut)).toEqual({ permission: 'allow' });

    // 2. Even without KITH_HOOKS=off, a corrupt DB fails open (exit 0) with a repair hint instead of bricking the shell
    const failOpenOut = execFileSync(process.execPath, [CLI, 'hook', 'pre', '--client', 'cursor', '--auto'], {
      cwd: repo,
      input: payload,
      encoding: 'utf8',
      env: { ...process.env, HOME: fakeHome, KITH_HOME: fakeHome },
    });
    const parsed = JSON.parse(failOpenOut);
    expect(parsed.permission).toBe('allow');
    expect(String(parsed.user_message)).toContain('kith repair');
  });
});
