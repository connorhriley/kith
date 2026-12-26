<p align="center">
  <img src="assets/brand/readme-header.png" alt="Kith: Parallel agents. Shared direction. Local coordination for coding agents at scale." width="100%">
</p>

<p align="center">
  <a href="https://github.com/connorhriley/kith/releases"><img src="https://img.shields.io/github/v/release/connorhriley/kith" alt="GitHub release"></a>
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/v/kith-coord" alt="npm version"></a>
  <a href="https://github.com/connorhriley/kith/actions/workflows/ci.yml"><img src="https://github.com/connorhriley/kith/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-MIT-22C55E" alt="MIT licence"></a>
  <a href="https://registry.modelcontextprotocol.io/v0.1/servers/io.github.connorhriley%2Fkith/versions/latest"><img src="https://img.shields.io/badge/MCP%20Registry-io.github.connorhriley%2Fkith-6b4fbb" alt="MCP Registry"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> · <a href="#what-kith-handles-automatically">What it handles</a> · <a href="#macos-menu-bar-and-editor-sidebar">macOS &amp; Editor</a> · <a href="#how-it-works">How it works</a> · <a href="#why-not-just-git-worktrees">Why not worktrees</a> · <a href="docs/install.md">Install</a> · <a href="docs/usage.md">CLI &amp; API</a>
</p>

Running multiple coding agents on one repository breaks down fast. Sessions overwrite the same files in parallel, miss `.env` setup in fresh worktrees, fight over dev-server ports and package installs, edit stale files after `HEAD` moves, or merge branches that never passed tests.

**Kith** is the local coordination daemon for running parallel coding agents at scale across Claude Code, Cursor, Codex, Antigravity, Gemini, and any MCP client. Built as a **single static Go binary** (`~8 MB`, zero Node.js runtime dependency), Kith runs a lightweight single-owner local daemon (`kithd`, ~3-10 MB RAM, ~3-4 ms hook latency) over a Unix domain socket with embedded SQLite, a compact 6-tool MCP surface, a native macOS Liquid Glass menu bar control plane, and a VS Code / Cursor sidebar extension. Everything stays on your machine: no account, no cloud server, and no model proxy.

**Status: 0.5.0 (Go core rewrite).** See [CHANGELOG.md](CHANGELOG.md) for architecture changes and migration notes from 0.3.x.

## Quick start

Requires **Git 2.38+** on **macOS, Linux, or WSL**. No Node.js runtime is required.

### 1. Install the native Go binary

```sh
# Homebrew (macOS / Linux)
brew install connorhriley/tap/kith

# Or curl installer (macOS / Linux, SHA-256 verified)
curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh | bash

# Or thin npm launcher (downloads & verifies the Go binary on first run)
npx -y kith-coord audit
```

### 2. Wire hooks, MCP clients, and macOS menu bar

```sh
kith install
kith doctor
```

`kith install` registers the compact 6-tool MCP server (`kith mcp`) for detected clients (Claude Code, Claude Desktop, Cursor, Antigravity, Codex), installs fast pre/post/stop hooks for Claude Code and Cursor, starts the single-owner background daemon (`dev.kith.daemon`), and on macOS loads the native menu bar control plane (`dev.kith.radar`).

### 3. Client-specific installs

- **Claude Code plugin:**
  ```text
  /plugin marketplace add connorhriley/kith
  /plugin install kith@kith
  ```
- **VS Code and Cursor extension (`kith-coord.kith`):**
  Search `kith-coord.kith` in Extensions (VS Code Marketplace or Open VSX), or see [extensions/editor](extensions/editor/README.md).

## See it in action

![auth claims src/auth.mjs, billing is refused that file, auth lands a verified merge, and git log shows the commits](docs/demo/demo.gif)

`auth` claims `src/auth.mjs` in a worktree. `billing` is refused the same file before it edits. `auth` integrates only after verification passes in a staging worktree, and `git log` shows the result.

## What Kith handles automatically

Kith stays out of your way until concurrent work actually collides, and runs hot-path checks in memory inside `kithd` so 15 parallel builders never stall waiting on disk locks.

