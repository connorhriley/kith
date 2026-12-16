# Reliability contract and recovery

Kith coordinates cooperating coding agents through work claims, isolated worktrees, shared local resources and verification before integration. This contract describes tested behavior and recovery boundaries.

Scope intersection is exact within the documented grammar; unsupported scopes are rejected. Contract analysis is advisory. Kith does not provide an OS sandbox, distributed consensus, or proof that two changes are semantically compatible.

## Behavior covered by regression tests

- Conflicting exclusive file locks and task claims have unique owners under simultaneous process contention.
- Port reservations are rechecked atomically after asynchronous OS probes; exhaustion returns an error.
- Setup previews without writes, preserves unrelated JSON settings, and rejects malformed config before writing selected configuration.
- Worktree creation refuses an existing path or branch; removal refuses local, untracked, or ignored changes. An adopted worktree is not deleted or pruned by garbage collection or `kith worktree remove`. Explicit `--delete-adopted` still refuses a dirty tree. Integration of an adopted branch stays behind the verification command; a detached HEAD and a branch checked out elsewhere are refused before that command runs.
- Integration refuses a dirty target and concurrent Kith integrations; failed or mutating verification preserves the target and source worktree for retry. Checks cannot change the candidate commit, tracked/index contents, or leave new nonignored files behind.
- Unresolved Git conflicts fail integration without custom source/JSON rewriting. Source and target work remain available for explicit repair and retry.
- Shadow-tree deletions reach Git; invalid merge inputs surface errors.
- Bash recovery preserves current workspace bytes by default and saves before/after copies.
- Event pagination does not acknowledge unseen events.
- Commands passed after `--` retain their argument boundaries and child exit status.
- Long commands renew leases; expiry, cancellation, supervisor death, and suspension do not permit overlapping guarded command groups.
- FIFO tickets survive release, and cancelled waiters do not block the queue.
- Separate CLI/MCP clients cannot mutate a live ID without its capability; old tokens cannot clean up a replacement session.
- Generated hook commands, MCP wire initialization/calls, worktree reporting, failed verification followed by repair/retry, completion, and disconnect recovery run end to end against actual subprocesses.
- A killed MCP owner can be recovered from a stopped database/WAL backup: its task is requeued, old capability rejected and worktree preserved for a new owning session.
- Unknown or missing schema versions are refused before writable database setup. Failed legacy migrations roll back ownership/schema changes and preserve workspace and recovery files.

These are test scenarios, not universal guarantees. CI coverage and real usage need to grow together.

## Important limits

**Hooks.** Clients must actually invoke hooks, use the same repository state, and agree on agent IDs. Missing or bypassed hooks do not prevent filesystem writes. Claude/Cursor hooks need matching `KITH_AGENT_ID` and `KITH_SESSION_TOKEN` when mixed with CLI commands. A hook blocks only when it has found a conflict or a policy violation for that action (exit 2 on a pre-tool hook). If the database is unreadable or invalid — schema, fencing counter, stale WAL, or SQLite corruption — the hook allows the action and tells you to run `kith doctor`. A database locked by another process, a symlink under `.coord`, and legacy checkout-local state still block. A process with no Kith identity is not governed and passes through; `--require-session` or `KITH_REQUIRE_SESSION=1` makes a missing session fail closed instead. `KITH_HOOKS=off` skips every Kith hook in that process and the children that inherit it, without editing hook config and without turning off MCP. Some payload shapes and client versions remain untested.

**Sessions and leases.** Mutations require a capability bound to the active session generation. Process anchors are fixed on resume, real process identities replace test liveness sentinels, and expired/completed sessions cannot be revived by heartbeat. Sessions default to five minutes; use heartbeat before expiry. A live process id is not a heartbeat. Hook sessions renew on their own hook or tool call for the idle window (20 minutes by default, `KITH_IDLE_SESSION_MS`). Another agent's command does not extend them. An idle session that holds nothing does not block shared-checkout Git commands, and another agent may reap it; a session that still holds claims, locks, resources, or a worktree stays protected. Supervised command mutexes renew their leases and preserve FIFO tickets across handoff. Active command-group guards survive expiry and are released only after the group stops. A protected daemon that escapes its group is outside this boundary. See [sessions and mutexes](sessions-and-mutexes.md) for lifecycle, cancellation, and upgrade details.

