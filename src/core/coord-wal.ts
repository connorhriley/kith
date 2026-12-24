import crypto from 'node:crypto';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sqliteDatabase } from './db.js';
import { detectCloudSyncProvider, discoverRepository } from './repository.js';
import { withOwnedTempDir } from './temp-dirs.js';

export type RepairAction = 'moved-sidecars' | 'kept-sidecars' | 'nothing-to-do' | 'refused';

export interface SidecarView {
  integrity: 'ok' | 'damaged' | 'absent';
  fencingEpoch: number | null;
  error?: string;
}

export interface WalDiagnosis {
  applicable: boolean;
  ok: boolean;
  verdict: 'none' | 'healthy' | 'newer' | 'stale' | 'main-damaged' | 'uncertain';
  detail: string;
  main: SidecarView;
  withWal: SidecarView | null;
  frameEpoch: number | null;
}

export interface RepairReport {
  ok: boolean;
  action: RepairAction;
  reason: string;
  repository: string;
  database: string;
  backupDir?: string;
  asideDir?: string;
  moved: string[];
  kept: string[];
  main: { integrity: string; fencingEpoch: number | null };
  withWal?: { integrity: string; fencingEpoch: number | null; error?: string };
  notes: string[];
}

const CANONICAL_SIDECARS = ['-wal', '-shm', '-journal'] as const;

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function sha256(file: string): string {
  const hash = crypto.createHash('sha256');
  const fd = fs.openSync(file, 'r');
  try {
    const buf = Buffer.alloc(1024 * 1024);
    let read = 0;
    while ((read = fs.readSync(fd, buf, 0, buf.length, null)) > 0) hash.update(buf.subarray(0, read));
  } finally {
    fs.closeSync(fd);
  }
  return hash.digest('hex');
}

function fsyncFile(file: string): void {
  const fd = fs.openSync(file, 'r+');
  try { fs.fsyncSync(fd); }
  finally { fs.closeSync(fd); }
}

function fsyncDirectory(dir: string): void {
  if (process.platform === 'win32') return;
  const fd = fs.openSync(dir, 'r');
  try { fs.fsyncSync(fd); }
  finally { fs.closeSync(fd); }
}

function copyStable(src: string, dest: string): void {
  fs.copyFileSync(src, dest);
  fs.chmodSync(dest, 0o600);
  fsyncFile(dest);
  if (fs.statSync(src).size !== fs.statSync(dest).size || sha256(src) !== sha256(dest)) {
    throw new Error(`Backup copy of ${path.basename(src)} did not match the original. Nothing was moved.`);
  }
}

/** SQLite WAL checksum. Magic 0x377f0682 sums little-endian words; 0x377f0683 sums big-endian words. */
function walChecksum(buf: Buffer, start: number, bytes: number, s0: number, s1: number, little: boolean): [number, number] {
  let a = s0 >>> 0;
  let b = s1 >>> 0;
  for (let offset = 0; offset < bytes; offset += 8) {
    const at = start + offset;
    const w0 = little ? buf.readUInt32LE(at) : buf.readUInt32BE(at);
    const w1 = little ? buf.readUInt32LE(at + 4) : buf.readUInt32BE(at + 4);
    a = (a + w0 + b) >>> 0;
    b = (b + w1 + a) >>> 0;
  }
  return [a, b];
}

