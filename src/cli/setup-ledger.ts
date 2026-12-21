import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { discoverRepository, isWithin, physicalPath } from '../core/repository.js';

export type SetupPlan = Map<string, { content: string; mode?: number }>;

interface LedgerEntry {
  before: string | null;
  after: string;
  beforeMode: number | null;
  afterMode: number;
  drifted?: boolean;
}

interface SetupLedger {
  version: 1;
  root: string;
  files: Record<string, LedgerEntry>;
}

export interface UninstallReport {
  ok: boolean;
  dryRun: boolean;
  restored: string[];
  removed: string[];
  needsReview: string[];
  retained: string[];
}

function resolveSetupTarget(root: string, name: string): string {
  const isCoordPath = name.startsWith(`.coord${path.sep}`);
  const isAllowedShim = /^\.coord[/\\]bin[/\\](npm|pnpm|yarn)$/.test(name);
  if (path.isAbsolute(name) || (isCoordPath && !isAllowedShim)) {
    throw new Error('Invalid setup ledger path');
  }
  const target = path.resolve(root, name);
  if (!isWithin(root, target) || target === root || physicalPath(target) !== target) {
    throw new Error(`Setup path is redirected or outside repository: ${name}`);
  }
  return target;
}

function ledgerFilePath(root: string, coordDir: string): string {
  const dir = path.join(coordDir, 'setup');
  if (physicalPath(coordDir) !== coordDir || physicalPath(dir) !== dir) {
    throw new Error('Setup state is redirected');
  }
  const hash = crypto.createHash('sha256').update(root).digest('hex');
  const file = path.join(dir, `${hash}.json`);
  if (physicalPath(file) !== file) {
    throw new Error('Setup ledger is redirected');
  }
  return file;
}

function isBase64OrNull(value: unknown): value is string | null {
  if (value === null) return true;
  if (typeof value !== 'string') return false;
  return Buffer.from(value, 'base64').toString('base64') === value;
}

function isValidModeOrNull(value: unknown): value is number | null {
  if (value === null) return true;
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= 0o777;
}

function readLedger(root: string, coordDir: string): SetupLedger {
  const file = ledgerFilePath(root, coordDir);
  if (!fs.existsSync(file)) {
    return { version: 1, root, files: {} };
  }
  const value = JSON.parse(fs.readFileSync(file, 'utf8')) as SetupLedger;
  if (
    value.version !== 1 ||
    value.root !== root ||
    !value.files ||
    typeof value.files !== 'object' ||
    Array.isArray(value.files)
  ) {
    throw new Error('Unsupported setup ledger; preserve it before manual repair');
  }

  for (const [name, entry] of Object.entries(value.files)) {
    resolveSetupTarget(root, name);
    const valid =
      Boolean(entry) &&
      typeof entry.after === 'string' &&
      isBase64OrNull(entry.after) &&
      isBase64OrNull(entry.before) &&
      isValidModeOrNull(entry.afterMode) &&
      isValidModeOrNull(entry.beforeMode) &&
      (entry.before === null) === (entry.beforeMode === null);
    if (!valid) {
      throw new Error('Damaged setup ledger; preserve it before manual repair');
    }
  }
  return value;
}

function persistLedger(root: string, coordDir: string, ledger: SetupLedger): void {
  const file = ledgerFilePath(root, coordDir);
  const temp = `${file}.${crypto.randomBytes(6).toString('hex')}.tmp`;
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });

  const fd = fs.openSync(temp, 'wx', 0o600);
  try {
    fs.writeFileSync(fd, `${JSON.stringify(ledger, null, 2)}\n`);
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
  fs.renameSync(temp, file);

  // Node cannot open directory handles for fsync on Windows; the backup file itself is flushed above.
  const dirsToSync = process.platform === 'win32' ? [] : [path.dirname(file), coordDir];
  for (const parent of dirsToSync) {
    const dirFd = fs.openSync(parent, 'r');
    try {
      fs.fsyncSync(dirFd);
    } finally {
      fs.closeSync(dirFd);
    }
  }
}

function acquireSetupLock(coordDir: string): () => void {
  const file = path.join(coordDir, 'setup.lock');
  const fd = fs.openSync(file, 'wx', 0o600);
  fs.writeFileSync(fd, JSON.stringify({ pid: process.pid }));
  return () => {
    fs.closeSync(fd);
    fs.unlinkSync(file);
  };
}

