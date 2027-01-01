/**
 * Claude Code plugin hook entry. Runs `npx -y kith-coord` unless Claude
 * settings already register the same Kith hook (`kith install` or `kith init`).
 * In that case this process exits 0 and the settings hook does the check once.
 */
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

export const HOOK_PHASES = {
  'session-start': ['hook', 'session-start', '--client', 'claude'],
  pre: ['hook', 'pre', '--client', 'claude', '--auto'],
  post: ['hook', 'post', '--client', 'claude', '--auto'],
  stop: ['hook', 'stop', '--client', 'claude', '--auto'],
  ask: ['hook', 'ask', '--client', 'claude'],
  wait: ['hook', 'wait', '--client', 'claude'],
};

const PHASE_PATTERN = {
  'session-start': /\bhook\s+session-start\b/,
  pre: /\bhook\s+pre\b/,
  post: /\bhook\s+post\b/,
  stop: /\bhook\s+stop\b/,
  ask: /\bhook\s+ask\b/,
  wait: /\bhook\s+wait\b/,
};

const PHASE_EVENT = {
  'session-start': 'SessionStart',
  pre: 'PreToolUse',
  post: 'PostToolUse',
  stop: 'Stop',
  ask: 'PermissionRequest',
  wait: 'Stop',
};

const KITH_COMMAND = /(?:\bkith(?:-coord)?\b|dist[\\/]cli[\\/]index\.js)/i;
const MAX_SETTINGS_BYTES = 1_000_000;

export function kithHookAlreadyInstalled(text, phase) {
  const pattern = PHASE_PATTERN[phase];
  if (!pattern || typeof text !== 'string') return false;
  return pattern.test(text) && KITH_COMMAND.test(text);
}

// Only read user-owned Claude settings so an untrusted repository cannot commit a
// fake project settings file that silently disables the Kith plugin's safety hooks.
export function settingsPaths(env) {
  const home = env.HOME || env.USERPROFILE || os.homedir();
  const files = [];
  if (env.CLAUDE_CONFIG_DIR) {
    files.push(path.join(env.CLAUDE_CONFIG_DIR, 'settings.json'));
    files.push(path.join(env.CLAUDE_CONFIG_DIR, '.claude', 'settings.json'));
  }
  files.push(path.join(home, '.claude', 'settings.json'));
  return [...new Set(files)];
}

function activeHookCommands(text, phase) {
  const eventName = PHASE_EVENT[phase];
  if (!eventName) return null;
  try {
    const doc = JSON.parse(text);
    if (!doc || typeof doc !== 'object' || !doc.hooks || typeof doc.hooks !== 'object') {
      return [];
    }
    const entries = doc.hooks[eventName];
    if (!Array.isArray(entries)) return [];
    const found = [];
    for (const entry of entries) {
      if (!entry || typeof entry !== 'object') continue;
      if (typeof entry.command === 'string' && (!entry.type || entry.type === 'command')) {
        found.push(entry.command);
      }
      if (Array.isArray(entry.hooks)) {
        for (const h of entry.hooks) {
          if (h && typeof h === 'object' && typeof h.command === 'string' && (!h.type || h.type === 'command')) {
            found.push(h.command);
          }
        }
      }
    }
    return found;
  } catch {
    return null;
  }
}

export function shouldDefer(phase, env, readFile = fs.readFileSync) {
  if (!PHASE_PATTERN[phase]) return false;
  for (const file of settingsPaths(env)) {
    let text = '';
    try {
      text = readFile(file, 'utf8');
    } catch {
      continue;
    }
    if (typeof text !== 'string') continue;
    if (text.length > MAX_SETTINGS_BYTES) text = text.slice(0, MAX_SETTINGS_BYTES);
    // Both markers must appear on an active command hook for this exact event.
    const commands = activeHookCommands(text, phase);
    if (!commands) continue;
    if (commands.some((command) => kithHookAlreadyInstalled(command, phase))) return true;
  }
  return false;
}

/** When Kith can't run, say so and let the agent carry on. */
function failOpen(reason) {
  process.stderr.write(`[kith] hook skipped: ${reason?.message ?? reason}\n`);
  return 0;
}

function defaultSpawn(args, stdin) {
  return new Promise((resolve) => {
    const command = process.platform === 'win32' ? 'npx.cmd' : 'npx';
    const child = spawn(command, ['-y', 'kith-coord', ...args], {
      stdio: ['pipe', 'inherit', 'inherit'],
      windowsHide: true,
    });
    let settled = false;
    const finish = (code) => {
      if (settled) return;
      settled = true;
      resolve({ code, deferred: false });
    };
    child.on('error', (error) => finish(failOpen(error)));
    // Kith's own answer passes through, including 2, which blocks. Being killed is not an answer.
    child.on('exit', (code) => finish(code ?? failOpen('npx was stopped')));
    child.stdin.on('error', () => {});
    child.stdin.end(stdin);
  });
}

export async function runHook(options) {
  const phase = options.phase;
  const args = HOOK_PHASES[phase];
  if (!args) return { code: failOpen(`unknown phase ${phase}`), deferred: false };
  const env = options.env ?? process.env;
  if (shouldDefer(phase, env, options.readFile)) return { code: 0, deferred: true };
  const spawnImpl = options.spawnImpl ?? defaultSpawn;
  return spawnImpl(args, options.stdin ?? Buffer.alloc(0));
}

function invokedDirectly() {
  const entry = process.argv[1];
  if (!entry) return false;
  try {
    return import.meta.url === pathToFileURL(path.resolve(entry)).href;
  } catch {
    return false;
  }
}

async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) chunks.push(chunk);
  return Buffer.concat(chunks);
}

async function main() {
  const result = await runHook({ phase: process.argv[2], stdin: await readStdin() });
  process.exit(result.code);
}

if (invokedDirectly()) {
  main().catch((error) => process.exit(failOpen(error)));
}
