import { KITH_VERSION } from '../version.js';
import { createTheme } from './ui.js';

const BOOLEAN_FLAGS = new Set([
  'worktree', 'wait', 'raw', 'dry-run', 'help', 'version', 'shell', 'new', 'mcp-only',
  'offline', 'once', 'json', 'quiet', 'no-notify', 'no-radar', 'require-session',
  'release', 'all', 'refresh-guidance', 'compact', 'full', 'human', 'no-hooks', 'force',
  'project', 'main', 'keep', 'auto', 'no-autostart', 'live', 'global', 'include-presence', 'conflicts', 'watch',
  'delete-adopted', 'coordination-only',
]);

export function parseFlags(argv: string[]): {
  positional: string[];
  flags: Record<string, string | boolean>;
  passthroughCmd: string[];
} {
  const dashDashIdx = argv.indexOf('--');
  const mainArgs = dashDashIdx >= 0 ? argv.slice(0, dashDashIdx) : argv;
  const passthroughCmd = dashDashIdx >= 0 ? argv.slice(dashDashIdx + 1) : [];

  const positional: string[] = [];
  const flags: Record<string, string | boolean> = {};

  for (let i = 0; i < mainArgs.length; i++) {
    const arg = mainArgs[i];
    if (arg.startsWith('--')) {
      const eqIdx = arg.indexOf('=');
      if (eqIdx >= 0) {
        flags[arg.slice(2, eqIdx)] = arg.slice(eqIdx + 1);
      } else {
        const key = arg.slice(2);
        const next = mainArgs[i + 1];
        // `-h` is help in any position. Do not take it as the value of a preceding flag.
        if (!BOOLEAN_FLAGS.has(key) && next && next !== '-h' && !next.startsWith('--')) {
          flags[key] = next;
          i++;
        } else {
          flags[key] = true;
        }
      }
    } else if (arg === '-m') {
      const next = mainArgs[i + 1];
      if (next !== undefined && !next.startsWith('-')) {
        flags.m = next;
        flags.message = next;
        i++;
      } else {
        flags.m = true;
      }
    } else if (arg.startsWith('-m=')) {
      const val = arg.slice(3);
      flags.m = val;
      flags.message = val;
    } else if (arg === '-w') {
      flags.watch = true;
    } else if (arg === '-h') {
      flags.help = true;
    } else {
      positional.push(arg);
    }
  }

  return { positional, flags, passthroughCmd };
}

export async function interruptible<T>(run: (signal: AbortSignal) => Promise<T>): Promise<T | undefined> {
  const controller = new AbortController();
  let interrupted: NodeJS.Signals | undefined;
  const sigint = () => { interrupted = 'SIGINT'; controller.abort(); };
  const sigterm = () => { interrupted = 'SIGTERM'; controller.abort(); };
  process.on('SIGINT', sigint);
  process.on('SIGTERM', sigterm);
  try {
    return await run(controller.signal);
  } catch (err) {
    if (!interrupted) throw err;
    process.exitCode = interrupted === 'SIGINT' ? 130 : 143;
  } finally {
    process.off('SIGINT', sigint);
    process.off('SIGTERM', sigterm);
  }
}