| Problem at scale | What Kith does |
| --- | --- |
| Overlapping file edits across sessions | Pre-tool hooks talk to `kithd.sock` in ~3-4 ms and refuse conflicting exclusive claims before edits land (with live `Block` / `Warn` / `Paused` toggle in the menu bar). |
| Shared-checkout commits sweeping peer work | `kith commit` stages and commits only the calling session's claimed or touched paths via a temporary `GIT_INDEX_FILE`, CAS `update-ref`, and targeted index resync. |
| Isolated worktrees and missing `.env` files | `kith worktree create` (or MCP `isolateWorktree: true`) creates worktrees under `~/.local/share/kith/worktrees/` and safely copies untracked root `.env*` files (`O_NOFOLLOW`, `O_EXCL`, `<= 256 KB`, `KITH_COPY_ENV=0` opt-out). |
| Agents editing stale files after peer commits | Hooks track each session's `lastSeenHead` and inject a concise one-time notice when `HEAD` advances across overlapping paths. |
| Dev-server port clashes and racing installs | `kith mutex` serializes installs, builds, and migrations with FIFO queues, renewable leases, and process-group teardown; `kith_resource` reserves non-overlapping localhost ports. |
| Unverified merges reaching main | `kith integrate --verify "<cmd>"` merges in a detached staging worktree, protects overlapping local edits on the target branch, runs your check, and advances the ref via CAS only on pass. |
| Lost context between sessions | Scoped handoff notes (`kith handoff` / `kith_handoff` / menu bar sheet) survive session boundaries and surface on `kith brief` and session start. |
| Cloud-synced repo corruption | All state lives centrally in `~/.local/share/kith/state.db` (single-writer WAL with periodic passive checkpointing), completely outside Google Drive, iCloud, Dropbox, or OneDrive checkouts. |

## macOS menu bar and editor sidebar

Running multiple agents should not mean hunting through terminal tabs or memorizing CLI flags.

- **Native macOS Liquid Glass menu bar (`kith-menubar`):** Installed automatically on macOS (Apple Silicon and Intel) and subscribed live to `kithd.sock` push events (`0%` idle CPU). Acts as Kith's full control plane:
  - Active sessions with monochrome brand marks (Claude, Cursor, Antigravity, Codex, Gemini, Devin, OpenCode, VS Code), clickable locked files (`Option`-click for secondary editor), single-lock and unlock-all controls, and one-click **Release Session**.
  - Workspace-scoped **Repositories** with live changed files, active lock force-unlock, **Worktrees** (create, open, integrate into branch, remove), repo handoffs, live **Workflow Mode** (`main` / `worktrees`), and **Collision Audit**.
  - Workspace **Handoffs** (click to copy + native **Write Handoff Note...** sheet) and live **Activity** event log.
  - **Settings** for live **Hook Enforcement** (`Block Conflicts` / `Warn Only` / `Paused`), zero-subprocess **Clients & Hooks** inspection, **Alert on Conflicts** notifications, **Daemon** health / silent **Compact State (GC)** / restart, and **Copy Workspace Brief**.
- **VS Code and Cursor extension (`kith-coord.kith`, 112 KB VSIX):** Calls the native Go `kith` binary directly for the Fleet Webview sidebar, Explorer file ownership badges (`C1`, `X1`, `U1`, `!`), Audit, Doctor, GC, and per-agent Release Session.

## How it works

```mermaid
flowchart LR
  C1["Claude / Cursor Hooks (~3ms)"] --> S["kithd.sock (AF_UNIX)"]
  M1["MCP Clients (6 compact tools)"] --> S
  UI["macOS Menu Bar / Editor / CLI"] --> S
  S --> D["kithd (Single-Owner Go Daemon)"]
  D --> DB["~/.local/share/kith/state.db (SQLite WAL)"]
```

Every hook, MCP client, CLI command, and UI surface speaks newline-delimited JSON-RPC over `~/.local/share/kith/kithd.sock`. `kithd` holds active sessions, locks, mutexes, and port leases in memory with a single SQLite writer connection, eliminating multi-process database lock contention and keeping idle memory around 3-10 MB. If `kithd` is not running, any CLI/hook/MCP call auto-starts it cleanly under an exclusive `flock`.

