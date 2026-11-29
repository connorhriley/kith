import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

const INCOMPLETE_LOCK_MS = 2_000;

export interface ProcessLockRecord {
  pid?: number;
  startedAt?: number;
}

/** Wall-clock start of `pid`, or null when the platform cannot say. */
export function processStartedAtMs(pid: number): number | null {
  if (!Number.isSafeInteger(pid) || pid <= 0) return null;
  try {
    if (process.platform === 'linux') {
      const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
      const ticks = Number(stat.slice(stat.lastIndexOf(')') + 2).trimStart().split(' ')[19]);
      const btime = Number(/\bbtime\s+(\d+)/.exec(fs.readFileSync('/proc/stat', 'utf8'))?.[1]);
      if (!Number.isFinite(ticks) || !Number.isFinite(btime)) return null;
      return btime * 1000 + (ticks * 1000) / 100;
    }
    if (process.platform === 'darwin') {
      const out = execFileSync('ps', ['-o', 'lstart=', '-p', String(pid)], {
        encoding: 'utf8', timeout: 1500, stdio: ['ignore', 'pipe', 'ignore'],
        env: { ...process.env, LC_ALL: 'C' },
      }).trim();
      const parsed = Date.parse(out);
      return Number.isFinite(parsed) ? parsed : null;
    }
    if (process.platform === 'win32') {
      const powershell = path.join(process.env.SystemRoot ?? 'C:\\Windows', 'System32', 'WindowsPowerShell', 'v1.0', 'powershell.exe');
      const ticks = execFileSync(powershell, ['-NoProfile', '-NonInteractive', '-Command',
        `([System.Diagnostics.Process]::GetProcessById(${pid})).StartTime.ToUniversalTime().Ticks.ToString([System.Globalization.CultureInfo]::InvariantCulture)`],
        { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], timeout: 15000, windowsHide: true }).trim();
      if (!/^\d+$/.test(ticks)) return null;
      return Number(ticks) / 10_000 - 62135596800000;
    }
  } catch {
    return null;
  }
  return null;
}

/**
 * True when a pid lock file cannot belong to a live owner: unreadable and old,
 * a dead pid, or a pid whose process started after the lock was taken.
 */
export function processLockIsStale(lockPath: string, now = Date.now()): boolean {
  let text = '';
  let mtime = 0;
  try {
    mtime = fs.statSync(lockPath).mtimeMs;
    text = fs.readFileSync(lockPath, 'utf8');
  } catch {
    return false;
  }
  let raw: ProcessLockRecord;
  try {
    raw = JSON.parse(text) as ProcessLockRecord;
  } catch {
    return mtime > 0 && now - mtime > INCOMPLETE_LOCK_MS;
  }
  const pid = raw?.pid;
  if (!Number.isSafeInteger(pid) || (pid ?? 0) <= 0) {
    const stamp = typeof raw?.startedAt === 'number' ? raw.startedAt : mtime;
    return now - stamp > INCOMPLETE_LOCK_MS;
  }
  try {
    process.kill(pid!, 0);
  } catch (error) {
    return (error as NodeJS.ErrnoException).code === 'ESRCH';
  }
  if (typeof raw.startedAt !== 'number') return false;
  const started = processStartedAtMs(pid!);
  if (started === null) return false;
  return started > raw.startedAt + 1000;
}
