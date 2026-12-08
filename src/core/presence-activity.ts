import crypto from 'node:crypto';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import type { DatabaseSync as SqliteDatabaseSync } from 'node:sqlite';
import { physicalPath } from './repository.js';

const require = createRequire(import.meta.url);

/**
 * Same id the auto-session hook stores. Kept here so fencing can read presence without importing the CLI.
 * SHA-1 is a stable public identifier, not a credential or a signature. Existing sessions are
 * `auto-<client>-<8 hex>`, so this digest cannot change.
 */
export function deterministicAgentId(client: string, sessionKey: string): string {
  const cleanClient = client.replace(/[^a-zA-Z0-9_-]/g, '').toLowerCase() || 'agent';
  // codeql[js/weak-cryptographic-algorithm]
  const hash = crypto.createHash('sha1').update(sessionKey).digest('hex').slice(0, 8);
  return `auto-${cleanClient}-${hash}`;
}

function presenceFile(home?: string): string {
  const raw = home || process.env.KITH_HOME || process.env.HOME || os.homedir();
  return path.join(physicalPath(raw), '.local/share/kith/presence.db');
}

/**
 * Last time each agent id was seen by its own presence hook.
 * Reads only. A missing database is an empty map, not an error.
 */
export function presenceLastSeenByAgent(repoCommonDir: string, home?: string): Map<string, number> {
  const map = new Map<string, number>();
  const file = presenceFile(home);
  if (!fs.existsSync(file)) return map;
  let db: SqliteDatabaseSync;
  try {
    const { DatabaseSync } = require('node:sqlite') as typeof import('node:sqlite');
    db = new DatabaseSync(file);
    db.exec('PRAGMA busy_timeout = 3000');
  } catch {
    return map;
  }
  try {
    const rows = db.prepare(`
      SELECT p.session_key, p.client, p.last_seen_at, c.agent_id
      FROM presence p
      LEFT JOIN capabilities c
        ON c.repo_common_dir = p.repo_common_dir AND c.session_key = p.session_key
      WHERE p.repo_common_dir = ?
    `).all(repoCommonDir) as Array<{ session_key: string; client: string; last_seen_at: number; agent_id: string | null }>;
    for (const row of rows) {
      const agentId = row.agent_id || deterministicAgentId(String(row.client), String(row.session_key));
      const seen = Number(row.last_seen_at);
      if ((map.get(agentId) ?? 0) < seen) map.set(agentId, seen);
    }
  } catch {
    return map;
  } finally {
    try { db.close(); } catch { /* already closed */ }
  }
  return map;
}
