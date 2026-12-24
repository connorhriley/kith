import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

/** Resolve both the bundled/split CLI and source-test layout, without machine-specific paths. */
export function installedCliPath(): string {
  for (const relative of ['./cli/index.js', './index.js', '../cli/index.js', '../../dist/cli/index.js']) {
    const file = fileURLToPath(new URL(relative, import.meta.url));
    if (path.basename(path.dirname(file)) === 'cli' && path.basename(file) === 'index.js' && fs.existsSync(file)) {
      return fs.realpathSync(file);
    }
  }
  throw new Error('Build or install Kith before configuring clients.');
}

/**
 * Prefer a version-stable symlink (such as `/opt/homebrew/bin/node` or `/usr/local/bin/node`)
 * over a versioned Homebrew Cellar path (`/opt/homebrew/Cellar/node/26.15.1_2/bin/node`) when
 * both resolve to the exact same running Node binary. Burning a Cellar patch version into
 * client hooks, MCP configs, and LaunchAgents breaks every client on the next `brew upgrade node`.
 */
export function stableNodeExecPath(execPath = process.execPath): string {
  if (process.platform === 'win32') return execPath;
  let real: string;
  try {
    real = fs.realpathSync(execPath);
  } catch {
    return execPath;
  }
  const cellarMatch = /^(.*)\/Cellar\/(node(?:@[^/]+)?)\/[^/]+\/bin\/node$/.exec(real);
  if (!cellarMatch) return execPath;
  const [, prefix, formula] = cellarMatch;
  const candidates = formula === 'node'
    ? [path.join(prefix, 'bin/node'), path.join(prefix, 'opt/node/bin/node')]
    : [path.join(prefix, `opt/${formula}/bin/node`), path.join(prefix, 'bin/node')];
  for (const candidate of candidates) {
    try {
      if (fs.existsSync(candidate) && fs.realpathSync(candidate) === real) {
        return candidate;
      }
    } catch { /* Try next candidate. */ }
  }
  return execPath;
}
