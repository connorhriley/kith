<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/readme-header-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="assets/brand/readme-header-light.png">
    <img src="assets/brand/readme-header-dark.png" alt="Kith: Run parallel coding agents on the same codebase without collisions." width="82%">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/connorhriley/kith/releases"><img src="https://img.shields.io/github/v/release/connorhriley/kith" alt="GitHub release"></a>
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/v/kith-coord" alt="npm version"></a>
  <a href="https://github.com/connorhriley/kith/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/connorhriley/kith/ci.yml?label=CI" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-MIT-22C55E" alt="MIT licence"></a>
  <a href="https://registry.modelcontextprotocol.io/v0.1/servers/io.github.connorhriley%2Fkith/versions/latest"><img src="https://img.shields.io/badge/MCP%20Registry-io.github.connorhriley%2Fkith-6b4fbb" alt="MCP Registry"></a>
</p>

<p align="center">
  <a href="#try-it-in-10-seconds">Try it (read-only)</a> · <a href="#install">Install</a> · <a href="#why-not-just-git-worktrees">Why not just worktrees?</a> · <a href="#mac-menu-bar-and-editor">Menu bar &amp; Editor</a> · <a href="#commands">Commands</a> · <a href="docs/architecture.md">Architecture</a>
</p>

**Run Claude Code, Cursor, Codex, Antigravity, and Gemini in parallel on the same codebase without losing work.**

See every active agent and locked file in your macOS menu bar and VS Code / Cursor Explorer, block overlapping edits in ~3 ms before a write lands, keep commits scoped to one session, and test worktree merges before updating `main`. Everything runs locally in one ~8 MB Go binary.

<p align="center">
  <img src="assets/brand/kith-demo.gif" alt="Kith live walkthrough: macOS menu bar, VS Code and Cursor Explorer lock badges, 3 ms pre-edit block, and scoped commit" width="100%">
</p>

## Try it in 10 seconds

See which files your branches and sessions keep colliding on (read-only, modifies zero config files):

```sh
npx -y kith-coord audit
```

## Install

Requires Git 2.38+ on macOS, Linux, or WSL.

```sh
# Homebrew (macOS / Linux)
brew install connorhriley/tap/kith

# Or curl (macOS / Linux, SHA-256 verified)
curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh | bash
```

Wire up your installed agents, hooks, and macOS menu bar (preview first with `--dry-run`, remove cleanly anytime with `kith uninstall`):

```sh
kith install --dry-run   # preview every config change first
kith install             # connect detected clients + hooks + menu bar
kith doctor              # verify setup
```

`kith install` adds Kith's 6-tool MCP server to detected clients (Claude Code, Claude Desktop, Cursor, Antigravity, Codex), installs pre/post/stop hooks for Claude Code and Cursor, starts the local background daemon, and registers the macOS menu bar app (`Kith.app`).

Other installs:

- **Claude Code plugin:**
  ```text
  /plugin marketplace add connorhriley/kith
  /plugin install kith@kith
  ```