/** Highest fencing_epoch stored in checksum-valid WAL frames. Null when the file is not a WAL. */
export function maxFencingEpochInWal(wal: Buffer): number | null {
  if (wal.length < 32) return null;
  const magic = wal.readUInt32BE(0);
  const little = magic === 0x377f0682;
  if (!little && magic !== 0x377f0683) return null;
  const pageSize = wal.readUInt32BE(8) || 65536;
  if (pageSize < 512 || pageSize > 65536 || (pageSize & (pageSize - 1)) !== 0) return null;
  let [sum0, sum1] = walChecksum(wal, 0, 24, 0, 0, little);
  if (sum0 !== wal.readUInt32BE(24) || sum1 !== wal.readUInt32BE(28)) return null;
  const salt1 = wal.readUInt32BE(16);
  const salt2 = wal.readUInt32BE(20);
  let max: number | null = null;
  for (let offset = 32; offset + 24 + pageSize <= wal.length; offset += 24 + pageSize) {
    if (wal.readUInt32BE(offset + 8) !== salt1 || wal.readUInt32BE(offset + 12) !== salt2) break;
    let frame = walChecksum(wal, offset, 8, sum0, sum1, little);
    frame = walChecksum(wal, offset + 24, pageSize, frame[0], frame[1], little);
    if (frame[0] !== wal.readUInt32BE(offset + 16) || frame[1] !== wal.readUInt32BE(offset + 20)) break;
    sum0 = frame[0];
    sum1 = frame[1];
    const page = wal.subarray(offset + 24, offset + 24 + pageSize).toString('latin1');
    for (const match of page.matchAll(/fencing_epoch(\d+)/g)) {
      const value = Number(match[1]);
      if (Number.isSafeInteger(value)) max = max === null ? value : Math.max(max, value);
    }
  }
  return max;
}

function inspectDatabase(file: string): SidecarView {
  if (!fs.existsSync(file)) return { integrity: 'absent', fencingEpoch: null };
  let db: { close(): void; prepare(sql: string): { get(): unknown; all(): unknown[] } } | undefined;
  try {
    db = new (sqliteDatabase())(file, { readOnly: true });
    let integrity: 'ok' | 'damaged' = 'ok';
    try {
      const rows = db.prepare('PRAGMA integrity_check').all() as Array<{ integrity_check: string }>;
      if (rows.length !== 1 || rows[0]?.integrity_check !== 'ok') integrity = 'damaged';
    } catch (error) {
      return { integrity: 'damaged', fencingEpoch: null, error: message(error) };
    }
    let fencingEpoch: number | null = null;
    try {
      const row = db.prepare("SELECT value FROM meta WHERE key='fencing_epoch'").get() as { value: string } | undefined;
      if (row && typeof row.value === 'string' && /^(0|[1-9]\d*)$/.test(row.value)) {
        const epoch = Number(row.value);
        if (Number.isSafeInteger(epoch)) fencingEpoch = epoch;
      }
    } catch (error) {
      return { integrity, fencingEpoch: null, error: message(error) };
    }
    return { integrity, fencingEpoch };
  } catch (error) {
    return { integrity: 'damaged', fencingEpoch: null, error: message(error) };
  } finally {
    try { db?.close(); } catch { /* The copy is discarded with its directory. */ }
  }
}

function viewWith(main: string, wal?: string, shm?: string): SidecarView {
  return withOwnedTempDir('kith-observe-', (dir) => {
    const dest = path.join(dir, 'state.db');
    fs.copyFileSync(main, dest);
    if (wal) fs.copyFileSync(wal, `${dest}-wal`);
    if (shm && wal) fs.copyFileSync(shm, `${dest}-shm`);
    return inspectDatabase(dest);
  });
}

function isStraySidecar(name: string): boolean {
  if (name === 'state.db-wal' || name === 'state.db-shm' || name === 'state.db-journal') return false;
  return /^state.*\.db-(?:wal|shm|journal)$/.test(name);
}

function listStrays(coordDir: string): string[] {
  if (!fs.existsSync(coordDir)) return [];
  return fs.readdirSync(coordDir).filter((name) => {
    if (!isStraySidecar(name)) return false;
    try { return fs.statSync(path.join(coordDir, name)).isFile(); }
    catch { return false; }
  }).sort();
}

interface Judgement {
  diagnosis: WalDiagnosis;
  moveCanonical: boolean;
  moveStrays: string[];
  keepStrays: string[];
}