export function printHelp(all = false): void {
  const t = createTheme();
  const row = (cmd: string, desc: string) => `  ${t.cyan(cmd.padEnd(44))} ${desc}`;
  console.log([
    `${t.bold('Kith')} ${t.dim(`v${KITH_VERSION}`)}  Local coordination for coding agents`,
    '',
    t.dim('Zero-config safety net for parallel coding agents. Runs locally via MCP and passive hooks.'),
    '',
    t.bold('Usage:'),
    row('kith [-w]', 'Live fleet status (add -w to watch continuously)'),
    row('kith install [dir]', 'One-command setup: MCP, auto-hooks, and macOS Radar'),
    row('kith audit [--days <n>]', 'Read-only scan: agent collisions, churn, and rework'),
    row('kith doctor', 'Check runtime, MCP clients, hooks, and autostart'),
    row('kith repair', 'Back up state.db and safely recover a stale WAL or sidecar'),
    row('kith gc [--dry-run] [--force]', 'Clean up merged worktrees, expired locks, and stale state'),
    '',
    t.bold('Workflow and diagnostics'),
    row('kith brief [--scope <globs>]', 'Quick context summary for a new session or subagent'),
    row('kith events [--since <id>] [--type <pfx>]', 'Tail the append-only coordination event log'),
    row('kith commit -m <msg> [files...]', 'Commit only your recorded/specified files via a temp index'),
    row('kith run [--scope <g>] [--worktree] -- <cmd>', 'Run an agent/command inside a managed session'),
    row('kith session clear [<id>] [--force]', 'Release an idle auto-session (--force for active claims)'),
    row('kith mode [main|worktrees]', 'Switch between shared-main and isolated-worktree mode'),
    row('kith uninstall [--dry-run]', 'Restore original client configs, hooks, and LaunchAgent'),
    '',
    t.bold('Plumbing and setup'),
    row('kith mcp [--compact] [--repo <checkout>]', 'Start stdio MCP server'),
    row('kith init [--only <clients>] [--mode main]', 'Configure repo-local client files (opt-in)'),
    row('kith recover', 'Inspect retained worktrees and handoffs offline'),
    row('kith help --all', 'Show all low-level coordination and agent commands'),
  ].join('\n'));

  if (!all) return;
  const sub = (cmd: string, desc: string) => `  ${t.dim(cmd.padEnd(54))} ${desc}`;
  console.log([
    '',
    t.bold('Low-level coordination and plumbing'),
    sub('kith setup [checkout] [--no-radar] [--dry-run]', 'Legacy alias for install with project guidance'),
    sub('kith watch [checkout] [--once --json]', 'Observe worktree file overlaps without locks'),
    sub('kith menubar [checkout]', 'Open read-only macOS menu-bar radar'),
    sub('kith session start|end --agent <id> --owner-pid <pid> [--shell]', 'Manage capability-owned session'),
    sub('kith heartbeat --agent <id>', 'Renew session lease'),
    sub('kith begin --agent <id> --title <t> --scope <g>', 'Declare task intent and acquire scope locks'),
    sub('kith complete --agent <id> [--merge] [--verify <cmd>]', 'Integrate branch and run verification'),
    sub('kith task add|claim|done|clear|list', 'Manage task queue'),
    sub('kith lock acquire|release|list', 'Manage file/glob locks'),
    sub('kith contract publish|list', 'Manage shared contract signatures'),
    sub('kith adopt [path]', 'Register an existing linked worktree'),
    sub('kith worktree spawn|adopt|forget|remove|list|preview', 'Manage isolated Git worktrees'),
    sub('kith port --agent <id> --service <name>', 'Reserve an available local TCP port'),
    sub('kith dev --agent <id> -- <cmd>', 'Run dev command with allocated PORT'),
    sub('kith mutex --agent <id> --name <m> -- <cmd>', 'Serialize command execution via mutex'),
    sub('kith hook session-start|pre|post|pre-commit|stop', 'Claude, Cursor, and Git hook entrypoints'),
    sub('kith handoff write|list', 'Read or write cross-session handoff notes'),
    '',
  ].join('\n'));
}

function commandHelp(summary: string, usage: string, flags: Array<[string, string]>, example: string, footer?: string): string {
  const width = Math.max(...flags.map(([flag]) => flag.length));
  const body = flags.map(([flag, description]) => `  ${flag.padEnd(width)}  ${description}`).join('\n');
  return `${summary}\n\nUsage:\n  ${usage}\n\nFlags:\n${body}\n\nExample:\n  ${example}${footer ? `\n\n${footer}` : ''}`;
}

