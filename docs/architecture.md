# Architecture

Kith runs locally as a single static Go binary (`kith`) with a single-owner local daemon (`kithd`) serving newline-delimited JSON-RPC over a Unix domain socket (`~/.local/share/kith/kithd.sock`, mode `0600` with peer UID verification via `LOCAL_PEERCRED` / `SO_PEERCRED`).

## Core components

| Package | Responsibility |
| --- | --- |
| `cmd/kith` | Single static CLI entry point (`daemon`, `hook`, `mcp`, `status`, `brief`, `top`, `commit`, `mode`, `worktree`, `integrate`, `audit`, `mutex`, `run`, `events`, `gc`, `install`, `uninstall`, `doctor`) |
| `internal/daemon` | Single-instance `flock`-guarded Unix domain socket server (`kithd`), auto-start client, protocol upgrade restart, background 15s lease reaper, 5m passive WAL checkpointer, and pub/sub `subscribe` push stream |
| `internal/engine` | Single-owner in-memory coordination state (sessions, scoped subagents, exclusive locks, `HEAD` drift tracking, tasks, handoffs, workflow mode, global enforcement mode, in-memory mutex and port leases) |
| `internal/store` | Single-writer embedded pure-Go SQLite (`modernc.org/sqlite`, `MaxOpenConns(1)`, WAL mode, `auto_vacuum = INCREMENTAL`, rolling 10k event cap) at `~/.local/share/kith/state.db` plus one-time read-only legacy `.coord/state.db` importer |
| `internal/repo` | Zero-fork `.git` / common-git-dir discovery, multi-repo child discovery, physical symlink resolution, in-memory `.gitignore` cache, and off-hot-path parallel Git dirty-file / cross-worktree overlap inspection |
| `internal/glob` | Exact path normalization, supported glob intersection, and `symbol:` lock matching |
| `internal/proc` | Zero-fork OS process inspection (`unix.SysctlKinfoProc` on macOS, `/proc` on Linux) for live PID/start-time verification |
| `internal/gitops` | Safe scoped shared-checkout commits (`GIT_INDEX_FILE` + `git commit-tree` + CAS `git update-ref` + targeted index resync) and fast destructive-git Bash guard |
| `internal/worktree` | Isolated linked worktrees under `~/.local/share/kith/worktrees/<repo>-<id>/<session>` with `O_NOFOLLOW`/`O_EXCL` `.env*` carryover (`<= 256 KB`) and safe removal |
| `internal/merge` | Serialized detached-worktree merge queue (`--no-ff`), dirty-overlap-only target protection, process-group-supervised `--verify` command, and CAS ref advancement |
| `internal/audit` | Read-only lock-conflict, cross-branch `HEAD..<branch>` overlap, and churn hotspot scanner |
| `internal/run` | Supervised FIFO renewable-lease command mutexes (`kith mutex`) and managed execution wrapper (`kith run`) |
| `internal/hook` | Fast fail-open Claude Code and Cursor pre/post/stop/session-start/pre-commit hook adapter |
| `internal/mcp` | Compact 6-tool stdio MCP server (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`) |
| `internal/install` | Global MCP/hook config merger and macOS LaunchAgent (`dev.kith.daemon`, `dev.kith.radar`) installer/doctor |
| `src/menubar` | Native Swift/AppKit macOS Liquid Glass menu bar control plane (`kith-menubar`) subscribed directly to `kithd.sock` |
| `extensions/editor` | Lightweight VS Code / Cursor TypeScript extension (`112 KB` VSIX) delegating status, audit, doctor, GC, and MCP registration to the native Go `kith` binary |

## Concurrency and state boundaries

1. **Single-owner writer:** Only `kithd` opens `~/.local/share/kith/state.db` for writes, using a single pooled SQLite connection. Concurrent hooks and MCP calls serialize in memory under Go's `sync.RWMutex` and flush state mutations without multi-process `SQLITE_BUSY` contention.
2. **Central state outside cloud sync:** Storing `state.db` under `~/.local/share/kith/` keeps SQLite WAL files completely outside repository trees and cloud-synced directories (iCloud, Google Drive, Dropbox, OneDrive).
3. **Hot path stays in memory:** `hook.pre` and `hook.post` never spawn `git status`, `ps`, AST parsers, or whole-repo SHA-256 walks. Process liveness reaping runs on a 15-second background ticker; passive WAL checkpointing runs every 5 minutes; Git dirty-file and worktree overlap scanning runs only on UI/status queries (`status.all`) in parallel outside the engine lock.
4. **Crash recovery and persistence:** `kithd` guards its socket with an exclusive kernel `flock` (`kithd.lock`). If the daemon terminates unexpectedly (`SIGKILL`), the kernel releases the lock immediately; the next CLI, hook, or MCP call auto-starts a replacement daemon, cleans up the stale socket, and rehydrates sessions, locks, handoffs, workflow modes, and enforcement settings from SQLite.
5. **Event envelope:** Every durable event carries a monotonic `id`, `machine_id`, and `repo_id` cursor to support future cross-machine sync without schema changes.
