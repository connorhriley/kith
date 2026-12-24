import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sqliteDatabase } from './db.js';
import { FencingAndAgentManager } from './fencing.js';

/** Marker inside a temp directory this process created. The sweep uses it to keep a live owner. */
export const KITH_TEMP_OWNER_FILE = '.kith-owner.json';
/** Leftover conflict snapshots older than this are removed. A live owner is kept. */
export const OBSERVE_TEMP_MAX_AGE_MS = 60 * 60 * 1000;

const TEMP_DIR_NAME = /^(?:kith-observe|kith-merge-probe)-[A-Za-z0-9]+$/;
const WAL_COMPACT_MIN_BYTES = 1_048_576;

interface OwnerMarker {
  pid: number;
  startTime: string | null;
  createdAt: number;
}

const live = new Set<string>();
const swept = new Set<string>();
let signalsInstalled = false;

function cleanupTracked(): void {
  for (const dir of [...live]) {
    live.delete(dir);
    try { fs.rmSync(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 50 }); } catch { /* The startup sweep removes anything still left. */ }
  }
}

function installSignalCleanup(): void {
  if (signalsInstalled) return;
  signalsInstalled = true;
  const onSignal = (signal: NodeJS.Signals) => {
    cleanupTracked();
    const others = process.listeners(signal).filter((listener) => listener !== onSignal);
    if (others.length === 0) process.exit(signal === 'SIGINT' ? 130 : 143);
  };
  process.on('SIGINT', onSignal);
  process.on('SIGTERM', onSignal);
  // process.exit and an uncaught exception skip finally blocks. This still runs.
  process.on('exit', cleanupTracked);
}

function ownStartTime(): string | null {
  try { return FencingAndAgentManager.getProcessStartTime(process.pid); }
  catch { return null; }
}

/** A private directory that is removed on success, failure, process.exit, SIGINT, and SIGTERM. */
export function createOwnedTempDir(prefix: string, parent = os.tmpdir()): string {
  installSignalCleanup();
  const dir = fs.mkdtempSync(path.join(parent, prefix));
  live.add(dir);
  const marker: OwnerMarker = { pid: process.pid, startTime: ownStartTime(), createdAt: Date.now() };
  try {
    fs.writeFileSync(path.join(dir, KITH_TEMP_OWNER_FILE), JSON.stringify(marker), { mode: 0o600 });
  } catch { /* This process still tracks the directory, and age covers a crash before the marker exists. */ }
  return dir;
}

export function removeOwnedTempDir(dir: string): void {
  live.delete(dir);
  try {
    fs.rmSync(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 50 });
  } catch {
    // The sweep keeps a directory whose marker names a live process. This snapshot is
    // already abandoned, so the next sweep can remove it without waiting an hour.
    try {
      fs.writeFileSync(path.join(dir, KITH_TEMP_OWNER_FILE), JSON.stringify({ pid: -1, startTime: null, createdAt: 0 }));
    } catch { /* The directory's age still bounds the leak. */ }
    live.add(dir);
  }
}

export function withOwnedTempDir<T>(prefix: string, fn: (dir: string) => T, parent?: string): T {
  const dir = createOwnedTempDir(prefix, parent);
  try {
    return fn(dir);
  } finally {
    removeOwnedTempDir(dir);
  }
}

function readMarker(dir: string): OwnerMarker | null {
  try {
    const raw = JSON.parse(fs.readFileSync(path.join(dir, KITH_TEMP_OWNER_FILE), 'utf8')) as Partial<OwnerMarker>;
    if (!raw || typeof raw !== 'object' || typeof raw.pid !== 'number' || !Number.isSafeInteger(raw.pid)) return null;
    return {
      pid: raw.pid,
      startTime: typeof raw.startTime === 'string' && raw.startTime ? raw.startTime : null,
      createdAt: typeof raw.createdAt === 'number' ? raw.createdAt : Number.NaN,
    };
  } catch {
    return null;
  }
}

function markerIsLive(marker: OwnerMarker): boolean {
  if (!Number.isSafeInteger(marker.pid) || marker.pid <= 0) return false;
  if (marker.startTime) {
    try { return FencingAndAgentManager.isProcessAlive(marker.pid, marker.startTime); }
    catch { return false; }
  }
  return marker.pid === process.pid;
}

/**
 * Delete leftover `kith-observe-*` and `kith-merge-probe-*` directories in `directory`.
 * A directory younger than an hour is kept. An older one is kept only when its marker
 * names a process that is still alive, so a long read is not removed out from under it.
 * A marker with a negative pid was abandoned after a failed delete and is removed
 * on the next sweep even when the directory is younger than an hour.
 * Directories with no marker are the leaks left by older releases; the name is how Kith
 * recognizes them.
 */