/** Backups are private, persisted before client writes, and never interpreted as commands. */
export function applySetupPlan(
  root: string,
  coordDir: string,
  plan: SetupPlan,
  warnings: string[]
): void {
  const release = acquireSetupLock(coordDir);
  try {
    const ledger = readLedger(root, coordDir);
    const observed = new Map<string, { bytes: string | null; mode: number | null }>();

    for (const [name, planned] of plan) {
      const relative = path.relative(root, path.isAbsolute(name) ? name : path.join(root, name));
      const target = resolveSetupTarget(root, relative);
      const exists = fs.existsSync(target);
      const current = exists ? fs.readFileSync(target).toString('base64') : null;
      const mode = exists ? fs.statSync(target).mode & 0o777 : null;
      const previous = ledger.files[relative];

      observed.set(relative, { bytes: current, mode });

      const hasDrifted =
        previous &&
        (previous.drifted || previous.after !== current || previous.afterMode !== mode);

      if (hasDrifted) {
        previous.drifted = true;
        warnings.push(`User changes in ${relative} will be preserved by uninstall; review that file manually.`);
      } else {
        const defaultMode =
          process.platform === 'win32'
            ? 0o666
            : (planned.mode ?? 0o666) & ~process.umask();
        ledger.files[relative] = {
          before: previous ? previous.before : current,
          after: Buffer.from(planned.content).toString('base64'),
          beforeMode: previous ? previous.beforeMode : mode,
          afterMode: mode ?? defaultMode,
        };
      }
    }

    persistLedger(root, coordDir, ledger);

    for (const [name, planned] of plan) {
      const relative = path.relative(root, path.isAbsolute(name) ? name : path.join(root, name));
      const target = resolveSetupTarget(root, relative);
      const snapshot = observed.get(relative)!;
      const current = fs.existsSync(target) ? fs.readFileSync(target).toString('base64') : null;
      const mode = fs.existsSync(target) ? fs.statSync(target).mode & 0o777 : null;

      if (current !== snapshot.bytes || mode !== snapshot.mode) {
        throw new Error(`Configuration changed during setup: ${relative}; preserve the setup ledger before retrying`);
      }

      fs.mkdirSync(path.dirname(target), { recursive: true });
      fs.writeFileSync(target, planned.content, { encoding: 'utf8', mode: planned.mode });
    }
  } finally {
    release();
  }
}

/** Restore only exact recorded Kith writes. Leave database, recovery copies, ignored-state rule and edited files intact. */
export function uninstallKith(directory = process.cwd(), dryRun = false): UninstallReport {
  const layout = discoverRepository(directory);
  const root = layout.checkoutRoot;
  if (physicalPath(layout.coordDir) !== layout.coordDir) {
    throw new Error('Coordination directory is redirected');
  }

  const report: UninstallReport = {
    ok: true,
    dryRun,
    restored: [],
    removed: [],
    needsReview: [],
    retained: [layout.coordDir, '.gitignore'],
  };
  if (!fs.existsSync(layout.coordDir)) return report;

  const release = dryRun ? () => {} : acquireSetupLock(layout.coordDir);
  try {
    const ledger = readLedger(root, layout.coordDir);
    for (const [name, entry] of Object.entries(ledger.files)) {
      if (name === '.gitignore') continue;

      const target = resolveSetupTarget(root, name);
      const exists = fs.existsSync(target);
      const current = exists ? fs.readFileSync(target).toString('base64') : null;

      if (current === entry.before) {
        if (!dryRun) delete ledger.files[name];
        continue;
      }

      const currentMode = exists ? fs.statSync(target).mode & 0o777 : null;
      const matchesRecorded =
        !entry.drifted &&
        exists &&
        current === entry.after &&
        currentMode === entry.afterMode;

      if (!matchesRecorded) {
        report.needsReview.push(name);
        continue;
      }

      if (entry.before === null) {
        report.removed.push(name);
        if (!dryRun) fs.unlinkSync(target);
      } else {
        report.restored.push(name);
        if (!dryRun) {
          fs.writeFileSync(target, Buffer.from(entry.before, 'base64'));
          fs.chmodSync(target, entry.beforeMode!);
        }
      }

      if (!dryRun) delete ledger.files[name];
    }

    report.ok = report.needsReview.length === 0;
    if (!dryRun) persistLedger(root, layout.coordDir, ledger);
    return report;
  } finally {
    release();
  }
}
