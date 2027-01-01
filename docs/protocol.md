# Protocol Reference

Kith exposes three clean local protocols:

1. **Compact 6-tool MCP stdio protocol** (`kith mcp`, JSON-RPC 2.0) for coding agents.
2. **Core daemon Unix-socket protocol** (`~/.local/share/kith/kithd.sock`, newline-delimited JSON-RPC).
3. **Sidecar module protocol v1** (`modules.v1`, `attention.v1`) used by `kith-fleet` and any third-party Kith module.

## 1. Compact MCP stdio protocol (`kith mcp`)

`kith mcp` serves JSON-RPC 2.0 over stdin/stdout and proxies every tool call to `kithd.sock`. The machine-readable schema snapshot lives at [docs/protocol/tools.v1.json](protocol/tools.v1.json).

### Session scoping & cleanup

- Each `kith mcp` stdio process tracks its own session ID **per canonical repository** (`sessions[repoKey]`). Finishing or clearing work in repo A never touches locks owned in repo B.
- When the MCP client disconnects (stdin EOF), `Server.Cleanup()` automatically releases every session owned by that stdio connection.
- Pass `repo` on tool calls when running a global MCP server without `--repo`.

### Tools

| Tool | Purpose | Key inputs |
| --- | --- | --- |
| `kith_brief` | Read active sessions, locks, tasks, and handoffs | `repo` |
| `kith_work` | Start/resume session, declare task, lock optional scopes, optionally isolate worktree | `title` (required), `repo`, `sessionId`, `intentSummary`, `scopeGlobs`, `isolateWorktree` |
| `kith_claim` | Acquire or release file/glob/symbol claims | `patterns`, `reason`, `release`, `repo`, `sessionId` |
| `kith_handoff` | Write structured handoff note | `summary` (required), `kind` (`progress`/`blocked`/`done`/`abandoned`), `taskId`, `files`, `releaseTask`, `repo`, `sessionId` |
| `kith_finish` | Finish or abandon session, optional scoped Git commit | `summary`, `commitMessage`, `commitFiles`, `abandon`, `repo`, `sessionId` |
| `kith_resource` | Manage command mutexes and localhost TCP port leases | `action` (`acquire_mutex`/`release_mutex`/`acquire_port`/`release_port`/`list`), `name`, `token`, `basePort`, `ttlSeconds`, `repo`, `sessionId` |

Contention signaling:
- Claim conflicts, mutex contention (`acquire_mutex` with `acquired: false`), port contention (`acquire_port` with `acquired: false`), and invalid actions return `isError: true` along with structured JSON detailing the holder, task context, and recovery hint.

## 2. Core daemon Unix-socket protocol (`kithd.sock`)

Each request is one JSON line `{"id":"...","method":"...","params":{...}}\n` and returns one JSON line `{"id":"...","ok":true,"result":{...}}\n` (or `{"id":"...","ok":false,"error":"..."}\n`).

Socket permissions are restricted to `0600` at bind time (`umask 0177`) and every accepted connection is verified to match the daemon's UID via `LOCAL_PEERCRED` (macOS) or `SO_PEERCRED` (Linux).

Core RPC methods:
- **Health & lifecycle:** `ping` (returns version, PID, protocol, and capabilities `["modules.v1","attention.v1"]`), `shutdown`, `subscribe` (push event stream).
- **Status & inspection:** `status`, `status.all`, `events`, `audit`, `gc` (`dryRun` supported read-only).
- **Coordination:** `hook.pre`, `hook.post`, `hook.stop`, `hook.event`, `hook.ask`, `hook.wait`, `session.live`, `session.asking`, `session.defer`, `session.answer`, `session.message`, `work.begin`, `work.finish`, `claim`, `handoff.write`, `handoff.list`, `session.clear`, `resource`, `mode.set`, `enforcement.set`.
- **Git & worktrees:** `commit`, `worktree.list`, `worktree.create`, `worktree.remove`, `integrate`.

Fleet answers `module.action` calls such as `snapshot`, `dispatch.plan` (folders, checks, what a task would wait for, and in `signedOut` the agents that have to sign in first and in `leftOut` a warning about uncommitted files the task won't see), `dispatch`, `history` and `run.land`. In a snapshot, `landing` says what would happen if an item landed now (its `kind` is `moved`, `local` or `ahead` when something is in the way) and `pr` describes its pull request. `canRetry` marks a failed run that `run.retry` can start again, and `signIn` holds the command to run when it failed because its agent was signed out. `run.land`, `run.pr`, `run.update`, `run.followup`, `run.retry`, `run.discard`, and `dispatch` with `yolo` or `auto_merge`, are refused when the caller runs under a coding agent.

`hook.ask` and `hook.wait` hold their connection open. `hook.ask` reports a prompt that Claude Code is showing and returns the user's answer, or `null` when the prompt was settled elsewhere. With `blocking` set (Codex, which shows nothing while a hook waits) it returns `null` at once unless Fleet is running. `session.defer` hands a blocking prompt back to its client, and `session.asking` reports one the client is showing itself. `hook.pre` with `checkOnly` looks for a conflict without taking the lock. `hook.wait` is held by an idle session and returns the next message for it. `session.live` lists open prompts, idle sessions and messages. `session.answer` and `session.message` are refused when the caller runs under a coding agent, or in the background outside `Kith.app`.

## 3. Sidecar module contract (`modules.v1`)

Sidecar modules live as executable `kith-<name>` binaries in `~/.local/share/kith/modules/` (or beside the `kith` binary) and never link into `kithd` or touch `state.db`.

### Manifest probe

Running `kith-<name> --kith-manifest` returns a JSON `Manifest` within 250 ms:

```json
{
  "name": "fleet",
  "version": "0.6.0",
  "protocol": 1,
  "description": "See every coding agent in one place, answer it, and run tasks in their own worktrees",
  "aliases": ["dispatch"],
  "daemon": true
}
```

When a user runs `kith <name> ...` or `kith <alias> ...`, `kith` transparently forwards execution with `KITH_BINARY`, `KITH_SOCKET`, `KITH_STATE_DIR`, and `KITH_MODULES_DIR`.

### Module RPCs on `kithd.sock`

| Method | Purpose |
| --- | --- |
| `module.register` | Register a running module (`name`, `version`, `socketPath`, `capabilities`, `pid`, `ttlSeconds`) |
| `module.unregister` | Remove module registration and clear its UI slots/annotations |
| `module.ui.set` | Submit declarative `Kith.app` menu slots (`headerHint`, `topItems`, `sectionTitle`, `sectionItems`; hard-capped at 64 KB) |
| `session.annotate` | Attach optional runtime metadata (`state`, `stateDetail`, `runId`, `logPath`, `verifyStatus`, `jumpTarget`) to a Core session |
| `module.list` | List currently registered modules |
| `module.action` | Proxy a UI/CLI action (`module`, `action`, `payload`) from `kithd` to the module's own Unix socket |

`status.all` automatically includes `modules`, `activeModules`, `sessionHosts`, `sessionActivity`, and `annotations` so `Kith.app`, `kith fleet`, and editor clients render consistent state without tight coupling.