export function sweepStaleKithTempDirs(directory = os.tmpdir(), options: { maxAgeMs?: number; now?: number } = {}): number {
  const maxAgeMs = options.maxAgeMs ?? OBSERVE_TEMP_MAX_AGE_MS;
  const now = options.now ?? Date.now();
  let entries: fs.Dirent[];
  try { entries = fs.readdirSync(directory, { withFileTypes: true }); }
  catch { return 0; }
  let removed = 0;
  for (const entry of entries) {
    if (!TEMP_DIR_NAME.test(entry.name) || entry.isSymbolicLink() || !entry.isDirectory()) continue;
    const full = path.join(directory, entry.name);
    if (live.has(full)) continue;
    const marker = readMarker(full);
    const abandoned = Boolean(marker && marker.pid < 0);
    if (!abandoned) {
      if (marker && markerIsLive(marker)) continue;
      const createdAt = marker && Number.isFinite(marker.createdAt) ? marker.createdAt : fs.statSync(full).mtimeMs;
      if (now - createdAt < maxAgeMs) continue;
    }
    try {
      fs.rmSync(full, { recursive: true, force: true, maxRetries: 3, retryDelay: 50 });
      removed++;
    } catch { /* Leave a directory another process is already removing. */ }
  }
  return removed;
}

/** One sweep per directory per process. Safe to call from every command and hook. */
export function sweepStaleKithTempDirsOnce(directory = os.tmpdir()): void {
  let key = directory;
  try { key = fs.realpathSync(directory); } catch { return; }
  if (swept.has(key)) return;
  swept.add(key);
  try { sweepStaleKithTempDirs(directory); } catch { /* Cleanup must not break the command that triggered it. */ }
}

function copySnapshotFile(src: string, dest: string): void {
  // Use COPYFILE_FICLONE_FORCE so APFS clones atomically or fails immediately without
  // falling back to libuv's uv_fs_copyfile (which can spin forever on macOS if SQLite
  // truncates state.db-wal mid-copy).
  const forceClone = fs.constants.COPYFILE_FICLONE_FORCE;
  if (typeof forceClone === 'number') {
    try {
      fs.copyFileSync(src, dest, forceClone);
      return;
    } catch { /* Reflink unavailable on this filesystem or file; stream copy below. */ }
  }
  const srcFd = fs.openSync(src, fs.constants.O_RDONLY | (fs.constants.O_NOFOLLOW ?? 0));
  const destFd = fs.openSync(dest, fs.constants.O_WRONLY | fs.constants.O_CREAT | fs.constants.O_TRUNC, 0o600);
  try {
    const buf = Buffer.allocUnsafe(256 * 1024);
    for (;;) {
      const read = fs.readSync(srcFd, buf, 0, buf.length, null);
      if (read <= 0) break;
      let offset = 0;
      while (offset < read) {
        const written = fs.writeSync(destFd, buf, offset, read - offset);
        if (written <= 0) throw new Error('Short write while copying coordination snapshot');
        offset += written;
      }
    }
  } finally {
    fs.closeSync(destFd);
    fs.closeSync(srcFd);
  }
}

function sqlString(value: string): string {
  return `'${value.replaceAll("'", "''")}'`;
}

/**
 * Copy `state.db` and its sidecars into `scratch` without opening the original.
 * A WAL that is still large because a reader blocked checkpoint is then compacted
 * to the logical database, so the directory is not a second copy of that WAL.
 * The original files are not opened and their bytes are left unchanged.
 */
export function snapshotCoordinationDatabase(
  sourceDb: string,
  scratch: string,
  options: { compactWal?: boolean } = {}
): void {
  for (const suffix of ['', '-wal', '-shm', '-journal']) {
    const src = sourceDb + suffix;
    if (!fs.existsSync(src)) continue;
    const info = fs.lstatSync(src);
    if (info.isSymbolicLink() || !info.isFile()) throw new Error('Database or sidecar is redirected or not a regular file');
    const dest = path.join(scratch, `state.db${suffix}`);
    copySnapshotFile(src, dest);
    fs.chmodSync(dest, 0o600);
  }
  if (options.compactWal !== false) {
    compactWalSnapshot(path.join(scratch, 'state.db'));
  }
}

function compactWalSnapshot(dbFile: string): void {
  const wal = `${dbFile}-wal`;
  if (!fs.existsSync(wal)) return;
  const walSize = fs.statSync(wal).size;
  const dbSize = fs.existsSync(dbFile) ? fs.statSync(dbFile).size : 0;
  // Only compact when a checkpoint-blocked WAL actually outweighs the base DB.
  // Running VACUUM INTO on a large base DB with a small WAL rewrites hundreds of MB
  // for a throwaway temp directory and adds seconds of latency.
  if (walSize <= WAL_COMPACT_MIN_BYTES || walSize <= dbSize) return;
  const compact = `${dbFile}.compact`;
  let opened: { close(): void; exec(sql: string): void } | undefined;
  try {
    const DatabaseSync = sqliteDatabase();
    opened = new DatabaseSync(dbFile, { readOnly: true });
    opened.exec(`VACUUM INTO ${sqlString(compact)}`);
  } catch {
    fs.rmSync(compact, { force: true });
    return;
  } finally {
    try { opened?.close(); } catch { /* Compaction already finished or never started. */ }
  }
  let compactSize = 0;
  try { compactSize = fs.statSync(compact).size; } catch { return; }
  const rawSize = ['', '-wal', '-shm', '-journal'].reduce((sum, suffix) => {
    const file = dbFile + suffix;
    return sum + (fs.existsSync(file) ? fs.statSync(file).size : 0);
  }, 0);
  if (compactSize <= 0 || compactSize >= rawSize) {
    fs.rmSync(compact, { force: true });
    return;
  }
  for (const suffix of ['', '-wal', '-shm', '-journal']) fs.rmSync(dbFile + suffix, { force: true });
  fs.renameSync(compact, dbFile);
  fs.chmodSync(dbFile, 0o600);
}
