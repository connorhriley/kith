import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sqliteDatabase } from './db.js';
import { discoverRepository, physicalPath } from './repository.js';

export interface RepairReport {
  ok: boolean;
  action: 'healthy' | 'repaired' | 'refused' | 'missing';
  dryRun: boolean;
  repository: string;
  coordDir: string;
  dbPath: string;
  backupDir: string | null;
  removedConflictSidecars: string[];
  movedSidecars: string[];
  reason: string;
  counts?: { agents: number; tasks: number; events: number; handoffs: number };
}

export interface RepairOptions {
  dryRun?: boolean;
  force?: boolean;
}

const CONFLICT_SIDECAR_RE = /^state\s*\(\d+\)\.db(?:-(?:wal|shm|journal))?$|^state\.db-(?:wal|shm|journal)\s*\(\d+\)$|^state.*conflicted copy.*\.db(?:-(?:wal|shm|journal))?$/i;

export function findCloudSyncConflictSidecars(coordDir: string): string[] {
  if (!fs.existsSync(coordDir)) return [];
  try {
    return fs.readdirSync(coordDir).filter((name) => CONFLICT_SIDECAR_RE.test(name)).sort();
  } catch {
    return [];
  }
}

function moveFileSync(src: string, dest: string): void {
  try {
    fs.renameSync(src, dest);
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code !== 'EXDEV') throw err;
    fs.copyFileSync(src, dest);
    try { fs.chmodSync(dest, 0o600); } catch { /* best-effort permissions */ }
    fs.unlinkSync(src);
  }
}

function quickCheckDb(filePath: string): { ok: boolean; error?: string; epoch?: number; pageCount?: number } {
  let db: any;
  try {
    db = new (sqliteDatabase())(filePath, { readOnly: true });
    db.exec('PRAGMA busy_timeout=3000;');
    const check = db.prepare('PRAGMA quick_check(1)').get() as { quick_check?: string } | undefined;
    if (check?.quick_check !== 'ok') {
      return { ok: false, error: check?.quick_check ?? 'quick_check failed' };
    }
    const pageCount = Number((db.prepare('PRAGMA page_count').get() as { page_count?: number } | undefined)?.page_count ?? 0);
    let epoch: number | undefined;
    try {
      const row = db.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value?: string } | undefined;
      if (row?.value !== undefined && /^\d+$/.test(row.value)) epoch = Number(row.value);
    } catch { /* meta may not exist */ }
    return { ok: true, epoch, pageCount };
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : String(err) };
  } finally {
    try { db?.close(); } catch { /* ignore */ }
  }
}

function readDbCounts(filePath: string): { agents: number; tasks: number; events: number; handoffs: number } | undefined {
  let db: any;
  try {
    db = new (sqliteDatabase())(filePath, { readOnly: true });
    const count = (tbl: string) => {
      try { return Number((db.prepare(`SELECT COUNT(*) AS n FROM ${tbl}`).get() as { n?: number } | undefined)?.n ?? 0); }
      catch { return 0; }
    };
    return {
      agents: count('agents'),
      tasks: count('tasks'),
      events: count('events'),
      handoffs: count('handoffs'),
    };
  } catch {
    return undefined;
  } finally {
    try { db?.close(); } catch { /* ignore */ }
  }
}

/**
 * Inspect and safely repair a damaged or WAL-skewed Kith SQLite state database.
 * Backups are stored outside the repository under os.tmpdir() so synced repo folders
 * (Google Drive, iCloud, Dropbox) never re-sync giant backup copies.
 */
