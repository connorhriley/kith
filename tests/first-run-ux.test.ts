import { execFileSync, spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { formatDoctorHuman, formatInstallHuman, shouldUseHumanOutput } from '../src/cli/format.js';
import type { InstallReport } from '../src/cli/install.js';
import { SessionOwnershipError, sessionOwnershipMessage } from '../src/core/fencing.js';
import { failureData } from '../src/mcp/retries.js';

const cli = path.resolve('dist/cli/index.js');
const shellHint = (agentId: string) =>
  `eval "$(kith session start --agent ${agentId} --owner-pid "$$" --shell)"`;

let root: string;
beforeEach(() => {
  root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'kith-first-run-')));
});
afterEach(() => { fs.rmSync(root, { recursive: true, force: true }); });

function git(...args: string[]) {
  execFileSync('git', args, { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
}
function repo() {
  git('init', '-b', 'main');
  git('config', 'user.email', 't@example.test');
  git('config', 'user.name', 'T');
  fs.writeFileSync(path.join(root, 'a.ts'), 'export const a = 1;\n');
  git('add', 'a.ts');
  git('commit', '-m', 'seed');
}
function env(extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  const base: NodeJS.ProcessEnv = { ...process.env, HOME: root, USERPROFILE: root };
  for (const key of Object.keys(base)) if (key.startsWith('KITH_')) delete base[key];
  return { ...base, ...extra };
}
function run(args: string[], extra: Record<string, string> = {}) {
  return spawnSync(process.execPath, [cli, ...args], { cwd: root, env: env(extra), encoding: 'utf8' });
}
function visible(text: string) {
  return text.replace(/\u001b\[[0-9;?]*[A-Za-z]/g, '').replace(/\r/g, '');
}
/** macOS `script` and util-linux `script` do not share flags. A Python pty works on both. */
function runOnTty(args: string[], extra: Record<string, string> = {}) {
  const program = `
import os, pty, select, sys
command = sys.argv[1:]
pid, fd = pty.fork()
if pid == 0:
    os.execv(command[0], command)
output = bytearray()
while True:
    try:
        ready, _, _ = select.select([fd], [], [], 60)
    except InterruptedError:
        continue
    if not ready:
        break
    try:
        chunk = os.read(fd, 65536)
    except OSError:
        break
    if not chunk:
        break
    output.extend(chunk)
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(output)
sys.exit(os.WEXITSTATUS(status) if os.WIFEXITED(status) else 1)
`;
  const result = spawnSync('python3', ['-c', program, process.execPath, cli, ...args], {
    cwd: root, env: env(extra), encoding: 'utf8',
  });
  return { status: result.status, output: visible((result.stdout ?? '') + (result.stderr ?? '')) };
}

const installReport = {
  ok: true,
  dryRun: false,
  targetDir: '/repo',
  profile: 'compact',
  cliPath: '/runtime/dist/cli/index.js',
  clients: [
    { clientName: 'Claude Code CLI', found: true, configured: true, configPath: '/home/.claude.json', notes: 'Configured Kith for per-task repository selection; existing settings preserved' },
    { clientName: 'Cursor', found: false, configured: false, configPath: '/home/.cursor/mcp.json', notes: 'No existing client configuration found' },
  ],
  globalHooks: { configured: true, configPath: '/home/.claude/settings.json', events: ['PreToolUse'], notes: 'Wired hooks.' },
  cursorHooks: { configured: false, configPath: '/home/.cursor/hooks.json', events: [], notes: 'Cursor directory not detected; skipped hooks.' },
  autostart: { supported: false, configured: false, configPath: '', notes: 'skipped' },
  radar: { attempted: false, state: 'skipped', notes: 'Radar is only available on macOS.' },
  warnings: [],
  prunedRuntimes: [],
} satisfies InstallReport;

describe('missing session capability', () => {
  it('tells a stateful CLI command how to start a session in a persistent shell', () => {
    repo();
    const cases = [
      run(['complete', '--agent', 'c1']),
      run(['mutex', '--agent', 'c1', '--', process.execPath, '-e', 'process.exit(0)'], { KITH_SESSION_TOKEN: 'not-a-session' }),
      run(['port', '--agent', 'c1'], { KITH_SESSION_TOKEN: 'not-a-session' }),
    ];
    for (const result of cases) {
      expect(result.status, result.stdout + result.stderr).not.toBe(0);
      expect(result.stderr).toContain("No valid active session capability for 'c1'.");
      expect(result.stderr).toContain(shellHint('c1'));
      expect(result.stderr).toContain('persistent shell');
      expect(result.stderr).toContain('The session ends when that owning process exits.');
    }
  });

  it('keeps the MCP error on the tool that creates a session', () => {
    const data = failureData(new SessionOwnershipError('c1'));
    expect(data.error).toBe(sessionOwnershipMessage('c1', 'mcp'));
    expect(data.error).toContain('kith_work');
    expect(data.error).toContain('kith_begin_work');
    expect(String(data.error)).not.toContain('eval');
    expect(data.failure).toMatchObject({ code: 'SESSION_OWNERSHIP', retryable: false, message: data.error });
  });
});

describe('install and doctor summaries', () => {
  it('uses a short summary on a TTY and JSON otherwise', () => {
    expect(shouldUseHumanOutput({}, true)).toBe(true);
    expect(shouldUseHumanOutput({ human: true }, false)).toBe(true);
    expect(shouldUseHumanOutput({}, false)).toBe(false);
    expect(shouldUseHumanOutput({ json: true }, true)).toBe(false);
    expect(shouldUseHumanOutput({ raw: true }, true)).toBe(false);

    const summary = formatInstallHuman(installReport);
    expect(summary).toContain('Installed compact MCP for Claude Code CLI.');
    expect(summary).toContain('pass  Claude Code CLI: configured');
    expect(summary).toContain('skip  Cursor: not detected');
    expect(summary).toContain('pass  Claude hooks');
    expect(summary).toContain('Next: restart open MCP clients, then run `kith doctor`.');
    expect(summary.split('\n').length).toBeLessThan(12);
    expect(summary).not.toContain('{');

    const emptyInstall = formatInstallHuman({
      ...installReport,
      dryRun: true,
      clients: installReport.clients.map(client => ({ ...client, found: false, configured: false })),
    });
    expect(emptyInstall).toContain('Kith install: Would install nothing: no MCP client was detected.');

    const doctor = formatDoctorHuman({
      ok: false,
      repository: { root: '/repo' },
      checks: [
        { name: 'node', ok: true, detail: 'v22.13.0' },
        { name: 'mcp-configuration', ok: false, detail: 'Use global kith install, the Claude Code plugin, or project kith init for your client' },
        { name: 'git', ok: false, detail: 'Git 2.38+ must be available on PATH' },
      ],
    });
    expect(doctor).toContain('Kith doctor: failed · /repo (1 passed, 2 failed)');
    expect(doctor).toContain('pass  node');
    expect(doctor).toContain('fail  mcp-configuration: no MCP client detected');
    expect(doctor).toContain('fail  git: Git 2.38+ must be available on PATH');
    expect(doctor).toContain('Next: no MCP client detected.');
    expect(doctor.split('\n').length).toBeLessThan(10);
  });

  it('prints JSON when stdout is not a TTY, including with --json', () => {
    repo();
    const doctor = run(['doctor', '--repo', root]);
    expect(doctor.status).toBe(1);
    const doctorJson = JSON.parse(doctor.stdout);
    expect(doctorJson.ok).toBe(false);
    expect(doctorJson.checks.some((check: { name: string }) => check.name === 'mcp-configuration')).toBe(true);

    const forced = run(['doctor', '--repo', root, '--json']);
    expect(JSON.parse(forced.stdout).checks).toEqual(doctorJson.checks);

    const install = run(['install', root, '--dry-run', '--no-radar', '--no-autostart']);
    expect(install.status, install.stderr).toBe(0);
    const installJson = JSON.parse(install.stdout);
    expect(installJson.dryRun).toBe(true);
    expect(installJson.profile).toBe('compact');
  });

  it('prints a short summary on a TTY and keeps JSON behind --json', () => {
    repo();
    const doctor = runOnTty(['doctor', '--repo', root]);
    expect(doctor.output).toContain('Kith doctor: failed');
    expect(doctor.output).toContain('fail  mcp-configuration: no MCP client detected');
    expect(doctor.output).toContain('pass  ');
    expect(doctor.output).toContain('Next: no MCP client detected.');
    expect(doctor.output).not.toContain('"checks"');

    const doctorJson = runOnTty(['doctor', '--repo', root, '--json']);
    expect(doctorJson.output).toContain('"checks"');
    expect(doctorJson.output).toContain('"mcp-configuration"');

    const human = run(['doctor', '--repo', root, '--human']);
    expect(human.stdout).toContain('Kith doctor: failed');
    expect(human.stdout).not.toContain('"checks"');

    const install = runOnTty(['install', root, '--dry-run', '--no-radar', '--no-autostart']);
    expect(install.status, install.output).toBe(0);
    expect(install.output).toContain('Kith install: Would install ');
    expect(install.output).toMatch(/Would install (?:compact MCP for |nothing: no MCP client was detected\.)/);
    expect(install.output).toContain('Next:');
    expect(install.output).not.toContain('"clients"');

    const installJson = runOnTty(['install', root, '--dry-run', '--no-radar', '--no-autostart', '--json']);
    expect(installJson.output).toContain('"clients"');
    expect(installJson.output).toContain('"dryRun": true');
  });
});