const sessionStartHelp = commandHelp(
  'Start or resume a capability-owned session. --shell prints exports for eval; pass --owner-pid "$$" so the session stays tied to this shell.',
  'kith session start [--agent <id>] [--owner-pid <pid>] [--shell] [--new]',
  [
    ['--agent <id>', 'Agent id. Defaults to cli-<pid>'],
    ['--owner-pid <pid>', 'Process that owns the session. With --shell, use "$$"'],
    ['--shell', 'Print export lines for KITH_AGENT_ID and KITH_SESSION_TOKEN'],
    ['--new', 'Start a new generation instead of resuming KITH_SESSION_TOKEN'],
    ['--session-token <token>', 'Resume this token instead of KITH_SESSION_TOKEN'],
    ['--client <name>', 'Client label stored on the session (default: cli)'],
    ['--lease-ms <ms>', 'Lease length in milliseconds'],
    ['--repo <path>', 'Repository checkout. Default is the current directory'],
  ],
  'eval "$(kith session start --agent auth-worker --owner-pid "$$" --shell)"',
  'kith session end --agent <id> ends that session. kith session clear [<id>] reaps an idle auto-session. Another agent is refused while that session holds live claims, locks, a worktree, or recent activity; a person releases it with kith session clear <id> --force. --conflicts releases conflicts only.',
);