function judge(dbPath: string): Judgement {
  const coordDir = path.dirname(dbPath);
  const wal = `${dbPath}-wal`;
  const shm = `${dbPath}-shm`;
  const journal = `${dbPath}-journal`;
  const hasWal = fs.existsSync(wal);
  const hasShm = fs.existsSync(shm);
  const journalBytes = fs.existsSync(journal) ? fs.statSync(journal).size : 0;
  const strays = listStrays(coordDir);
  if (fs.existsSync(dbPath) && !hasWal && !hasShm && strays.length === 0 && journalBytes === 0) {
    return {
      diagnosis: {
        applicable: false,
        ok: true,
        verdict: 'none',
        detail: 'No WAL sidecars.',
        main: { integrity: 'ok', fencingEpoch: null },
        withWal: null,
        frameEpoch: null,
      },
      moveCanonical: false,
      moveStrays: [],
      keepStrays: [],
    };
  }
  const main = fs.existsSync(dbPath) ? viewWith(dbPath) : { integrity: 'absent' as const, fencingEpoch: null };
  const withWal = hasWal ? viewWith(dbPath, wal, hasShm ? shm : undefined) : null;
  const walOnly = hasWal ? viewWith(dbPath, wal) : null;
  let frameEpoch: number | null = null;
  if (hasWal) {
    try { frameEpoch = maxFencingEpochInWal(fs.readFileSync(wal)); }
    catch { frameEpoch = null; }
  }
  const base: WalDiagnosis = {
    applicable: fs.existsSync(dbPath) && (hasWal || hasShm || strays.length > 0 || journalBytes > 0),
    ok: true,
    verdict: 'none',
    detail: 'No WAL sidecars.',
    main,
    withWal: walOnly ?? withWal,
    frameEpoch,
  };
  if (!fs.existsSync(dbPath)) {
    return {
      diagnosis: { ...base, applicable: hasWal || hasShm || strays.length > 0, ok: false, verdict: 'uncertain', detail: 'Sidecars exist without state.db. They were left in place.' },
      moveCanonical: false, moveStrays: [], keepStrays: strays,
    };
  }
  if (main.integrity !== 'ok') {
    return {
      diagnosis: {
        ...base, ok: false, verdict: 'main-damaged',
        detail: `The main database failed integrity (${main.error ?? main.integrity}). Sidecars were left in place. Run kith repair only after preserving this directory; it will not discard them.`,
      },
      moveCanonical: false, moveStrays: [], keepStrays: strays,
    };
  }
  if (journalBytes > 0) {
    return {
      diagnosis: {
        ...base, applicable: true, ok: false, verdict: 'uncertain',
        detail: 'A rollback journal is present beside state.db. It was left in place because it may hold newer pages. Do not delete it.',
      },
      moveCanonical: false, moveStrays: [], keepStrays: strays,
    };
  }
  const replay = walOnly ?? withWal;
  let moveCanonical = false;
  let verdict: WalDiagnosis['verdict'] = 'none';
  let detail = 'No WAL sidecars.';
  const framesLookNewer = frameEpoch !== null && main.fencingEpoch !== null && frameEpoch > main.fencingEpoch;
  const sqliteEpoch = replay?.integrity === 'ok' ? replay.fencingEpoch : null;
  if (!hasWal && !hasShm) {
    verdict = 'none';
  } else if (!hasWal && hasShm) {
    moveCanonical = true;
    verdict = 'stale';
    detail = `state.db-shm has no WAL beside a healthy main file (fencing epoch ${main.fencingEpoch ?? 'unknown'}). Run \`kith repair\`. It copies a backup, then moves the SHM aside without deleting it.`;
  } else if (framesLookNewer || (sqliteEpoch !== null && main.fencingEpoch !== null && sqliteEpoch > main.fencingEpoch)) {
    verdict = 'newer';
    detail = `state.db-wal is newer than the checkpointed main file (epoch ${sqliteEpoch ?? frameEpoch}, main ${main.fencingEpoch}). It was kept.`;
  } else if (sqliteEpoch !== null && main.fencingEpoch !== null && sqliteEpoch === main.fencingEpoch && !framesLookNewer) {
    verdict = 'healthy';
    detail = `state.db-wal matches the main file (fencing epoch ${main.fencingEpoch}).`;
  } else if (sqliteEpoch !== null && main.fencingEpoch !== null && sqliteEpoch < main.fencingEpoch && !framesLookNewer) {
    moveCanonical = true;
    verdict = 'stale';
    detail = `Stale state.db-wal is older than the healthy main file (epoch ${main.fencingEpoch}; replaying the WAL shows ${sqliteEpoch}). Run \`kith repair\`. Repair copies a backup, then moves the WAL and SHM aside without deleting them.`;
  } else if (hasWal || hasShm) {
    verdict = 'uncertain';
    detail = 'The WAL sidecar could not be proved older or newer than the main file. A damaged replay can hide newer pages, so it was left in place. Do not delete it.';
  }
  const moveStrays: string[] = [];
  const keepStrays: string[] = [];
  const strayMightBeNewer = (view: SidecarView, frame: number | null): boolean => {
    if (main.fencingEpoch === null) return true;
    if (frame !== null && frame > main.fencingEpoch) return true;
    // Only a consistent SQLite read of an older epoch proves the stray is safe to move.
    if (view.integrity !== 'ok' || view.fencingEpoch === null) return true;
    return view.fencingEpoch >= main.fencingEpoch;
  };
  for (const name of strays) {
    const strayPath = path.join(coordDir, name);
    let frame: number | null = null;
    try { frame = maxFencingEpochInWal(fs.readFileSync(strayPath)); } catch { frame = null; }
    if (!name.endsWith('.db-wal')) {
      if (strayMightBeNewer({ integrity: 'damaged', fencingEpoch: null }, frame)) keepStrays.push(name);
      else moveStrays.push(name);
      continue;
    }
    const strayView = viewWith(dbPath, strayPath);
    if (strayMightBeNewer(strayView, frame)) keepStrays.push(name);
    else moveStrays.push(name);
  }
  if (moveStrays.length > 0 && (verdict === 'none' || verdict === 'healthy')) {
    verdict = 'stale';
    detail = `Stale sidecar ${moveStrays.join(', ')} is older than the main file and is not the live WAL. Run \`kith repair\`. Repair copies a backup, then moves it aside without deleting it.`;
  }
  const ok = verdict !== 'stale' && verdict !== 'uncertain';
  if (keepStrays.length && verdict === 'stale') {
    detail += ` Left in place because they may be newer: ${keepStrays.join(', ')}.`;
  }
  return {
    diagnosis: { ...base, applicable: base.applicable || moveStrays.length > 0, ok: verdict === 'stale' ? false : ok, verdict, detail },
    moveCanonical, moveStrays, keepStrays,
  };
}

