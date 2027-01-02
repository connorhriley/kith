# Sessions, Leases, and Mutexes

## Session identity and PID ownership

Every active agent in `kithd` is tracked as a session tied to its repository, client (`claude`, `cursor`, `codex`, `gemini`, `mcp`, `cli`), and process identity:

- **Direct process tracking (`internal/proc`):** Uses zero-fork OS inspection (`unix.SysctlKinfoProc` on macOS, `/proc` on Linux) to verify both PID liveness and process start time (preventing PID-reuse false positives).
- **Node-based agent isolation:** `node` is treated as a real agent host rather than a transient shell, so parallel Node-based agents (Claude Code, Codex, Gemini CLI) retain distinct owner PIDs instead of sharing their parent terminal PID.
- **Host context for Jump-to-Window:** On registration and hooks, Kith records the session's ancestor app bundle, controlling TTY (`/dev/ttysNNN`), `$TMUX_PANE`, `$TERM_PROGRAM`, and `$ITERM_SESSION_ID` so Fleet can jump straight to the exact tab or pane.
- **Subagent scopes:** Hook payloads carrying `subagent_id`, `agent_scope`, or `KITH_AGENT_SCOPE` create distinct scoped identities under the same parent session so parallel subagents cannot overwrite each other's files.
- **MCP session lifecycle:** `kith mcp` maintains one session ID per canonical repository per stdio connection and automatically clears its sessions when stdin hits EOF.

## Lease renewal and reaping

- `kithd` runs a background reaper every 15 seconds (`ReapExpired`).
- Live non-ephemeral sessions whose host PID is still running are renewed **first**, and their active file locks are extended alongside their session lease so long-running agents never drop locks mid-session.
- Sessions whose host PID has exited (or ephemeral scoped subagents past TTL) are retired cleanly and their file/mutex/port leases are released.
- `kith hook stop` is scoped to the hook's repository and checks for linked active MCP tasks before releasing ad-hoc locks.

## Command mutexes (`kith mutex` & `kith_resource`)

Use `kith mutex` when multiple parallel agents run shared mutable commands (`npm install`, database migrations, shared codegen, full test suites):

```sh
kith mutex npm-install -- npm install
```

How it works:

1. Acquires an exclusive named mutex from `kithd` (waiting FIFO if another session currently holds it).
2. Runs a background lease renewal loop with `Exclusive: true` while the child command runs.
3. If the lease is ever lost (for example, force-cleared or daemon restart), cancels the child command immediately instead of running unprotected.
4. Waits for the renewal goroutine to exit before releasing the mutex on completion so renew and release never race.

A command that hangs holds its mutex for as long as it runs. To put a limit on that, use `--max-hold`:

```sh
kith mutex --max-hold 300 test-suite -- npm test
```

After 300 seconds Kith stops renewing the lease, prints a warning and shows the holder in `kith status`. The next agent gets the mutex when the lease runs out, up to `--ttl` seconds later (60 by default). Kith doesn't stop the command, so the two can overlap. Set the limit well above how long the command normally takes.

## Localhost port leases (`kith_resource`)

Agents starting dev servers can request collision-free localhost TCP ports via MCP `kith_resource`:

```json
{"action": "acquire_port", "name": "web", "basePort": 3100, "ttlSeconds": 300}
```

`kithd` probes for an unleased, unbound localhost port starting at `basePort`, leases it to the calling session, and returns `{acquired: true, port: ...}` (or `isError: true` on contention).

## Managed execution (`kith run`)

Wrap any CLI agent or script in a managed Kith session (and optionally an isolated hydrated worktree):

```sh
kith run --worktree --title "Fix retry backoff" -- codex exec "Fix retry backoff"
```

Passing `--worktree` always creates an isolated worktree (even when the repository defaults to `main` mode) and fails loudly if worktree creation fails instead of executing silently inside the shared checkout.
