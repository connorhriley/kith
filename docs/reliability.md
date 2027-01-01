# Reliability, Security & Boundaries

Kith coordinates uncommitted developer work across parallel coding agents. Preserving work on disk and failing safely come ahead of convenience.

## Durability and concurrency guarantees

1. **Single-owner SQLite daemon (`kithd`):**
   - Core state lives at `~/.local/share/kith/state.db` (`MaxOpenConns(1)`, WAL mode, `journal_size_limit = 2 MiB`, periodic `TRUNCATE` checkpoints, per-repo 10,000-row rolling event retention).
   - Fleet state lives in an isolated database at `~/.local/share/kith/modules/fleet.db`.
   - Storing both databases under `~/.local/share/kith/` keeps SQLite WAL/SHM files outside repository directories and outside cloud-synced folders (iCloud, Google Drive, Dropbox, OneDrive).
   - An exclusive kernel `flock` (`kithd.lock`) guarantees at most one daemon owns the socket and database. On unexpected process termination, the kernel releases the lock immediately and the next CLI/hook/MCP call restarts `kithd` and rehydrates active state.

2. **Fail-open hooks with bounded timeouts:**
   - Pre-tool hooks use a strict `1.5s` RPC timeout (`750ms` ping) and do not retry timed-out hook calls against a busy daemon.
   - If the daemon is unreachable or times out, hooks fail open so an editor or agent is never wedged.
   - Switching global enforcement to `Warn` or `Paused` (via `Kith.app` or CLI) takes effect immediately; hooks omit `--enforcement` by default so the daemon's live mode is always respected.
   - Setting `KITH_HOOKS=off` bypasses every Kith hook in that shell/process tree without editing config files.

3. **Safe scoped commits (`kith commit`):**
   - Builds a temporary `GIT_INDEX_FILE` from `HEAD`, stages only the caller's locked/requested files, creates a commit object with `git commit-tree`, and advances the branch via compare-and-swap `git update-ref <ref> <new> <old>`.
   - Refuses commits during an active Git merge or when a requested directory contains files locked by a peer session.
   - Resyncs only committed paths into the primary index so sibling uncommitted work stays intact.

4. **Verified staged merges (`kith integrate`):**
   - Stages merges (`--no-ff`, `--squash`, or `--rebase`) in a detached temporary worktree and runs `--verify "<cmd>"` before touching the target branch.
   - Holds `integrateLocks` during verification and acquires `commitLocks` only during the brief final CAS ref promotion, so peer `kith commit` calls on disjoint files are never stalled during multi-minute test runs.
   - Captures verification output to a temporary file rather than an open pipe so detached background processes spawned by test scripts cannot hang verification.
   - Refuses to overwrite dirty overlapping files or switch branches unexpectedly, and never deletes dirty worktrees or non-`kith/*` branches during `--cleanup`.

5. **Security & trust boundaries:**
   - **Unix socket isolation:** Created under serialized `0177` umask (`0600`), verified with `os.Chmod`, and checked against same-UID peer credentials (`LOCAL_PEERCRED` on macOS, `SO_PEERCRED` on Linux).
   - **Untrusted repository safety:** `.kith.toml` `[worktree]` `setup`/`teardown`/`verify` hooks never execute automatically on clone. Users must explicitly inspect and approve the file's SHA-256 digest with `kith worktree trust` (stored under `~/.local/share/kith/trusted-hooks.json`).
   - **Injection hardening:** Installer hook paths use a strict shell-safe allowlist; macOS LaunchAgent plists and `Info.plist` XML-escape every interpolated field; macOS AppleScript Jump-to-Window and notification helpers pass untrusted values strictly as `on run argv` arguments; Git worktree commands reject leading `-` refs/paths and insert `--` terminators; `RemoveWorktree` canonicalizes paths with `filepath.EvalSymlinks` before safety checks.
   - **Glob DoS bounds:** Patterns are bounded (`MaxPatternBytes=512`, `MaxBraceGroups=8`, `MaxBraceCombinations=64`, no nested braces) and compiled to linear-time cached RE2 expressions.

## Explicit non-goals & operational boundaries

- **Cooperating agents, not OS sandboxing:** Kith enforces locks through editor/CLI hooks, MCP tools, and Git wrappers. A process that bypasses hooks and writes directly to disk via raw syscalls is outside Kith's containment boundary. For OS-level process sandboxing alongside Kith, pair with a sandbox runner such as `claude-bulkhead`.
- **Verification decides correctness:** Lock isolation and Git merges prevent textual clobbering, not logical regressions across separate files. Always pair worktree merges and Fleet dispatches with `--verify "<test command>"`.

## Diagnostics and recovery

```sh
kith doctor [dir]        # Check binary, daemon latency, Git version, SQLite integrity, and installed configs
kith gc [dir] --dry-run  # Preview expired sessions/locks to prune (strictly read-only)
kith gc [dir]            # Reap expired sessions, remove stale rows, and compact SQLite
kith session clear <id>  # Force-release a stuck session and its locks
kith uninstall --dry-run # Preview complete removal of hooks, MCP entries, LaunchAgents, and Kith.app
```

Daemon and Fleet logs live under `~/.local/share/kith/logs/` (`kith-daemon.log` and `kith-fleet.log`).