export function diagnoseCoordinationWal(dbPath: string): WalDiagnosis {
  try {
    return judge(dbPath).diagnosis;
  } catch (error) {
    return {
      applicable: true, ok: false, verdict: 'uncertain', main: { integrity: 'damaged', fencingEpoch: null },
      withWal: null, frameEpoch: null,
      detail: `Could not inspect WAL sidecars (${message(error)}). They were left in place.`,
    };
  }
}

function linuxHolders(files: string[]): string[] {
  const wanted = new Set<string>();
  for (const file of files) {
    wanted.add(file);
    try { wanted.add(fs.realpathSync(file)); } catch { /* The path may already be canonical. */ }
  }
  const holders = new Set<string>();
  let pids: string[] = [];
  try { pids = fs.readdirSync('/proc').filter((name) => /^\d+$/.test(name)); }
  catch { return []; }
  for (const pid of pids) {
    if (pid === String(process.pid)) continue;
    let fds: string[] = [];
    try { fds = fs.readdirSync(`/proc/${pid}/fd`); }
    catch { continue; }
    for (const fd of fds) {
      let target = '';
      try { target = fs.readlinkSync(`/proc/${pid}/fd/${fd}`); }
      catch { continue; }
      if (target.endsWith(' (deleted)')) target = target.slice(0, -' (deleted)'.length);
      if (wanted.has(target)) holders.add(pid);
    }
  }
  return [...holders];
}

