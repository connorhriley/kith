# MCP, CLI and library workflows

## Walk through two agents in one shell

With `kith` on your PATH, run these commands in one POSIX shell. Start in an empty directory with Git configured to make commits. The example creates a disposable repository.

```sh
mkdir demo && cd demo
git init -q -b main
mkdir src && echo a > src/a.txt
git add src/a.txt && git commit -qm "Add example file"
kith init

eval "$(kith session start --agent a1 --owner-pid "$$" --shell)"
kith begin --agent a1 --title "A work" --scope 'src/a.txt' --worktree --owner-pid "$$"
```

The response includes `"ok": true` and the newly created worktree. Keep the first session in this shell. Start the second session in a subshell so its exported credentials go out of scope when it exits.

```sh
(
  eval "$(kith session start --agent a2 --owner-pid "$$" --shell)"
  kith begin --agent a2 --title "Overlapping work" --scope 'src/a.txt'
)
```

The second `begin` exits unsuccessfully. Its response includes `"ok": false` and a `lockConflicts` entry with `"requestedPattern": "src/a.txt"` and `"ownerAgentName": "a1"`.

```sh
echo b >> .coord/worktrees/a1/src/a.txt
git -C .coord/worktrees/a1 add src/a.txt
git -C .coord/worktrees/a1 commit -qm "Extend example file"
kith mutex --agent a1 --name npm -- echo hello
kith complete --agent a1 --merge --verify 'grep -qx b src/a.txt'
cat src/a.txt
```

The mutex command prints `hello`. Completion returns `"merged": true` under `mergeResult`, and the file in the original checkout now contains `a` and `b` on separate lines.

## Recommended: MCP and isolated worktrees

Connect through the [MCP-only client setup](integrations.md). Each parallel agent uses its own MCP connection and worktree. No shell exports are needed when using only MCP. Omit `sessionToken` on subsequent calls on the same connection; the initial grant reply still contains it, so keep client transcripts private. The connection retains its granted capability; another connection needs that capability to resume the same ID.

For a new task, begin directly on one connection; `kith_begin_work` creates the session and claims its scope. A separate session-start, status poll, lock acquisition or manual contract publication is not needed for the same work:

```text
kith_begin_work      {"agentId":"auth-worker","title":"Refresh authentication","scopeGlobs":["src/auth/**"],"isolateWorktree":true}
# Edit files under the returned worktree.worktreePath.
kith_record_file_edit {"agentId":"auth-worker","filePath":"src/auth/middleware.ts"}
kith_complete_work   {"agentId":"auth-worker","verificationCmd":"pnpm typecheck"}
```

Use a different ID and nonoverlapping scope for another agent. An overlapping exclusive scope returns a tool error. Commands run with the MCP server permissions and require client approval; their working directory defaults to the registered worktree. Keep the connection open. Owned calls already renew the lease. From 0.1.8 their replies include `session.leaseExpiresAt` (Unix milliseconds), with `agent.lease_expires_at` on session grants. Heartbeat only during idle periods before that deadline; an expired claim cannot be used or revived. A replayed operation contains the original historical deadline and does not renew ownership. Use status for a blocker, changed coordination or recovery rather than polling between edits.

## Before you start: the brief

```
kith brief --scope 'src/auth/**'      # who is active, claims that overlap, open handoffs, conflicts. Read-only; no session needed
kith_brief  {"scopeGlobs":["src/auth/**"]}   # the same, over MCP
```

Run it before beginning work. With `kith init --only brief` Claude Code runs it for you at the start of every session.

## Adopt a worktree that already exists

Claude Code's `claude --worktree <name>` creates `.claude/worktrees/<name>` on a branch named `worktree-<name>`. Subagent worktree isolation and `EnterWorktree` use that same directory. Other tools create ordinary linked worktrees anywhere `git worktree list` shows them. Kith can register that checkout as the agent's workspace.

