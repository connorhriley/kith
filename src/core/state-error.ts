/**
 * The coordination database is unreadable or its stored state is invalid:
 * schema, fencing counter, corruption, or a SQLite open/read failure.
 * A locked database, a symlink refusal, and legacy checkout-local state are not this error.
 */
export class CoordinationStateError extends Error {
  readonly code: 'schema' | 'fencing' | 'corrupt' | 'unreadable';

  constructor(message: string, code: CoordinationStateError['code']) {
    super(message);
    this.name = 'CoordinationStateError';
    this.code = code;
  }
}

/** SQLite primary result codes. Extended codes keep this value in the low byte. */
const SQLITE_BUSY = 5;
const SQLITE_LOCKED = 6;
const SQLITE_IOERR = 10;
const SQLITE_CORRUPT = 11;
const SQLITE_CANTOPEN = 14;
const SQLITE_NOTADB = 26;

const UNREADABLE_SQLITE = new Set([SQLITE_IOERR, SQLITE_CORRUPT, SQLITE_CANTOPEN, SQLITE_NOTADB]);

function sqlitePrimaryCode(error: unknown): number | null {
  if (!error || typeof error !== 'object') return null;
  const errcode = (error as { errcode?: unknown }).errcode;
  if (typeof errcode !== 'number' || !Number.isInteger(errcode)) return null;
  return errcode & 0xff;
}

export function isCoordinationStateError(error: unknown): boolean {
  if (error instanceof CoordinationStateError) return true;
  const code = sqlitePrimaryCode(error);
  if (code === null || code === SQLITE_BUSY || code === SQLITE_LOCKED) return false;
  return UNREADABLE_SQLITE.has(code);
}

/** Another connection holds the database. This is contention, not unreadable state. */
export function isDatabaseLockError(error: unknown): boolean {
  const code = sqlitePrimaryCode(error);
  if (code === SQLITE_BUSY || code === SQLITE_LOCKED) return true;
  const message = error instanceof Error ? error.message : String(error);
  return /database is locked|SQLITE_BUSY|SQLITE_LOCKED/i.test(message);
}

/** Column probes must not turn a lock error into a schema failure. */
export function columnCheckError(table: string, error: unknown): Error {
  if (isDatabaseLockError(error)) return error instanceof Error ? error : new Error(String(error));
  return new CoordinationStateError(`Incomplete coordination schema (${table}). Preserve the database before repair.`, 'schema');
}
