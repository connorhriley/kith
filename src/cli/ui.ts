/**
 * Minimal, zero-dependency ANSI terminal styling.
 * Automatically disables escape codes when output is not a TTY,
 * when NO_COLOR is set, or when TERM=dumb.
 */
export function isColorEnabled(stream: { isTTY?: boolean } = process.stdout): boolean {
  if (process.env.NO_COLOR !== undefined && process.env.NO_COLOR !== '') return false;
  if (process.env.FORCE_COLOR === '0') return false;
  if (process.env.FORCE_COLOR && process.env.FORCE_COLOR !== '0') return true;
  if (process.env.TERM === 'dumb') return false;
  return Boolean(stream.isTTY);
}

function wrap(code: string, text: string, enabled: boolean): string {
  return enabled ? `\x1b[${code}m${text}\x1b[0m` : text;
}

export function createTheme(enabled = isColorEnabled()) {
  return {
    enabled,
    bold: (s: string) => wrap('1', s, enabled),
    dim: (s: string) => wrap('2', s, enabled),
    green: (s: string) => wrap('32', s, enabled),
    red: (s: string) => wrap('31', s, enabled),
    yellow: (s: string) => wrap('33', s, enabled),
    cyan: (s: string) => wrap('36', s, enabled),
    blue: (s: string) => wrap('34', s, enabled),
    ok: (s = '✓') => wrap('32', s, enabled),
    warn: (s = '!') => wrap('33', s, enabled),
    err: (s = '!') => wrap('31', s, enabled),
    dot: (s = '·') => wrap('2', s, enabled),
  };
}