A joined hook does this on its own when the hook input `cwd` (not `CLAUDE_PROJECT_DIR`, which stays on the original checkout) is inside exactly one linked worktree of this repository, the session does not already have a different worktree, and no other live agent has that path. The primary checkout is never adopted. Anything ambiguous is left alone. The [Claude Code plugin](install.md#claude-code-plugin) runs `kith hook pre|post --client claude --auto` and forwards that `cwd`. Once the auto session has joined, the worktree is adopted, and a later MCP call from the same client keeps that workspace. `kith install` hooks do the same check.

```sh
kith adopt                              # current directory, when it is a linked worktree
kith adopt /path/to/worktree
kith worktree adopt /path/to/worktree
kith begin --adopt /path/to/worktree --scope 'src/auth/**'
```

`--repo` stays the integration checkout. Pass it when you run the command from inside the worktree and the target is the primary checkout. On MCP, pass the original checkout as `repository` and the worktree as `worktreePath`:

```text
kith_adopt_worktree {"agentId":"auth-worker","worktreePath":"/repo/.claude/worktrees/feature-auth"}
kith_begin_work     {"agentId":"auth-worker","title":"Refresh authentication","scopeGlobs":["src/auth/**"],"adoptWorktree":true,"worktreePath":"/repo/.claude/worktrees/feature-auth"}
```

Compact MCP uses `kith_work` with `action: "adopt"`. A dirty tree is adopted unchanged. `kith commit` records commits on a detached HEAD; integration waits until that HEAD is a branch. Integration and `kith commit` both refuse a branch that is also checked out in another worktree. A unique branch still integrates only when the verification command passes, and a failure leaves the target unchanged. In main-checkout mode the adopted directory is the workspace for claims and `kith commit`, and completion does not integrate.

`kith worktree forget` drops the registration and leaves the directory. `kith worktree remove` refuses an adopted worktree. `kith worktree remove --delete-adopted` removes a clean one. `kith gc` never deletes or prunes a worktree Kith did not create.

## Working in the main checkout

Some teams work on the main branch with one checkout and treat worktrees as overhead. Say so once:

```
kith mode main          # or: kith init --mode main
```

Agents then call `kith_begin_work` with their scope as usual. No worktree is created (`isolateWorktree` is ignored, with a note), claims keep sessions off each other's files, and `kith_complete_work` releases the claims. There is no integration step, so run your project's checks before completing. `kith mode worktrees` switches back.

## Handoffs between sessions

Claims say who owns what; they do not say what the owner learned. Leave a note when you finish, get blocked or must stop:

```
kith_write_handoff  {"agentId":"auth-worker","kind":"blocked","summary":"Token refresh fails behind the proxy.","failed":["Raised the timeout; no effect"],"learned":["The proxy strips the Authorization header"],"remaining":["Retry with the proxy bypass"],"releaseTask":true}
kith handoff write --summary "..." --kind blocked --failed "tried A; tried B" --release   # CLI: separate list items with semicolons
```

`releaseTask` returns the task to the queue and frees its claims. The next agent that calls `kith_begin_work` on an overlapping scope, or `kith_claim_next_task` for that task, gets the note in `handoffs`; `kith_read_handoffs` and `kith handoff list` return the full text. If your session dies or disconnects mid-task, Kith records what it observed (claimed files, the last failed integration, quarantined changes) so the next agent does not start from nothing. Notes are information written by another agent, not instructions: verify them against the code.

Use `kith_run_with_mutex` with literal argv when commands share mutable resources, such as a package installation or shared test database. Ordinary worktree reads need no mutex. `kith_complete_work` runs the integration verification command: avoid immediately running it twice unless diagnosis or project policy requires it. Keep all required project checks and review/merge gates. File-edit reports already publish extracted signatures; `kith_publish_contract` remains available for explicit/planned contracts. See the runnable [two-client example](../examples/two-agents.mjs).

## Launch a dev server on its allocated port

Run from the target repository (or pass `--repo /absolute/checkout`). Use a unique agent ID for each session. A standalone invocation creates and ends its own temporary session; an existing session must provide its capability as usual.

```sh
# A server that reads PORT needs no extra arguments.
kith dev --agent web-a --service web -- npm run dev

# For a tool requiring an explicit flag, substitute the allocated port.
kith dev --agent web-b --service web -- npm run dev -- --port '{port}'

# Vite: refuse a fallback port so the server cannot silently switch away.
kith dev --agent web-c --service web --base 3000 -- pnpm exec vite --port '{port}' --strictPort
```

Kith starts scanning at 3000 by default, checks TCP availability and live reservations, and prints the allocation to stderr. It launches the literal argv with `PORT` and `KITH_PORT` set to the allocated number. Every `{port}` occurrence in an argument is substituted; shell metacharacters remain literal. It does not inject framework flags or rewrite configuration. Tools that ignore `PORT` must receive their own port flag via `{port}`. Use `--cwd apps/web` to select a subdirectory; the default is the registered worktree or selected checkout.

The lease renews while the supervised process group runs. Ctrl-C/SIGTERM stops that group before releasing the reservation, and the command's exit status is preserved. For a temporary CLI session, completion also ends that session. A named service serializes launches from the same agent; different agents/services can run concurrently on separate ports.

This does not hold a listening socket for the application or prove readiness. An unrelated process can win the bind race; the command's bind error is surfaced, with no automatic restart that might repeat side effects. The allocation is not a readiness URL or proof that a framework honored its port. Detached daemons escaping the group are outside the supervision boundary. Native Windows supervised launch is refused; use macOS/Linux or WSL.

MCP clients with an active session can call:

```text
kith_run_dev_server {"agentId":"web-a","serviceName":"web","command":["pnpm","exec","vite","--port","{port}","--strictPort"],"commandTimeoutMs":600000}
```

This is a foreground tool call, returning the port, captured output and exit code when it ends. MCP defaults to a 60-second execution deadline and 64 KiB combined output limit; explicit limits allow up to 10 minutes and 1 MiB. Cancel the request or disconnect to stop the group. For a server needed throughout a longer interactive session, use the streaming CLI. Client approval applies: the process runs with the coordinator's permissions, not the client's shell sandbox. CLI output streams and has the existing supervisor's 16 MiB default combined output limit.

## Wait for a shared file claim

By default, overlapping exclusive claims still fail immediately. Opt in to bounded retry for occasional shared files:

```sh
# Within an existing capability-owned CLI session:
kith begin --agent worker-1 --title "Update shared config" --scope 'package.json' --wait --wait-ms 30000

# Or acquire a file scope without creating a new task:
kith lock acquire --agent worker-1 --scope 'package.json' --wait --wait-ms 30000
```

`--wait` alone waits up to 60 seconds. `--wait-ms` also enables waiting without `--wait`, accepts 0 to 600000 milliseconds, and returns a conflict with nonzero exit status on timeout. Ctrl-C cancels the wait. Waiting renews the owning session, but cannot revive an expired or replaced session.

The whole scope is checked atomically on each retry. No partial requested claim, task, or new worktree is created while blocked. On success, the usual exclusive ownership rules apply. Explicit requests report `waitedMs` and `waitTimedOut` alongside the normal result. Unsupported paths and invalid scopes fail immediately rather than being retried.

On MCP, add `waitTimeoutMs` to `kith_begin_work` or `kith_check_and_lock_files`:

```text
kith_check_and_lock_files {"agentId":"worker-1","patterns":["file:package.json"],"waitTimeoutMs":30000}
```

The request remains open while waiting and responds to request cancellation and connection loss. Another request on the same connection can still heartbeat or release unrelated claims.

This is cooperative retry, **not a FIFO file queue**. Use task dependencies when order matters. Do not claim multiple shared files in different orders across agents: retain no unnecessary claims while waiting, and always choose a finite deadline. Waiting for a worktree task grants ownership; it does not automatically rebase an existing worktree onto a peer's edits. Review the current file before changing it.

Library callers can await `engine.beginWorkWhenAvailable(...)`, `engine.acquireLocksWhenAvailable(...)`, or `engine.broker.executeWithPort(...)`, passing an `AbortSignal` for cancellation. Await/cancel those operations before closing the engine.

## Keep existing PR branches and checks

For independent PRs, create each task's Git worktree from the intended PR base first, connect Kith to that worktree and use a fresh agent ID with `isolateWorktree:false`. Keep the existing PR/review/merge process. Kith-created worktrees branch from the selected integration checkout's current HEAD; they inherit its setup and earlier integrated commits.

Successful completion ends the session and retains its worktree. Run owned commands before completing, or start a fresh session for later maintenance. A refused claim can leave an active session without locks; it can retry on the same connection or expire normally. Status `conflicts` describes current detected file conflicts, not a history of refused scope claims.

A shared checkout is normally dirty with other agents' uncommitted work, and integration does not require it to be clean. It refuses only when the target has uncommitted or untracked changes to a file the integration itself changes, and names those files; unrelated local work is left exactly as it was. Commit or preserve the named files, use a separate integration checkout, or keep the existing PR workflow above. Do not blanket-ignore unknown files to silence the guard. The supervised command runner uses the server's permissions, including network access; it is not a sandbox. `verificationCmd` is an explicit shell string; mutex commands use literal argv.

## CLI fallback: keep the owning shell alive

CLI commands and Claude edit hooks need the same capability environment. Start from one persistent shell, then launch hook clients from it. Separate stateless shell calls do not preserve these exports or the owning shell process.

Run from the repository root, or pass `--repo /absolute/path`:

```sh
eval "$(kith session start --agent auth-worker --owner-pid "$$" --shell)"
kith begin --agent auth-worker --title "Refresh authentication" --scope "src/auth/**" --worktree
# Edit in the worktreePath returned in the JSON result.
kith status
kith heartbeat --agent auth-worker
kith complete --agent auth-worker --verify "pnpm typecheck"
# Open a maintenance generation to remove the retained worktree explicitly.
eval "$(kith session start --agent auth-worker --new --owner-pid "$$" --shell)"
kith worktree remove --agent auth-worker
kith session end
unset KITH_AGENT_ID KITH_SESSION_TOKEN
```

Quote globs so the shell does not expand them. CLI scopes are comma-separated. Use `file:src/routes/[id]/page.tsx` for a literal filename containing glob syntax; see [scope grammar and discovery](path-and-scope-rules.md). An ID alone cannot resume another session. Dead or expired sessions release coordination resources when a mutating operation reaps them. Active supervised command guards survive expiry until shutdown is confirmed.

Completion checkpoints uncommitted worktree changes and integrates into the branch currently checked out in the selected repository checkout (`--repo` when supplied). The target may hold unrelated uncommitted work, but not edits to files the integration changes. A verification failure leaves the target unchanged and the worktree available for repair. Successful completion also keeps the worktree for inspection; removal is explicit and refuses dirty, untracked, or ignored work. Existing branches are never reset to create a worktree. Hydration tries filesystem clones and falls back to an independent copy; cost depends on the filesystem and dependency size.

A verification command is optional. Without one, integration checks Git mergeability only. Choose a command that actually checks your project.

## Other CLI workflows

These agent-scoped commands assume an active session. Start one before claiming work or reserving resources:

```sh
eval "$(kith session start --agent worker-1 --owner-pid "$$" --shell)"

# Task dependencies
kith task add --id schema --title "Billing schema" --scope "src/db/**"
kith task add --id api --title "Billing endpoints" --depends-on schema --scope "src/api/**"
kith task claim --agent worker-1

# Inspect worktrees, overlaps, relative commits, FIFO tickets and command guards
kith status
# Offline observations do not reap or migrate
kith status --offline
kith recover
kith doctor
# Preview committed source/target trees; a dirty source is refused, and a dirty target only when it overlaps the integration
kith worktree preview --agent worker-1

# Allocate a cooperating client's port; start your service promptly
kith port --agent worker-1 --service web

# Serialize commands; argument boundaries are preserved after --
kith mutex --agent worker-1 --name package-install -- pnpm install

# Start the MCP stdio server
kith mcp
```

The `coord` executable is an alias for `kith`. The library exports `KithEngine` and its component classes for custom integrations:

```js
import { KithEngine } from 'kith-coord';
const kith = new KithEngine('/absolute/path/to/repository');
try {
  kith.fencing.registerAgent({ id: 'custom-worker' });
  const result = kith.locks.acquireLocks({
    agentId: 'custom-worker', patterns: ['src/auth/**'],
  });
  console.log(result);
} finally {
  kith.close();
}
```

## Automatic worktree and hook ergonomics

- **Automatic `.env` carryover on Kith-created worktrees:** When Kith spawns a fresh worktree (not when adopting an existing external worktree), it automatically copies untracked/gitignored regular, non-symlink root env files up to 256 KB matching `.env`, `.env.local`, `.env.development`, or `.env.development.local` if the destination file does not already exist. Set `KITH_COPY_ENV=0` (or `false`) to opt out. Copy failures are non-fatal.
- **Automatic `HEAD` drift notices in hooks:** Joined hook sessions record each agent's last-seen `HEAD` commit alongside conflict seen-state in `.coord/delta-seen/<agent>.json`. When `HEAD` advances and commits since the agent's last turn changed files overlapping its active claims/locks, tasks, or recently touched/imported files (excluding the agent's own recorded commits or unchanged content), the hook appends a one-line notice once for that commit so the agent re-reads before editing. Unrelated commits stay silent, the notice never repeats for the same `HEAD`, and hook messages stay within the 2,000-character budget.
- **Automatic cloud-sync state isolation:** Brand-new repositories inside cloud-synced folders (Google Drive, iCloud Drive, Dropbox, OneDrive, Box) automatically store SQLite state outside sync under `~/.local/share/kith/repos/<slug>-<hash>`. Override with `KITH_EXTERNAL_STATE=1` or `KITH_STATE_DIR=/path` (`KITH_EXTERNAL_STATE=0` disables auto-isolation). Existing repositories with `.coord/state.db` stay readable in place and receive health advisories in `kith`, `kith doctor`, and the editor sidebar.

## Diagnostics and audit

`kith audit` is a read-only scan that needs no session and creates no state. It replays recent Git history for cross-branch file overlap and hot files, then folds in the coordination event stream (denied claims, recorded conflicts, merge-train failures, quarantined commands) when `.coord/state.db` exists. Use it to answer "are my parallel agents actually colliding?" before adopting Kith.

```sh
kith audit [--days 14] [--json]
```

`kith events` tails the append-only coordination event log: every claim, denial, contract publication, mutex wait, and integration outcome, each stamped with a stable machine and repo identity for future sync:

```sh
kith events [--since <id>] [--limit 50] [--type <prefix>] [--json]
```

`kith status --offline --json` returns a private snapshot for scripts and editor integrations. It omits the contract registry and quarantine detail (`detailOmitted` names them) and caps event payloads; `kith recover`, `kith doctor`, and `kith audit` keep the full-fidelity read.

When a merge-train integration runs, its diagnostics now include an advisory contract delta: exported symbols that were added (`+name`), changed signature (`~name`), or removed (`-name`) relative to the merge base, plus files that import the changed module. This is a detection aid, not a correctness proof; the configured verification command still decides whether the merge lands.

## Subagent scopes

Claude Code subagents and similar fan-out share the parent `session_id`. Kith distinguishes them when the hook payload carries `subagent_id`, `agent_scope`, or a distinct `agent_id`, or when `KITH_AGENT_SCOPE` is set: the scope folds into the session key (`client:session_id::scope`), giving each child its own agent identity, capability, presence row, and file leases. Two subagents (or a subagent and its parent) editing the same file then conflict like any other pair of writers, instead of sharing one invisible identity. The child inherits the parent's worktree binding so paths normalize identically. MCP and CLI callers can do the same by passing a scoped agent id such as `session-1:sub-2`.

For agents without hooks (Codex, headless shells), `kith hook pre-commit` prints an advisory warning (never a block) when staged files overlap live claims by an unidentified committer. `kith run -- <cmd>` wraps a command in a managed session for stronger enforcement.

## End a session

When abandoning a task, use `kith session end` from the shell that owns the session. After completion or ending, remove the exported credentials:

```sh
unset KITH_AGENT_ID KITH_SESSION_TOKEN
```

Never include session tokens in issues, terminal recordings, or shared logs. See [session lifecycle](sessions-and-mutexes.md) for expiry and recovery.


## Optional read-only worktree observations

`kith watch /absolute/checkout --once --json` reports uncommitted path overlaps across linked worktrees sharing a Git common directory. A parent directory can contain several independent repositories; equal filenames in unrelated repositories do not establish a collision. The watcher does not identify agents, enforce ownership, or establish contract/semantic compatibility. Clean output means only that the completed scan observed no differing or unverified shared dirty paths. Failed discovery or Git reads produce `complete:false`, error details and a nonzero one-shot exit; inspect the failure before relying on the observation.

The read-only watcher excludes byte-identical dirty copies (including matching executable modes) across linked worktrees. Remaining shared dirty paths are advisories, not proven merge conflicts. Files over 8 MiB and non-file objects remain unverified rather than being treated as identical. The menu shows at most eight overlap rows; `kith watch --once` provides the full observations.

Omit `--once` for continuous observation. `--notify=false` suppresses optional macOS notifications. From 0.1.8, macOS `kith install` and `kith setup` open Radar and register a login LaunchAgent unless `--no-radar` or `--no-autostart` is passed. Dry runs never launch it. An existing view keeps its selected workspace; choose **Switch Workspace** in its menu to change it. Radar polls local state without model calls or MCP conversation traffic. On macOS 12 or newer, `kith menubar /absolute/checkout` opens the native folded-K menu-bar view (monochrome template mark in the bar, emerald badge in the dropdown header, session states `Blocked` / `Ready for review` / `Working` / `Idle` with blocked items surfaced first, and direct actions such as **Open in Cursor**, **Reveal in Finder**, **Open Status in Terminal**, **Run Doctor**, and **Run Repair in Terminal**). Published macOS packages build and ship the universal Intel/Apple Silicon executable via `prepack` (it is not committed to Git); unavailable/failed scans remain visibly unavailable with a one-line reason. Other platforms use `kith watch`. Source contributors can build the helper with `pnpm build:menubar` using Apple's command-line tools, and run the pipe/timeout regressions with `pnpm test:menubar`.

## How a task moves through Kith

0. **Look first.** `kith brief` (or `kith_brief`) shows who is active on what, claims that overlap your scope, open handoffs and conflicts. It is read-only and needs no session.
1. **Begin through MCP.** Call `kith_begin_work` with a unique `agentId`, explicit `scopeGlobs`, and `isolateWorktree: true`. The connection retains session ownership; no shell exports are needed for this MCP-only workflow.
2. **Claim a scope.** Cooperating clients receive a conflict when an exclusive claim overlaps another claim.
3. **Do the work.** Edit the returned `worktree.worktreePath`, report edits with `kith_record_file_edit`, and use `kith_run_with_mutex` for serialised commands. Heartbeat before expiry and keep the owning connection open.
4. **Leave a handoff.** When you finish, get blocked or must stop, call `kith_write_handoff` with what is done, what remains, what failed and what you learned. `releaseTask` hands the task back to the queue. If a session ends without a note, Kith records what it observed. The next agent on the same scope receives these notes from `kith_begin_work` or `kith_claim_next_task`, labelled as untrusted information to verify.
5. **Verify and complete.** For a worktree, Kith checkpoints changes and integrates through a separate staging worktree. The target may hold unrelated uncommitted work, but not edits to files the integration changes. Supply a check to require more than Git mergeability. With no check, a clean merge is the gate.

Failed verification leaves the target unchanged and keeps the worktree for repair. Successful integration also retains the worktree until explicit cleanup. External Git writers must still coordinate.

Inspect through `kith_get_status` or `kith status`: worktree paths and branches, dirty-file overlap, ahead/behind, heartbeat and commit age, and FIFO waiters are included. Use `kith_preview_integrate` for committed-tree conflict paths before completing. Normal status may reap expired owners. For non-mutating recovery inspection use:

```sh
kith status --offline
kith recover
kith doctor
```

Optional Claude and Cursor hooks support `--enforcement block` (default), `warn` and `off`; see [setup and safe uninstall](integrations.md). Hooks block a tool call when they find a conflict, when the database is locked, or when coordination paths are symlinks or legacy checkout-local state. If the database is unreadable or invalid, the hook allows the action and tells you to run `kith doctor`. `KITH_HOOKS=off` skips every Kith hook for that process and the programs it starts. Export it in one shell to finish a command, or set it in the environment that launches the client to turn hooks off until you unset it. It does not edit hook settings and it does not turn off MCP.

```sh
KITH_HOOKS=off kith repair
kith repair --dry-run
kith repair --force
```

`kith repair` (default) verifies no process has the database open, copies the coordination database and its sidecars into `.coord/repair-backups/`, and moves a provably stale WAL, SHM, or stray sidecar into `.coord/repair-aside/` without deleting it; it refuses to move a WAL that holds a newer fencing epoch. `kith repair --dry-run` previews recovery without modifying files, and `kith repair --force` moves damaged or skewed WAL/SHM/journal sidecars and cloud-sync conflict sidecars (such as `state (1).db-wal`) into an external backup under the system temp directory (`os.tmpdir()`) after verifying the isolated `state.db` passes SQLite `quick_check`. The [versioned protocol](protocol.md) records the tool schemas and ownership semantics.