**Bash recovery.** Snapshots skip large files, symlinks, and generated/dependency directories. One snapshot is stored per agent. Overlapping commands can replace snapshots, and a shared-workspace snapshot cannot distinguish a sibling's legitimate concurrent edits from a command's unauthorized edits. The default saves current and pre-command recovery copies without changing workspace bytes. Explicit library callers can opt into `restoreLockedFiles: true` only when they control all writers; restoration is best effort and can restore older bytes. Prefer worktrees. This is not a safe attribution or security mechanism.

**Native Windows.** Version 0.1.1 validates MCP claims, worktrees, ports, integration, killed-owner recovery and conservative setup. Supervised mutex commands and shell hooks remain refused; use macOS/Linux or WSL for those guarantees. See [platform evidence](client-validation.md#native-windows). These fixes are included in npm `kith-coord@0.1.1`.

**Ports.** A reservation coordinates Kith clients but releases its OS probe socket immediately. Another process can bind the port before your service does. Handle bind failures.

**Git.** Integration targets the currently checked-out branch, not a hardcoded main branch. External Git writers can race with integration. Dependency hydration and speculative verification may run project code with your privileges. Verification uses a shared dependency symlink in the staging tree; choose checks that do not mutate shared dependencies. Worktree hydration can copy `.env` files; treat those worktrees as sensitive.

**Configuration.** Preflight refuses malformed selected configuration before writes. Private setup backups are persisted before client-file writes; disk failure can still leave partial configuration requiring inspection. Backup files are flushed on Windows, but Node cannot flush parent directory entries there; setup-ledger survival across sudden power loss is not guaranteed. Uninstall restores only unchanged recorded writes and preserves user edits, coordination state and the ignore rule. Custom Git hooks and third-party hook managers require manual integration. See [setup recovery](integrations.md#diagnose-and-undo-setup).

## Recovery

1. Stop all clients, writers and supervised commands. Inspect Git status in every worktree. Use `kith status --offline` or `kith recover` for inspection without migration/reaping; `kith doctor` diagnoses configuration/runtime and a stale WAL. `kith repair` is the only command that changes coordination files, and only for that stale-WAL case. These read-only commands use a private snapshot of the database and its sidecars, then delete that directory before they return, including when the read fails. A WAL larger than 1 MB is compacted to the logical database first, so the snapshot is not a second copy of an uncheckpointed WAL. Original bytes are left alone. An unstable or damaged snapshot is reported unavailable. On startup, Kith also deletes `kith-observe-*` and `kith-merge-probe-*` directories in the temp directory that are older than an hour, and keeps one whose owner process is still alive. A snapshot marked abandoned after a failed delete is removed on that sweep even if it is younger than an hour. Normal CLI/MCP status opens the engine and may migrate or reap owners.
2. Preserve worktree contents and quarantine files before removing state. Never delete `.coord` as routine cleanup: it contains worktrees, snapshots, and quarantine backups.
3. If integration reports busy after a crash, inspect `.coord/merge-train.lock`, confirm its process is no longer running, and preserve any `_merge_train_*` worktree before manually removing the stale lock.
4. Repair conflicts or failed checks in the source branch/worktree, then retry integration on the same session with a suitable verification command. Use checks that leave tracked/index contents and HEAD unchanged. Put formatters and fixers in the source worktree first. Ignored build/test outputs and Kith's unchanged dependency hydration are allowed; new nonignored staging files are rejected.
5. To remove a worktree, commit or preserve local files first. After completing its session, start a new maintenance generation with `kith session start --agent <id> --new --owner-pid "$$" --shell`. Kith deliberately does not force removal.
6. Inspect `mutex_runs` before manually removing a stuck command guard. Confirm its worker group and protected descendants cannot still execute. A process that escaped the group may require external recovery. Never clear a live guard to bypass a busy result.

### Stopped database backups and interrupted agents

Preserve `state.db` together with any matching `state.db-wal` and `state.db-shm` files after every client/writer has stopped. Keep worktrees, snapshots, quarantine copies and the private `setup/` ledger too. `recover` reports retained worktree directories, recorded owners, expired claims, unfinished integrations and lock-file presence; it does not repair or release anything. A crash can leave committed data only in the WAL; copying `state.db` alone can lose it. Restore the database and its matching sidecars as one stopped set, preserving the current set separately first. Never mix a restored database with sidecars from another snapshot or restore while old clients remain alive.

`kith repair` handles one case: the main `state.db` passes integrity and SQLite can read the sidecar WAL as a consistent older database. It refuses while any process has the database open, and it checks again immediately before moving anything. It first copies `state.db`, the WAL, the SHM, a rollback journal, and stray `state*.db-wal` files into `.coord/repair-backups/<time>/`. When that replay is consistent and older, it moves those sidecars into `.coord/repair-aside/<time>/`. It does not delete them. It leaves a WAL in place when the replay is newer, damaged, or its fencing epoch cannot be read, when the main file itself is damaged, or when a non-empty rollback journal is present. `kith doctor` reports a consistent stale WAL and points at `kith repair`. This does not reconstruct lost ownership or repair arbitrary corruption.

After an MCP owner dies, reconnect and inspect the queued tasks and retained worktree before claiming work. `kith_claim_next_task` with the same agent ID can create a fresh session generation and retain that worktree; verify the returned task ID/scope before continuing because it claims the highest-priority eligible task. The old capability is invalid. Do not request another isolated worktree over the retained path: creation deliberately refuses to replace existing work. Repair/report edits there, then complete with a read-only project check.

Startup also refuses missing/empty databases when worktrees or recovery files remain, orphan SQLite sidecars, missing required tables or ownership columns, invalid/regressed fencing counters and SQLite-detected page damage. It preserves that state for inspection; it does not reconstruct lost ownership. Empty first initialization can be retried only when no recovery files remain. Fencing exhaustion fails without rounding or resetting the counter.

Unsupported or missing schema metadata requires inspection of a preserved copy. Do not edit the version value to force an upgrade. A supported schema-1 upgrade invalidates legacy ownership and requeues unfinished tasks; an error rolls back those database changes. A process killed after migration writes but before commit is covered by a regression that reopens the old state, retries the upgrade and reclaims the queued task without changing unfinished files or recovery copies. Stop older clients before upgrading or retrying.

The SQLite implementation requires Node's unflagged SQLite API: [Node SQLite documentation](https://nodejs.org/download/release/latest-jod/docs/api/sqlite.html). Generated Claude integration follows the [hook reference](https://code.claude.com/docs/en/hooks) and [project MCP configuration](https://code.claude.com/docs/en/mcp).

## Existing databases

No full-text SQLite extension is required. Contracts, tasks, locks and supervised commands use the canonical tables on every supported runtime. Older derived `contracts_fts` tables are left intact but are no longer read or maintained. Stop all clients before upgrading. Do not mix versions or rely on downgrading to an older search index after new contract writes. Removing the old derived search machinery requires no schema reset or automatic repair. Kith 0.1.6 (protocol 1.4) adds one operation journal table in the same database; see below.

## Paths, scopes and merge boundaries

See [path and scope rules](path-and-scope-rules.md) for repository discovery, literal route filenames, supported glob grammar, symlink handling and conflict refusal. These checks assume cooperating writers: a process replacing filesystem links between a check and a write can race path checks. Hardlink aliases and a hostile filesystem writer are outside the containment boundary. Git merges non-conflicting edits; project verification still determines whether that combined change works.


## Observations and previews

Workspace status distinguishes recorded branch/lease from observed Git state. Dirty overlap means the same relative path is changed in multiple checkouts; it does not prove a merge conflict. Ahead/behind uses the reported target HEAD, not a fetched remote branch. Commit age does not trigger release; ownership TTL and heartbeat remain authoritative. Unavailable observations must not be interpreted as clean.

`kith_preview_integrate` uses committed source/target trees and reports Git's exact conflict paths. It refuses dirty inputs rather than silently checkpointing them. It can create unreachable Git objects but leaves files/indexes/refs untouched; normal session authorization can renew a heartbeat. Actual completion rechecks inputs and performs the requested project verification independently. A successful preview is not a verification result.

Preview refuses repositories with configured custom merge drivers because Git can execute their commands during merge-tree. It does not silently substitute a different merge policy. Actual integration can run trusted project code and still needs an appropriate verification command.


Passive CLI/menu observations use Git status and available file mtimes. They do not identify file writers or establish that a session is participating. Missing files and future timestamps cannot establish edit age and are omitted from timed recent-file lists. Incomplete scans retain unknown health; any retained findings may be stale. Use an explicit checkout and its owning session for integration, or offline inspection for recovery. Never clear warnings by deleting retained work.

The radar groups differing paths by checkout. **Active Kith lease** means a recorded active session with an unexpired lease, not proof of a live writer. **Retained** means its recorded sessions are completed, idle, dead or expired; it is not permission to delete the checkout. **No Kith session** means outside activity is unknown. **Ownership unavailable** means the preserved coordination snapshot could not be read; inspect `kith status --offline` or `kith recover` in that checkout. Reads never renew or reap owners. Git change counts exclude ignored files and say nothing about unpushed commits or whether cleanup is safe.

The menu's path count is a review list before integration, not an urgency score or a count of colliding agents. Identical dirty copies are excluded. A path shown under several checkouts need not differ between every pair. Recorded owners are not attributed as file writers. Review the worktree copies and run normal verification through the owning session before integration; preserve unfinished work in retained checkouts.

## Retrying timed-out MCP mutations

Kith 0.1.6 (protocol 1.4) supports optional [operation keys and structured failures](protocol.md#protocol-14-keyed-retries-and-operational-failures-016). Reusing a key returns the original recorded result, including failures; it never repeats the mutation. A live pending owner produces a retryable in-progress response. If the result was lost between a side effect and its database commit, the outcome is unknown and automatic execution is refused. Commands can leave partial effects despite cancellation or deadlines.

Replay is capability-protected historical access, not renewed ownership. Old session tokens cannot act on a replacement generation. Lost initial capability grants cannot be recovered with a key alone. Do not erase operation history to make a retry run; inspect effects and retained work before deliberately starting a new attempt. Keep the entire stopped database/sidecar set, because operation history and ownership belong to the same recovery snapshot.

Schema 2 to 3 adds the journal transactionally and preserves current ownership, task state, files and process guards. A killed upgrade rolls back and can be retried. Startup refuses a schema-3 database missing its journal or required columns, rather than reconstructing an empty retry history. Stop old clients before upgrading; binaries that only support schema 2 refuse schema 3. Generic storage errors stay non-retryable because they can occur after external work. There are no new services, dependencies, retry daemons or UI controls.


### Task handoff and cross-repository observations (0.1.7)

A queued task's ownership/claims and its worktree handoff commit together. If the handoff fails, task/claim mutations roll back. Any partial filesystem output stays intact for inspection; Kith never deletes it to make a retry succeed. Reusing a saved worktree requires matching Git common-directory identity, branch and exclusive registration, no unfinished tracked/untracked changes, and HEAD matching the selected checkout's HEAD. A moved, dirty or stale checkout is refused for explicit recovery.

Cross-repository advice reads explicit local TypeScript/JavaScript path aliases to tracked files in a distinct Git repository. It does not crawl folders or prove runtime compatibility. Status inspects direct aliases; concrete wildcard imports are resolved when recording edits. Inherited/referenced configuration and re-exports defer to your normal compiler and project checks. Source/config reads are capped at 64 KiB, reports at eight linked files/64 symbols and 16 KiB. Replies contain symbol names/kinds/hashes, not source initializers. MCP text replies use compact JSON without dropping fields or changing literal strings; structured responses and safety/recovery details are preserved. Partial exports suppress missing-export verdicts. Unavailable sibling ownership, Git checks or worktrees remain explicitly unavailable; advisory failure does not invalidate a successful work claim.

The menu watches a selected workspace and stores recent selections. It does not search your home directory or assume project-folder names. Switching invalidates the old view immediately; late results from an earlier selection are discarded. Task prompts belong to individual Git checkouts, not a workspace parent. Observations never identify nonparticipating writers or authorize cleanup.


### Compact MCP context (0.1.7)

Compact replies preserve actionable context: all breaking contracts, linked exports within the core inspection bounds, changed contract receipts, warnings, failures and recovery instructions. They do not guess read dependencies from write scopes. Only ordinary contract previews are limited; omitted counts and a full-registry retrieval instruction are explicit. The text footer can group repeated signatures while retaining each downstream file/agent/distance relationship; machine-readable breaking alerts retain their established fields. `includeHistory:true` retrieves completed tasks, and lock identity, fencing and expiry remain visible. Savings come from formatting, repeated signatures and internal fingerprints rather than a semantic summarizer. No model calls or extra service are needed.

### Quieter status and lease receipts (0.1.8)

Default status omits successful integration logs and reports `completedIntegrationCount`. `includeHistory:true` restores those records. Failed and in-progress integration diagnostics stay visible. Owned replies include `session.leaseExpiresAt` for the current lease, so an idle heartbeat does not need a status poll. Replayed operation keys keep the historical deadline and do not renew ownership. Together with handoffs, the brief and workflow mode, these fields are protocol 1.6. The storage schema stays 3. Opening the database creates an optional `handoffs` table; older binaries ignore it. There is no schema-version migration.
