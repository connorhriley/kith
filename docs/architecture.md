# Architecture

Kith runs locally as a static Go core binary (`kith`) with a single-owner local daemon (`kithd`) serving newline-delimited JSON-RPC over a Unix domain socket (`~/.local/share/kith/kithd.sock`, mode `0600` with peer UID verification via `LOCAL_PEERCRED` / `SO_PEERCRED`).

Optional higher-level capabilities such as **Kith Fleet** (`kith-fleet`) run as decoupled sidecar binaries speaking the `kithd.sock` v1 module contract (`internal/moduleapi`) with isolated state under `~/.local/share/kith/modules/`. Kith Core stays small (~12 MB, ~7 ms hooks) and works standalone if all modules are removed.

## Core components

| Package | Responsibility |
| --- | --- |
| `cmd/kith` | Single static CLI entry point (`daemon`, `hook`, `mcp`, `status`, `brief`, `top`, `commit`, `claim`, `mode`, `worktree`, `integrate`, `audit`, `mutex`, `run`, `events`, `gc`, `install`, `uninstall`, `doctor`, `module`) plus transparent forwarding to installed module aliases (`kith fleet`, `kith dispatch`) |
| `internal/daemon` | Single-instance `flock`-guarded Unix domain socket server (`kithd`), auto-start client, protocol upgrade restart, bounded hook fail-open timeouts (`1.5s`), clean socket teardown on shutdown, 15s lease reaper, 5m passive WAL checkpointer, and pub/sub `subscribe` push stream |
| `internal/engine` | Single-owner in-memory coordination state with per-repo indexes (`sessionsByRepo`, `locksByRepo`, `tasksByRepo`), debounced SQLite session writes, scoped subagents, exclusive locks, `HEAD` drift notices, handoffs, workflow mode, global enforcement mode, mutex/port leases, and module registry (`modules.v1`, `attention.v1`) |
| `internal/store` | Single-writer embedded pure-Go SQLite (`modernc.org/sqlite`, `MaxOpenConns(1)`, WAL mode, `auto_vacuum = INCREMENTAL`, per-repo 10k event retention) at `~/.local/share/kith/state.db` plus one-time read-only legacy `.coord/state.db` importer |
| `internal/repo` | Zero-fork `.git` / common-git-dir discovery, multi-repo child discovery, physical symlink resolution, bounded `.gitignore` cache (`GIT_OPTIONAL_LOCKS=0`, `-c core.fsmonitor=false`), and parallel Git dirty-file / cross-worktree overlap inspection |
| `internal/glob` | Exact path normalization, linear-time RE2 brace compilation (`MaxPatternBytes=512`, `MaxBraceGroups=8`, `MaxBraceCombinations=64`), glob intersection, `file:` literals, and `symbol:` lock matching |
| `internal/proc` | Zero-fork OS process inspection (`unix.SysctlKinfoProc` on macOS, `/proc` on Linux) for live PID/start-time verification, controlling TTY (`/dev/ttysNNN`) and ancestor app-bundle capture, and live agent discovery (`claude`, `codex`, `gemini`, `opencode`, `aider`) |
| `internal/gitops` | Safe scoped shared-checkout commits (`GIT_INDEX_FILE` + `git commit-tree` + CAS `git update-ref` + targeted index resync) and shared-checkout destructive-git Bash guard |
| `internal/worktree` | Isolated linked worktrees under `~/.local/share/kith/worktrees/<repo>-<id>/<session>` with `O_NOFOLLOW`/`O_EXCL` `.env*` carryover (`<= 256 KB`), `.worktreeinclude` copy-on-write reflink hydration (`cp -cR` on APFS / `cp --reflink=auto` on Linux), and SHA-256-trusted `.kith.toml` setup/teardown hooks |
| `internal/merge` | Serialized detached-worktree merge queue (`--no-ff`, `--squash`, `--rebase`, `--dry-run`, `--cleanup`), dirty-overlap-only target protection, temp-file-backed `--verify` supervision (immune to detached grandchildren), and CAS ref advancement |
| `internal/audit` | Read-only lock-conflict, parallelized cross-branch `HEAD..<branch>` overlap, and churn hotspot scanner |
| `internal/run` | Supervised FIFO renewable-lease command mutexes (`kith mutex`) and managed execution wrapper (`kith run`) |
| `internal/hook` | Fast fail-open Claude Code, Codex, Cursor and Antigravity pre/post/stop/event/session-start/pre-commit hook adapter |
| `internal/mcp` | Compact 6-tool stdio MCP server (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`) with per-repo session scoping and EOF cleanup |
| `internal/install` | Global MCP/hook config merger, full `kith uninstall`, config-verifying `kith doctor`, and macOS LaunchAgent (`dev.kith.daemon`, `dev.kith.radar`, `dev.kith.module.fleet`) + `Kith.app` bundler |
| `internal/moduleapi` | `kithd.sock` v1 module protocol structs (`Manifest`, `HostContext`, `SessionActivity`, `SessionAnnotation`, `ModuleRegistration`, `ModuleUI`, `ActionRequest`/`ActionResponse`, `DiscoveredAgent`) |

## Kith Fleet sidecar module & native surfaces

| Package | Responsibility |
| --- | --- |
| `cmd/kith-fleet` | Sidecar binary (`kith-fleet`, alias `dispatch`) serving `kith-fleet.sock`, registering with `kithd.sock`, and running the terminal view (`kith fleet`) |
| `internal/fleet` | Fleet SQLite store (`~/.local/share/kith/modules/fleet.db`), agent list (most urgent first), prompts, session history, replies and follow-ups, injection-safe window switching (`tmux`, Terminal.app, iTerm2, Cursor, VS Code, Zed, Claude Desktop sessions), scope-aware FIFO dispatch scheduler, runner adapters (`claude`, `codex`, `gemini`, `cmd`), and Git diff preview |
| `src/menubar` | Native macOS `Kith.app` menu bar (`kith-menubar`) subscribed directly to `kithd.sock` (`0%` idle CPU), declarative module menu slot renderer, and the Fleet window (`FleetHUD.swift`, global `Cmd+Shift+K` hotkey) |
| `extensions/editor` | Lightweight VS Code / Cursor TypeScript extension connecting directly to `kithd.sock` (with Go CLI fallback) for Explorer badges, accessible Fleet sidebar, Audit/Doctor/GC, and MCP registration |

## Concurrency and state boundaries

1. **Single-owner writer:** Only `kithd` writes `~/.local/share/kith/state.db` (single pooled SQLite connection) and only `kith-fleet` writes `~/.local/share/kith/modules/fleet.db`. Concurrent hooks and MCP calls serialize in memory under Go's `sync.RWMutex` and flush state mutations off-lock without `SQLITE_BUSY` contention.
2. **Central state outside cloud sync:** Storing SQLite files under `~/.local/share/kith/` keeps WAL/SHM sidecars outside repository trees and cloud-synced directories (iCloud, Google Drive, Dropbox, OneDrive).
3. **Hot path stays in memory:** `hook.pre` and `hook.post` never spawn `git status`, `ps`, or whole-repo SHA-256 walks. Process liveness reaping runs on a 15-second background ticker; passive WAL checkpointing runs every 5 minutes; Git dirty-file and worktree overlap scanning runs off-lock with a stale-while-revalidate singleflight cache.
4. **Crash recovery and persistence:** `kithd` guards its socket with an exclusive kernel `flock` (`kithd.lock`). If the daemon terminates unexpectedly (`SIGKILL`), the kernel releases the lock immediately; the next CLI, hook, or MCP call auto-starts a replacement daemon and rehydrates sessions, locks, handoffs, workflow modes, and enforcement settings from SQLite.
5. **Event envelope:** Every durable event carries a monotonic `id`, `machine_id`, and `repo_id` cursor to support future cross-machine sync without schema changes.
