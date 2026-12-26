import fs from 'node:fs';
import {parse, type ParseError} from 'jsonc-parser';
import os from 'node:os';
import path from 'node:path';
import {execFile} from 'node:child_process';
import {promisify} from 'node:util';
const execute = promisify(execFile);
export function supportedNode(version: string): boolean {
  const [major, minor] = version.replace(/^v/, '').split('.').map(Number);
  return major >= 24 || major === 22 && minor >= 13;
}
const PRESERVED_KITH_ENV = new Set(['KITH_HOME', 'KITH_STATE_DIR', 'KITH_SOCKET']);
export function cleanEnvironment(): NodeJS.ProcessEnv {
  return Object.fromEntries(Object.entries(process.env).filter(([key]) =>
    (PRESERVED_KITH_ENV.has(key) || !key.startsWith('KITH_')) &&
    !['CLAUDE_PROJECT_DIR', 'GIT_DIR', 'GIT_WORK_TREE', 'GIT_COMMON_DIR', 'GIT_INDEX_FILE'].includes(key)
  ));
}
export async function resolveKithBinary(configured: string, cwd: string): Promise<string> {
  if (configured && !path.isAbsolute(configured)) throw new Error('kith.binaryPath must be an absolute path.');
  const name = process.platform === 'win32' ? 'kith.exe' : 'kith';
  const home = process.env.KITH_HOME || process.env.HOME || os.homedir();
  const candidates = configured ? [configured] : [
    path.join(home, '.local/share/kith/bin', name),
    path.join(cwd, '../../bin', name),
    ...(process.env.PATH ?? '').split(path.delimiter).filter(Boolean).map(dir => path.join(dir, name)),
    ...(process.platform === 'win32' ? [] : ['/opt/homebrew/bin/kith', '/usr/local/bin/kith', '/usr/bin/kith']),
  ];
  for (const candidate of new Set(candidates)) {
    if (!path.isAbsolute(candidate) || !fs.existsSync(candidate)) continue;
    try {
      const {stdout} = await execute(candidate, ['--version'], {cwd, env: cleanEnvironment(), timeout: 4000, maxBuffer: 8192, windowsHide: true});
      if (/^\d+\.\d+\.\d+/.test(stdout.trim())) return fs.realpathSync.native(candidate);
    } catch { /* Try next installed kith binary. */ }
  }
  throw new Error('Kith binary not found. Install via `brew install connorhriley/tap/kith` or set Kith: Binary Path.');
}
export async function resolveNode(configured: string, cwd: string): Promise<string> {
  return resolveKithBinary(configured, cwd);
}
export async function runText(executable: string, launcher: string, args: string[], signal: AbortSignal): Promise<string> {
  const argv = launcher ? [launcher, ...args] : args;
  const {stdout} = await execute(executable, argv, {env: {...cleanEnvironment(), GIT_OPTIONAL_LOCKS:'0'}, timeout: 30000, maxBuffer: 4 * 1024 * 1024, windowsHide: true, signal});
  return stdout;
}
export async function runJson(node: string, launcher: string, args: string[], signal: AbortSignal): Promise<Record<string, any>> {
  try {
    const stdout = await runText(node, launcher, args, signal);
    return JSON.parse(stdout);
  } catch (error) {
    // Incomplete scans and doctor findings deliberately return nonzero with usable JSON details.
    const stdout = (error as {stdout?: string}).stdout;
    if (stdout) { try { const value = JSON.parse(stdout); if (value.complete === false || value.state === 'unavailable' || value.ok === false) return value; } catch {} }
    throw new Error(signal.aborted ? 'Observation stopped.' : 'Kith observation failed or timed out. Run Kith: Refresh to retry.');
  }
}
export function existingKith(files: string[]): string | undefined {
  for (const file of files) {
    if (!fs.existsSync(file)) continue;
    try {
      const errors: ParseError[]=[];
      const value = parse(fs.readFileSync(file, 'utf8'), errors, {allowTrailingComma:true});
      if(errors.length) throw new Error('Invalid JSONC');
      if ([value?.mcpServers,value?.servers,value?.mcp?.servers].some(entries=>entries&&typeof entries==='object'&&Object.keys(entries).some(key=>['kith','kith-editor'].includes(key.toLowerCase())))) return file;
    }
    catch { throw new Error(`MCP configuration cannot be read: ${file}. It was left unchanged.`); }
  }
  return undefined;
}
export function globalSetupSummary(home = os.homedir()): { claudeHooks: boolean; cursorHooks: boolean; autostart: boolean } {
  const readJson = (file: string): any => {
    try { return fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : undefined; }
    catch { return undefined; }
  };
  const claude = readJson(path.join(home, '.claude/settings.json'));
  const claudePre = Array.isArray(claude?.hooks?.PreToolUse) ? claude.hooks.PreToolUse : [];
  const claudeHooks = claudePre.some((e: any) => Array.isArray(e?.hooks) && e.hooks.some((h: any) => typeof h?.command === 'string' && h.command.includes(' hook pre')));
  const cursor = readJson(path.join(home, '.cursor/hooks.json'));
  const cursorPre = Array.isArray(cursor?.hooks?.preToolUse) ? cursor.hooks.preToolUse : [];
  const cursorHooks = cursorPre.some((e: any) => typeof e?.command === 'string' && e.command.includes(' hook pre'));
  const autostart = process.platform === 'darwin' && fs.existsSync(path.join(home, 'Library/LaunchAgents/dev.kith.radar.plist'));
  return { claudeHooks, cursorHooks, autostart };
}