- **VS Code and Cursor (`kith-coord.kith`):**
  Install from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith), [Open VSX](https://open-vsx.org/extension/kith-coord/kith), or grab `kith-editor.vsix` from [Releases](https://github.com/connorhriley/kith/releases). See [extensions/editor](extensions/editor/README.md).

## What Kith gives you

| When parallel agents... | Kith handles it automatically |
| --- | --- |
| Edit the same file at once | Blocks the second edit in ~3 ms with the holder's task context and a pivot hint. Switch between `Block`, `Warn`, and `Paused` from the menu bar (or `KITH_HOOKS=off` for one shell). |
| Run `git add .` or `git commit` together | Blocks destructive whole-repo Git commands during active peer sessions and commits only one agent's files with `kith commit`. |
| Work against stale `HEAD` after a peer commits | Sends a one-time hook notice naming the overlapping files so the agent re-reads before writing. |
| Fight over `npm install`, migrations, or port `3000` | Queues exclusive commands FIFO with `kith mutex` and leases free localhost ports via `kith_resource`. |
| Spin up isolated worktrees | Creates worktrees with root `.env*` files copied safely and merges them only after your `--verify` test command passes. |
| Hand off to the next session | Stores short repo-scoped handoff notes surfaced automatically by `kith brief` and the menu bar. |

## Why not just Git worktrees?

Worktrees separate directories while agents type, so two sessions won't clobber bytes on disk. They still leave the painful gaps you hit ten times a day:

| Problem | Plain `git worktree` | Kith (main or worktrees mode) |
| --- | --- | --- |
| Two agents rewrite the same file | Discovered at merge time as a conflict | Blocked in ~3 ms before the duplicate work happens |
| Knowing who is working on what | `git worktree list` + tab hunting | macOS menu bar, Explorer badges (`C1`, `X1`, `!`), `kith top` |
| Missing `.env` in fresh worktrees | Copied by hand every time | Copied safely on `kith worktree create` |
| Committing cleanly on a shared branch | Manual partial staging | Scoped `kith commit` per session |
| Merging untested agent branches | Manual checkout + test + merge | `kith integrate --verify "<cmd>"` tests in staging before moving `main` |
| Shared dev ports & package installs | Collide across worktrees | Queued with `kith mutex` and `kith_resource` |

Use **shared `main` mode** for fast edits in one checkout, or switch any repo to **isolated `worktrees` mode** with `kith mode worktrees`:

```sh
# Shared checkout: commit only your session's files while a peer edits elsewhere
kith commit -m "Add token rotation" src/auth/token.ts

# Isolated worktree: create with .env copied, then merge only if tests pass
kith worktree create auth
kith integrate kith/auth --verify "go test ./..."
```

## Mac menu bar and editor

- **macOS menu bar (`Kith.app`):** Native Swift menu bar app (`0%` idle CPU) showing live sessions, task context, locked files, top-level worktrees, handoffs, enforcement mode (`Block` / `Warn` / `Paused`), and native macOS conflict notifications.
- **VS Code and Cursor (`kith-coord.kith`):** Adds Explorer ownership badges (`C1`, `X1`, `U1`, `!` for conflicts) and an accessible Fleet sidebar to inspect active sessions, jump to locked files, run Audit/Doctor/GC, or release a stuck session.

## Commands

```sh
kith / kith status / kith top           # Live active sessions, locks, and terminal watch view
kith brief / kith audit / kith events   # Session brief, collision/churn audit, and event log
kith commit -m "<msg>" [files...]       # Scoped commit for one session's files
kith mode [main|worktrees]              # Choose shared checkout or isolated worktrees
kith worktree create|list|remove        # Create and manage isolated worktrees
kith integrate <branch> [--verify cmd]  # Verified staging merge into target branch
kith mutex <name> -- <cmd>              # Serialized FIFO command lock
kith run [--worktree] -- <cmd>          # Run any CLI agent inside a managed session
kith install / uninstall / doctor / gc  # Setup, full teardown, diagnostics, and cleanup
```

## Scope and architecture

- **Local only & tiny:** Single static Go binary (~8 MB) + one background daemon (`kithd`, ~3-10 MB RAM). State lives outside your repos at `~/.local/share/kith/state.db` so iCloud/Dropbox/Google Drive never corrupt SQLite WAL files. Never proxies model calls or sends repo data anywhere.
- **Cooperating clients:** Hooks protect Claude Code and Cursor automatically; Codex, Antigravity, Gemini, and other MCP clients coordinate through 6 compact MCP tools (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`). For OS-level process sandboxing alongside Kith, see [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead) ([using with Kith](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md)).
- **Next up (`0.6.0`: Kith Fleet):** Live attention queue ("which agent needs input?"), 1-click jump to terminal/editor window, `.worktreeinclude` setup hooks, and squash/cleanup merges. See [docs/roadmap.md](docs/roadmap.md).

## Building from source

Requires Go 1.27+ (and Xcode Command Line Tools on macOS for the menu bar app):

```sh
make build        # build bin/kith
make test         # go vet ./... and go test -race ./...
make menubar      # build universal bin/kith-menubar and run Swift tests (macOS)
make editor       # test editor extension and package artifacts/kith-editor.vsix
make check        # full local check (gofmt, vet, race tests, editor, manifests)
```

## Docs

- [Architecture](docs/architecture.md): Go daemon, Unix-socket protocol, SQLite state, and Git plumbing internals
- [Install](docs/install.md): Homebrew, `install.sh`, npm launcher, Claude plugin, and editor setup
- [CLI & workflow guide](docs/usage.md): workflows and command reference
- [Reliability](docs/reliability.md): guarantees, limits, and recovery
- [Roadmap](docs/roadmap.md): 0.6.0 Kith Fleet and what comes next
- [Changelog](CHANGELOG.md): release notes

[MIT licensed](LICENSE). [Code of Conduct](CODE_OF_CONDUCT.md).