const COMMAND_HELP: Record<string, string> = {
  session: sessionStartHelp,
  'session start': sessionStartHelp,
  begin: commandHelp(
    'Declare a task and acquire scope locks. Omitting --scope claims **.',
    'kith begin [--agent <id>] [--title <text>] [--scope <globs>] [--worktree]',
    [
      ['--agent <id>', 'Agent id. Defaults to cli-<pid>'],
      ['--owner-pid <pid>', 'Process that owns the session when this command starts one'],
      ['--title <text>', 'Task title (default: Active work). --intent is an alias'],
      ['--scope <globs>', 'Comma-separated scope globs. Default is **'],
      ['--summary <text>', 'Intent summary. Defaults to the title'],
      ['--worktree', 'Isolate the task in a new Git worktree. Ignored with --adopt'],
      ['--adopt <path>', 'Use an existing linked worktree instead of spawning one'],
      ['--wait', 'Wait until the scope locks are free'],
      ['--wait-ms <ms>', 'Wait deadline in milliseconds (default 60000). Implies waiting'],
      ['--client <name>', 'Client label stored on the session (default: cli)'],
      ['--lease-ms <ms>', 'Lease length in milliseconds'],
      ['--session-token <token>', 'Resume this session instead of KITH_SESSION_TOKEN'],
      ['--repo <path>', 'Repository checkout. Default is the current directory'],
    ],
    'kith begin --agent auth-worker --title "Refresh authentication" --scope "src/auth/**" --worktree',
  ),
  complete: commandHelp(
    'Integrate the agent branch and finish the task. Requires the session from kith session start.',
    'kith complete --agent <id> [--merge] [--verify <cmd>]',
    [
      ['--agent <id>', 'Agent id of the session to complete'],
      ['--verify <cmd>', 'Shell command that must succeed before integration'],
      ['--merge[=<branch>]', 'Source branch to integrate. Defaults to the agent branch'],
      ['--session-token <token>', 'Session token. Defaults to KITH_SESSION_TOKEN'],
      ['--repo <path>', 'Repository checkout whose current branch receives the work'],
    ],
    'kith complete --agent auth-worker --merge --verify "pnpm typecheck"',
  ),
  mutex: commandHelp(
    'Run a command while holding a named mutex. Arguments after -- are the command and are not parsed as Kith flags.',
    'kith mutex --agent <id> [--name <name>] -- <command...>',
    [
      ['--agent <id>', 'Agent id'],
      ['--name <name>', 'Mutex name (default: default-mutex)'],
      ['--owner-pid <pid>', 'Process that owns the session when this command starts one'],
      ['--wait-ms <ms>', 'How long to wait for the mutex'],
      ['--timeout-ms <ms>', 'Stop the command after this many milliseconds'],
      ['--lease-ms <ms>', 'Lease length while the command runs'],
      ['--session-token <token>', 'Session token. Defaults to KITH_SESSION_TOKEN'],
      ['--repo <path>', 'Repository checkout. Default is the current directory'],
    ],
    'kith mutex --agent worker-1 --name package-install -- pnpm install',
  ),
  port: commandHelp(
    'Reserve an available local TCP port for one service name.',
    'kith port --agent <id> [--service <name>] [--base <port>] [--raw]',
    [
      ['--agent <id>', 'Agent id'],
      ['--service <name>', 'Service name (default: web). --name is an alias'],
      ['--base <port>', 'First port to try (default: 3100)'],
      ['--raw', 'Print only the port number'],
      ['--owner-pid <pid>', 'Process that owns the session when this command starts one'],
      ['--client <name>', 'Client label stored on the session (default: cli)'],
      ['--lease-ms <ms>', 'Lease length in milliseconds'],
      ['--session-token <token>', 'Session token. Defaults to KITH_SESSION_TOKEN'],
      ['--repo <path>', 'Repository checkout. Default is the current directory'],
    ],
    'kith port --agent worker-1 --service web',
  ),
  install: commandHelp(
    'Install compact MCP config, global hooks, and macOS autostart.',
    'kith install [dir] [--dry-run] [--json]',
    [
      ['--dry-run', 'Report changes without writing'],
      ['--full', 'Install the full MCP profile instead of compact'],
      ['--no-hooks', 'Skip global Claude and Cursor hooks'],
      ['--no-radar', 'Skip the macOS menu-bar radar'],
      ['--no-autostart', 'Skip login autostart'],
      ['--project', 'Also write repo-local guidance in the target checkout'],
      ['--json', 'Print the JSON report. This is the default when stdout is not a terminal'],
      ['--human', 'Print the text report even when stdout is not a terminal'],
      ['--repo <path>', 'Checkout to target when [dir] is omitted'],
    ],
    'kith install --dry-run --json',
  ),
  doctor: commandHelp(
    'Check the runtime, MCP clients, hooks, and autostart.',
    'kith doctor [dir] [--json]',
    [
      ['--json', 'Print the JSON report. This is the default when stdout is not a terminal'],
      ['--human', 'Print the text report even when stdout is not a terminal'],
      ['--repo <path>', 'Checkout to inspect when [dir] is omitted'],
    ],
    'kith doctor --json',
    'A stale state.db-wal is reported here. Repair it with kith repair. Set KITH_HOOKS=off to let the current process skip hooks without editing hook config.',
  ),
  repair: commandHelp(
    'Back up the coordination database and move aside a stale WAL that makes a healthy main file look damaged.',
    'kith repair [dir] [--json]',
    [
      ['--json', 'Print the JSON report. This is the default when stdout is not a terminal'],
      ['--human', 'Print the text report even when stdout is not a terminal'],
      ['--repo <path>', 'Checkout to repair when [dir] is omitted'],
    ],
    'kith repair --json',
    'Stop other Kith processes first. Repair refuses while any process has the database open. It copies state.db and its sidecars into .coord/repair-backups/, then moves a stale WAL, SHM, or stray sidecar into .coord/repair-aside/. It does not delete them, and it leaves a WAL in place when that WAL holds a newer fencing epoch. Set KITH_HOOKS=off to skip hooks in this process without editing hook config.',
  ),
};

/** Command named by `kith <command> --help` or `kith help <command>`, when that command has its own page. */
export function helpTopic(positional: string[]): string | undefined {
  const words = positional[0] === 'help' ? positional.slice(1) : positional;
  if (words.length === 0) return undefined;
  const pair = words.length >= 2 ? `${words[0]} ${words[1]}` : '';
  if (pair && Object.hasOwn(COMMAND_HELP, pair)) return pair;
  if (Object.hasOwn(COMMAND_HELP, words[0])) return words[0];
  return undefined;
}

export function printCommandHelp(topic: string): void {
  const text = COMMAND_HELP[topic];
  if (text) console.log(text);
}