export function repairCoordinationState(directory = process.cwd(), options: RepairOptions = {}): RepairReport {
  const dryRun = Boolean(options.dryRun);
  const force = Boolean(options.force);
  const layout = discoverRepository(directory);
  const coordDir = layout.coordDir;
  const dbPath = path.join(coordDir, 'state.db');

  if (!fs.existsSync(dbPath)) {
    return {
      ok: true,
      action: 'missing',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: 'No state.db exists for this repository yet.',
    };
  }

  if (physicalPath(dbPath) !== dbPath) {
    return {
      ok: false,
      action: 'refused',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: 'Refused to repair a symlinked coordination database.',
    };
  }

  const conflictFiles = findCloudSyncConflictSidecars(coordDir);
  const walPath = `${dbPath}-wal`;
  const shmPath = `${dbPath}-shm`;
  const journalPath = `${dbPath}-journal`;
  const hasWal = fs.existsSync(walPath);
  const hasShm = fs.existsSync(shmPath);
  const hasJournal = fs.existsSync(journalPath);

  const liveCheck = quickCheckDb(dbPath);
  if (liveCheck.ok && conflictFiles.length === 0) {
    return {
      ok: true,
      action: 'healthy',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: 'Coordination database passed integrity quick_check.',
      counts: readDbCounts(dbPath),
    };
  }

  const stamp = new Date().toISOString().replace(/[-:.]/g, '');
  const backupDir = path.join(os.tmpdir(), `kith-repair-backup-${path.basename(layout.checkoutRoot)}-${stamp}`);

  // If live DB is already healthy and only cloud-sync duplicate files (e.g. `state (1).db-wal`) are present, move them aside.
  if (liveCheck.ok && conflictFiles.length > 0) {
    if (!dryRun) {
      fs.mkdirSync(backupDir, { recursive: true, mode: 0o700 });
      for (const name of conflictFiles) {
        moveFileSync(path.join(coordDir, name), path.join(backupDir, name));
      }
    }
    return {
      ok: true,
      action: 'repaired',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: dryRun ? null : backupDir,
      removedConflictSidecars: conflictFiles,
      movedSidecars: [],
      reason: `Database is healthy; ${dryRun ? 'would move' : 'moved'} ${conflictFiles.length} cloud-sync conflict file(s) out of ${coordDir}.`,
      counts: readDbCounts(dbPath),
    };
  }

  // Live check failed: test an isolated copy of state.db WITHOUT sidecars to see if the main file itself is intact.
  const probeDir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-repair-probe-'));
  let isolatedCheck: { ok: boolean; error?: string; epoch?: number; pageCount?: number };
  let isolatedCounts: { agents: number; tasks: number; events: number; handoffs: number } | undefined;
  try {
    const probeDb = path.join(probeDir, 'state.db');
    fs.copyFileSync(dbPath, probeDb);
    isolatedCheck = quickCheckDb(probeDb);
    if (isolatedCheck.ok) isolatedCounts = readDbCounts(probeDb);
  } finally {
    fs.rmSync(probeDir, { recursive: true, force: true });
  }

  if (!isolatedCheck.ok) {
    return {
      ok: false,
      action: 'refused',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: `Main state.db failed quick_check even without sidecars (${isolatedCheck.error ?? 'corrupt'}). Preserve ${coordDir} before manual SQLite recovery.`,
    };
  }

  if (!hasWal && !hasShm && !hasJournal) {
    return {
      ok: false,
      action: 'refused',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: `Database failed live check (${liveCheck.error ?? 'corrupt'}) with no WAL/SHM sidecars present.`,
    };
  }

  // Determine whether the WAL sidecar is provably older than state.db (typical Google Drive / iCloud WAL skew)
  // or if --force was explicitly passed.
  const dbStat = fs.statSync(dbPath);
  const walStat = hasWal ? fs.statSync(walPath) : null;
  const walOlderThanDb = walStat ? walStat.mtimeMs + 1000 < dbStat.mtimeMs : true;
  const canDropSidecars = walOlderThanDb || conflictFiles.length > 0 || force;

  if (!canDropSidecars) {
    return {
      ok: false,
      action: 'refused',
      dryRun,
      repository: layout.checkoutRoot,
      coordDir,
      dbPath,
      backupDir: null,
      removedConflictSidecars: [],
      movedSidecars: [],
      reason: 'The WAL sidecar is newer than state.db and failed replay. A damaged WAL may still contain recent uncommitted pages, so it was left in place. Re-run with --force after confirming no active clients need those pages.',
      counts: isolatedCounts,
    };
  }

  const sidecarsToMove = [
    ...(hasWal ? ['state.db-wal'] : []),
    ...(hasShm ? ['state.db-shm'] : []),
    ...(hasJournal ? ['state.db-journal'] : []),
  ];

  if (!dryRun) {
    fs.mkdirSync(backupDir, { recursive: true, mode: 0o700 });
    fs.copyFileSync(dbPath, path.join(backupDir, 'state.db'));
    for (const name of [...sidecarsToMove, ...conflictFiles]) {
      moveFileSync(path.join(coordDir, name), path.join(backupDir, name));
    }
    const postCheck = quickCheckDb(dbPath);
    if (!postCheck.ok) {
      return {
        ok: false,
        action: 'refused',
        dryRun: false,
        repository: layout.checkoutRoot,
        coordDir,
        dbPath,
        backupDir,
        removedConflictSidecars: conflictFiles,
        movedSidecars: sidecarsToMove,
        reason: `Post-repair quick_check failed (${postCheck.error ?? 'unknown'}). Full backup preserved at ${backupDir}.`,
      };
    }
  }

  const skewNote = walOlderThanDb && walStat
    ? `WAL sidecar (${new Date(walStat.mtimeMs).toISOString()}) predated state.db (${new Date(dbStat.mtimeMs).toISOString()})`
    : conflictFiles.length > 0
      ? `cloud-sync conflict sidecars detected (${conflictFiles.join(', ')})`
      : '--force specified';

  return {
    ok: true,
    action: 'repaired',
    dryRun,
    repository: layout.checkoutRoot,
    coordDir,
    dbPath,
    backupDir: dryRun ? null : backupDir,
    removedConflictSidecars: conflictFiles,
    movedSidecars: sidecarsToMove,
    reason: `${dryRun ? 'Would move' : 'Moved'} ${sidecarsToMove.join(', ')}${conflictFiles.length ? ` and ${conflictFiles.length} conflict file(s)` : ''} to backup (${skewNote}). Isolated state.db passed quick_check.`,
    counts: isolatedCounts,
  };
}

export function formatRepairHuman(report: RepairReport): string {
  const lines = [
    `Kith repair: ${report.action} | ${report.repository}${report.dryRun ? ' [dry run]' : ''}`,
    `  ${report.reason}`,
  ];
  if (report.backupDir) lines.push(`  Backup: ${report.backupDir}`);
  if (report.counts) {
    lines.push(`  State: ${report.counts.agents} agents, ${report.counts.tasks} tasks, ${report.counts.events} events, ${report.counts.handoffs} handoffs`);
  }
  return lines.join('\n');
}
