/**
 * Coordination-state failures are Kith's own: the database cannot be opened or read,
 * the schema or fencing counter does not validate, or SQLite reports damage.
 * They are not a conflict with another agent.
 */
const COORDINATION_STATE_ERROR = /fencing counter|coordination schema|coordination database|coordination directory|coordination subdirectory|coordination state|Damaged coordination|Preserve the database|database disk image is malformed|file is not a database|unable to open database|database is locked|SQLITE_(?:CORRUPT|NOTADB|CANTOPEN|IOERR|BUSY|LOCKED)|recovery state|Empty coordination database|Unsupported coordination schema|Incomplete coordination schema|Missing coordination/i;

export function isCoordinationStateError(error: unknown): boolean {
  const message = error instanceof Error ? error.message : String(error);
  return COORDINATION_STATE_ERROR.test(message);
}
