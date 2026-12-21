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