The compact MCP server exposes 6 composite tools (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`) to minimize context token overhead across models.

## Why not just git worktrees?

A Git worktree gives each agent a directory and a branch. It does not prevent two branches from editing the same files simultaneously, copy local `.env` files, warn agents when `HEAD` moves, reserve dev ports, serialize installs, gate merges behind verification, or pass handoff notes to the next session.

Kith supports both **`main` mode** (multiple agents sharing one checkout with exclusive file locks and scoped `kith commit`) and **`worktrees` mode** (isolated worktrees with `.env` carryover and verified staging integration).

| | Git worktrees | Kith |
| --- | --- | --- |
| Checkout layout | One directory and branch per checkout | Isolated worktrees (`worktrees` mode) or shared checkout (`main` mode) |
| Overlapping edits | Discovered at merge time | Exclusive claim refused in ~3 ms before the second agent edits |
| Local `.env` setup | Manual copy per worktree | Automatic safe carryover on Kith-created worktrees |
| Upstream `HEAD` drift | Agent edits stale files silently | One-time hook notice when `HEAD` moves across overlapping paths |
| Dev ports and installs | Not handled | `kith mutex` and `kith_resource` serialize shared commands and ports |
| Check before integration | Manual | Staged detached worktree merge with `--verify` and CAS ref update |
| Live visibility | `git worktree list` | macOS menu bar control plane, VS Code/Cursor sidebar, `kith top`, `kith audit` |
| Hosted service | None | None |

### Boundaries (what Kith is not)

- **Not a process sandbox:** Claims bind cooperating clients using Kith hooks or MCP tools. Native edit-blocking hooks run in Claude Code and Cursor; Codex CLI and other MCP clients coordinate through the 6 MCP tools. For process and machine safety guardrails alongside Kith, see [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead) ([using with Kith](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md)).
- **Not a model proxy:** Kith never intercepts LLM API traffic or sends repository data off your machine.
- **Honest integration gates:** Without `--verify`, `kith integrate` still verifies a clean Git merge and protects overlapping dirty files on the target checkout, leaving the target branch untouched on failure.

## Daily commands

- `kith` / `kith status` / `kith top`: workspace overview and live terminal fleet
- `kith brief` / `kith audit` / `kith events`: situational briefing, collision/churn audit, and event log
- `kith mode [main|worktrees]`: inspect or switch repository workflow mode
- `kith worktree create|list|remove` and `kith integrate [--verify "<cmd>"]`: isolated worktrees and verified merges
- `kith commit -m "<msg>" [files...]`: scoped shared-checkout commits
- `kith mutex <name> -- <cmd>` and `kith run [--worktree] -- <cmd>`: supervised command exclusion and runner
- `kith install` / `kith uninstall` / `kith doctor` / `kith gc`: setup, diagnostics, and state compaction

Set `KITH_HOOKS=off` for a single shell, or toggle **Settings -> Enforcement** in the macOS menu bar to switch between `Block Conflicts`, `Warn Only`, and `Paused`.

## Building from source

Requires **Go 1.24+** (and Apple Command Line Tools on macOS to compile `kith-menubar`):

```sh
make build        # builds bin/kith
make test         # runs go vet ./... and go test -race ./...
make menubar      # builds universal bin/kith-menubar and runs native Swift checks (macOS)
make editor       # runs editor extension tests and builds artifacts/kith-editor.vsix
make cross        # cross-compiles static darwin/{arm64,amd64} and linux/{amd64,arm64} binaries
```

## Documentation

- [Architecture](docs/architecture.md): Go daemon, Unix socket protocol, storage, and Git plumbing
- [Install guide](docs/install.md): Homebrew, `install.sh`, npm launcher, Claude plugin, and editor setup
- [CLI & workflow guide](docs/usage.md): day-to-day workflows and command reference
- [Reliability contract](docs/reliability.md): boundaries, recovery, and guarantees
- [Roadmap](docs/roadmap.md): priorities and release gates
- [Changelog](CHANGELOG.md): release history and upgrade notes

[MIT licensed](LICENSE). Participation follows the [community expectations](CODE_OF_CONDUCT.md).