/** PIDs from one lsof invocation. Exit status 1 still lists holders when a sibling path only warned. */
export function interpretLsofOutput(
  status: number | null,
  stdout: string,
  stderr: string,
  selfPid = String(process.pid),
): { holders: string[]; checked: boolean } {
  const holders = [...new Set([...stdout.matchAll(/^p(\d+)$/gm)].map((match) => match[1]))]
    .filter((pid) => pid !== selfPid && pid !== '0');
  if (holders.length > 0) return { holders, checked: true };
  const warning = /warning|can't stat|permission denied|unknown file/i.test(stderr);
  if (warning || (status !== 0 && status !== 1)) return { holders: [], checked: false };
  return { holders: [], checked: true };
}

function lsofPaths(files: string[]): string[] {
  const paths = new Set<string>();
  for (const file of files) {
    paths.add(file);
    try { paths.add(fs.realpathSync(file)); } catch { /* Keep the path that exists. */ }
  }
  return [...paths];
}

function liveDatabaseFiles(files: string[]): string[] {
  const live = files.filter((file) => {
    const name = path.basename(file);
    return name === 'state.db' || name === 'state.db-wal' || name === 'state.db-shm' || name === 'state.db-journal';
  });
  return live.length > 0 ? live : files;
}

function lsofHolders(files: string[]): { holders: string[]; checked: boolean } {
  const holders = new Set<string>();
  let unclear = false;
  for (const file of lsofPaths(liveDatabaseFiles(files))) {
    // -n -P skips name lookups. -t prints one pid per line. One file per call so a
    // warning about `state (1).db-wal` cannot hide a holder of state.db, and so a
    // /tmp symlink and its /private/tmp target are both asked about.
    const result = spawnSync('lsof', ['-n', '-P', '-t', file], { encoding: 'utf8' });
    if (result.error) return { holders: [], checked: false };
    const stdout = (result.stdout ?? '').split(/\s+/).filter(Boolean).map((pid) => `p${pid}`).join('\n');
    const parsed = interpretLsofOutput(result.status, stdout, result.stderr ?? '');
    for (const pid of parsed.holders) holders.add(pid);
    if (!parsed.checked) unclear = true;
  }
  if (holders.size > 0) return { holders: [...holders], checked: true };
  if (unclear) return { holders: [], checked: false };
  return { holders: [], checked: true };
}

function windowsBusy(file: string): { busy: boolean; checked: boolean } {
  const literal = `'${file.replaceAll("'", "''")}'`;
  const script = `try { $fs = [System.IO.File]::Open(${literal}, 'Open', 'Read', 'None'); $fs.Dispose(); exit 0 } catch { exit 2 }`;
  const result = spawnSync('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command', script], { encoding: 'utf8' });
  if (result.error || (result.status !== 0 && result.status !== 2)) return { busy: false, checked: false };
  return { busy: result.status === 2, checked: true };
}

function openHolders(files: string[]): { holders: string[]; checked: boolean } {
  const existing = files.filter((file) => fs.existsSync(file));
  if (existing.length === 0) return { holders: [], checked: true };
  if (process.platform === 'linux' && fs.existsSync('/proc')) return { holders: linuxHolders(existing), checked: true };
  if (process.platform === 'darwin') return lsofHolders(existing);
  if (process.platform === 'win32') {
    for (const file of existing) {
      const state = windowsBusy(file);
      if (!state.checked) return { holders: [], checked: false };
      if (state.busy) return { holders: ['unknown'], checked: true };
    }
    return { holders: [], checked: true };
  }
  return { holders: [], checked: false };
}

function stamp(): string {
  const iso = new Date().toISOString();
  return iso.replace(/[-:]/g, '').replace(/\.(\d+)Z$/, '$1Z');
}

function sidecarFiles(dbPath: string): string[] {
  const coordDir = path.dirname(dbPath);
  const files = [dbPath];
  for (const suffix of CANONICAL_SIDECARS) {
    const file = dbPath + suffix;
    if (fs.existsSync(file)) files.push(file);
  }
  for (const name of listStrays(coordDir)) files.push(path.join(coordDir, name));
  return files;
}

export interface RepairOptions {
  /** Runs after the backup and the decision to move, immediately before the holder recheck. */
  beforeMove?: () => void;
}

export function repairCoordinationDatabase(directory: string, options: RepairOptions = {}): RepairReport {
  const layout = discoverRepository(directory);
  const dbPath = path.join(layout.coordDir, 'state.db');
  const notes: string[] = [];
  const report = (
    partial: Omit<RepairReport, 'repository' | 'database' | 'notes' | 'reason'> & { notes?: string[]; reason?: string }
  ): RepairReport => {
    const resolvedNotes = partial.notes ?? notes;
    return {
      repository: layout.checkoutRoot,
      database: dbPath,
      reason: partial.reason ?? resolvedNotes[0] ?? partial.action,
      notes: resolvedNotes,
      ...partial,
    };
  };
  if (!fs.existsSync(dbPath)) {
    const sidecars = CANONICAL_SIDECARS.some((suffix) => fs.existsSync(dbPath + suffix)) || listStrays(layout.coordDir).length > 0;
    return report({
      ok: false, action: 'refused', moved: [], kept: [],
      main: { integrity: 'absent', fencingEpoch: null },
      notes: [sidecars
        ? 'state.db is missing and sidecars were left in place. Nothing was created or deleted.'
        : 'No coordination database in this checkout. Nothing was created.'],
    });
  }
  const watched = sidecarFiles(dbPath);
  const holders = openHolders(watched);
  if (!holders.checked) {
    return report({
      ok: false, action: 'refused', moved: [], kept: [],
      main: { integrity: 'unchecked', fencingEpoch: null },
      notes: ['Could not prove that no process has the database open. Stop Kith clients and run kith repair again. Nothing was moved.'],
    });
  }
  if (holders.holders.length > 0) {
    return report({
      ok: false, action: 'refused', moved: [], kept: [],
      main: { integrity: 'unchecked', fencingEpoch: null },
      notes: [`A process has the coordination database open (${holders.holders.map((pid) => `pid ${pid}`).join(', ')}). Stop Kith clients and run kith repair again. Nothing was moved.`],
    });
  }
  const backupDir = detectCloudSyncProvider(layout.coordDir)
    ? path.join(os.tmpdir(), `kith-repair-backup-${path.basename(layout.checkoutRoot)}-${stamp()}`)
    : path.join(layout.coordDir, 'repair-backups', stamp());
  fs.mkdirSync(backupDir, { recursive: true, mode: 0o700 });
  try {
    const manifest: Array<{ name: string; bytes: number; sha256: string }> = [];
    for (const file of watched) {
      const name = path.basename(file);
      copyStable(file, path.join(backupDir, name));
      const info = fs.statSync(file);
      manifest.push({ name, bytes: info.size, sha256: sha256(file) });
    }
    fs.writeFileSync(path.join(backupDir, 'manifest.json'), JSON.stringify({ createdAt: new Date().toISOString(), files: manifest }, null, 2), { mode: 0o600 });
    fsyncDirectory(backupDir);
  } catch (error) {
    return report({
      ok: false, action: 'refused', backupDir, moved: [], kept: [],
      main: { integrity: 'unchecked', fencingEpoch: null },
      notes: [message(error)],
    });
  }
  const judged = judge(dbPath);
  const { diagnosis, moveCanonical, moveStrays, keepStrays } = judged;
  const kept = [
    ...(moveCanonical ? [] : CANONICAL_SIDECARS.filter((suffix) => fs.existsSync(dbPath + suffix)).map((suffix) => `state.db${suffix}`)),
    ...keepStrays,
  ];
  if (!moveCanonical && moveStrays.length === 0) {
    const action: RepairAction = diagnosis.verdict === 'none' ? 'nothing-to-do' : diagnosis.verdict === 'uncertain' || diagnosis.verdict === 'main-damaged' ? 'refused' : 'kept-sidecars';
    return report({
      ok: action !== 'refused', action, backupDir, moved: [], kept,
      main: { integrity: diagnosis.main.integrity, fencingEpoch: diagnosis.main.fencingEpoch },
      ...(diagnosis.withWal ? { withWal: { integrity: diagnosis.withWal.integrity, fencingEpoch: diagnosis.withWal.fencingEpoch, ...(diagnosis.withWal.error ? { error: diagnosis.withWal.error } : {}) } } : {}),
      notes: [diagnosis.detail, `Backup: ${backupDir}`],
    });
  }
  options.beforeMove?.();
  const again = openHolders(watched);
  if (!again.checked || again.holders.length > 0) {
    const who = again.holders.length ? again.holders.map((pid) => `pid ${pid}`).join(', ') : 'an unknown process';
    return report({
      ok: false, action: 'refused', backupDir, moved: [], kept,
      main: { integrity: diagnosis.main.integrity, fencingEpoch: diagnosis.main.fencingEpoch },
      notes: [`A process opened the coordination database after the backup was written (${who}). Nothing was moved. Stop Kith clients and run kith repair again.`, `Backup: ${backupDir}`],
    });
  }
  const asideDir = path.join(layout.coordDir, 'repair-aside', path.basename(backupDir));
  fs.mkdirSync(asideDir, { recursive: true, mode: 0o700 });
  const moved: string[] = [];
  const mainHash = sha256(dbPath);
  const toMove = [
    ...(moveCanonical ? CANONICAL_SIDECARS.filter((suffix) => fs.existsSync(dbPath + suffix)).map((suffix) => `state.db${suffix}`) : []),
    ...moveStrays,
  ];
  for (const name of toMove) {
    const from = path.join(layout.coordDir, name);
    const to = path.join(asideDir, name);
    fs.renameSync(from, to);
    moved.push(name);
  }
  try { fsyncDirectory(asideDir); } catch { /* The rename already placed the bytes. */ }
  try { fsyncDirectory(layout.coordDir); } catch { /* The rename already placed the bytes. */ }
  if (sha256(dbPath) !== mainHash) {
    notes.push('The main database bytes changed while sidecars were moved. Inspect the backup before using this checkout.');
  }
  const after = viewWith(dbPath);
  if (after.integrity !== 'ok' || after.fencingEpoch !== diagnosis.main.fencingEpoch) {
    return report({
      ok: false, action: 'refused', backupDir, asideDir, moved, kept: keepStrays,
      main: { integrity: after.integrity, fencingEpoch: after.fencingEpoch },
      notes: [`Moved ${moved.join(', ')} aside, but the main file did not read back as the healthy snapshot. Restore it from ${backupDir}.`, ...notes],
    });
  }
  return report({
    ok: true, action: 'moved-sidecars', backupDir, asideDir, moved, kept: keepStrays,
    main: { integrity: after.integrity, fencingEpoch: after.fencingEpoch },
    ...(diagnosis.withWal ? { withWal: { integrity: diagnosis.withWal.integrity, fencingEpoch: diagnosis.withWal.fencingEpoch, ...(diagnosis.withWal.error ? { error: diagnosis.withWal.error } : {}) } } : {}),
    notes: [diagnosis.detail, `Backup: ${backupDir}`, `Moved aside (not deleted): ${moved.join(', ')} → ${asideDir}`, ...notes],
  });
}
