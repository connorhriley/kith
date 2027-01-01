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
  <a href="https://glama.ai/mcp/servers/connorhriley/kith"><img src="https://glama.ai/mcp/servers/connorhriley/kith/badges/score.svg" alt="Glama score"></a>
</p>

<p align="center">
  <a href="#try-it-in-10-seconds">Try it (read-only)</a> · <a href="#kith-fleet">Kith Fleet</a> · <a href="#install">Install</a> · <a href="#why-not-just-git-worktrees">Why not just worktrees?</a> · <a href="#commands">Commands</a> · <a href="docs/architecture.md">Architecture</a>
</p>

**Run Claude Code, Cursor, Codex, Antigravity, and Gemini in parallel on the same codebase. Keep your own terminal, your own editor, and zero collisions.**

**Kith Fleet** shows every agent on your machine, grouped by repository, in the terminal (`kith fleet`) or a Mac window (`Cmd+Shift+K`). See which one is asking you something, read what it changed, answer it, or open its window. Run new tasks in their own worktrees and land them when they pass.

<p align="center">
  <img src="assets/brand/fleet-window.png" alt="The Kith Fleet window: a Codex session asks to run a command, next to the diff it made and a list of every other agent." width="100%">
</p>

## Try it in 10 seconds

Zero config changes. See every running coding agent on your machine or audit recent file collisions:

```sh
npx -y kith-coord fleet      # every running agent, live
npx -y kith-coord audit      # read-only collision & hotspot scan for this repo
```

## Kith Fleet

<p align="center">
  <img src="assets/brand/fleet-landing.png" alt="A finished task in Kith Fleet, with a warning that it will conflict with another agent's work, the file where that happens, and a comment on one line of its diff." width="100%">
</p>

You have six agents open, and one of them has been waiting on a yes for the last ten minutes. Fleet tells you which, shows you what it changed, and lets you answer without hunting for the tab.

- **It finds them for you:** Start `claude`, `codex`, `gemini`, `opencode` or `aider` the way you always do and it turns up in the list. With the hooks installed, Fleet also knows the moment one of them needs you.
- **Answer from one place:** When Claude Code asks a question, wants a plan approved or needs permission, one click or key settles it. Send it a message mid-task and it reads it at its next step, or wakes up if it was idle. Codex permission prompts, like the one pictured above, work too once you [approve Kith's hooks in Codex](docs/integrations.md#approving-the-codex-hooks). `Kith.app` notifies you when an agent is waiting. For other agents, Fleet copies your reply and opens the right `tmux` pane, terminal tab, editor or app.
- **Hand off the rest:** Describe a task, pick the folders it may touch and the test it has to pass, and carry on with your own work. Kith knows who is already in those folders, so it starts the task now or tells you what it is waiting for. Each one gets its own worktree, and nothing lands until you say so. From a terminal: `kith dispatch "<task>" --scope "src/auth/**" --verify "go test ./..."`.
- **See a conflict before it happens:** Kith tries the merges in the background, across every worktree an agent is working in, and tells you when two of them are heading for the same lines or when `main` has moved under one. For a finished task, one click merges the latest in and has the agent settle the conflict.
- **Review like you would a person:** In the Mac window, click a line number to comment on it, and your comments go to the agent together. When it's right, land it on your branch or open a pull request and watch its checks from Fleet.
- **Terminal or Mac window:** `kith fleet` works over SSH and on Linux. On a Mac, `Cmd+Shift+K` opens the window from anywhere. Fleet is a separate binary, so Kith stays small if you never use it.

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

`kith install` adds Kith's 6-tool MCP server to detected clients (Claude Code, Claude Desktop, Cursor, Antigravity, Codex), installs hooks for Claude Code, Codex, Cursor and Antigravity (Codex asks you to review them first), starts the local background daemon, and registers the macOS menu bar app (`Kith.app`).

Other installs:

- **Claude Code plugin:**
  ```text
  /plugin marketplace add connorhriley/kith
  /plugin install kith@kith
  ```
- **VS Code and Cursor (`kith-coord.kith`):**
  Install from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith), [Open VSX](https://open-vsx.org/extension/kith-coord/kith), or [Releases](https://github.com/connorhriley/kith/releases). The marketplaces can be a few versions behind. `kith-editor.vsix` on Releases always matches the release: download it and run `code --install-extension kith-editor.vsix` (or `cursor`). See [extensions/editor](extensions/editor/README.md).

## What Kith gives you

<p align="center">
  <img src="assets/brand/kith-demo.gif" alt="Kith live walkthrough: macOS menu bar, VS Code and Cursor Explorer lock badges, pre-edit block, and scoped commit" width="100%">
</p>

| When parallel agents... | Kith handles it automatically |
| --- | --- |
| Edit the same file at once | Blocks the second edit in ~7 ms with the holder's task context and a pivot hint. Switch between `Block`, `Warn`, and `Paused` from the menu bar (or `KITH_HOOKS=off` for one shell). |
| Run `git add .` or `git commit` together | Blocks destructive whole-repo Git commands during active peer sessions and commits only one agent's files with `kith commit`. |
| Work against stale `HEAD` after a peer commits | Sends a one-time hook notice naming the overlapping files so the agent re-reads before writing. |
| Fight over `npm install`, migrations, or port `3000` | Queues exclusive commands FIFO with `kith mutex` and leases free localhost ports via `kith_resource`. |
| Spin up isolated worktrees | Creates worktrees with root `.env*` files copied safely and merges them only after your `--verify` test command passes. |
| Hand off to the next session | Stores short repo-scoped handoff notes surfaced automatically by `kith brief` and the menu bar. |

## Why not just Git worktrees?

Worktrees separate directories while agents type, so two sessions won't clobber bytes on disk. They still leave the painful gaps you hit ten times a day:

| Problem | Plain `git worktree` | Kith (main or worktrees mode) |
| --- | --- | --- |
| Two agents rewrite the same file | Discovered at merge time as a conflict | Blocked in ~7 ms before the duplicate work happens |
| Knowing who is working on what | `git worktree list` + tab hunting | macOS menu bar, Explorer badges (`C1`, `X1`, `!`), `kith top` |
| Missing `.env` in fresh worktrees | Copied by hand every time | Copied safely on `kith worktree create` |
| Committing cleanly on a shared branch | Manual partial staging | Scoped `kith commit` per session |
| Merging untested agent branches | Manual checkout + test + merge | `kith integrate --verify "<cmd>"` tests in staging before moving `main` |
| Shared dev ports & package installs | Collide across worktrees | Queued with `kith mutex` and `kith_resource` |

Use **shared `main` mode** for fast edits in one checkout, or switch any repo to **isolated `worktrees` mode** with `kith mode worktrees`:

```sh
# Shared checkout: commit only your session's files while a peer edits elsewhere
kith commit -m "Add token rotation" src/auth/token.ts

# Isolated worktree: hydrates .env* and .worktreeinclude caches via reflinks,
# runs trusted .kith.toml setup hooks, then squash-merges and cleans up if tests pass
kith worktree create auth
kith integrate kith/auth --squash --cleanup --verify "go test ./..."

# Or dispatch parallel scoped agent runs directly through Kith Fleet
kith dispatch "Add webhook retry backoff" --scope "src/webhooks/**" --verify "go test ./..."
kith fleet
```

## Mac menu bar and editor

- **macOS app (`Kith.app`):** A native Swift menu bar app with live sessions, locked files, worktrees, enforcement mode (`Block` / `Warn` / `Paused`) and conflict notifications. `Cmd+Shift+K` opens the Fleet window.
- **VS Code and Cursor (`kith-coord.kith`):** Adds Explorer ownership badges (`C1`, `X1`, `U1`, `!` for conflicts) and an accessible Fleet sidebar to inspect active sessions, jump to locked files, run Audit/Doctor/GC, or release a stuck session.

## Commands

```sh
kith fleet [dir]                         # Every agent, live: reply, open, read the diff, land
kith dispatch "<prompt>" [flags]         # Queue scope-aware isolated worktree agent run
kith fleet land|logs|diff|jump <id>      # Review, jump, or squash-land a Fleet run
kith module list|install|remove          # Manage sidecar Kith modules (e.g. fleet)
kith / kith status / kith top            # Live active sessions, locks, and terminal watch view
kith brief / kith audit / kith events    # Session brief, collision/churn audit, and event log
kith commit -m "<msg>" [files...]        # Scoped commit for one session's files
kith mode [main|worktrees]               # Choose shared checkout or isolated worktrees
kith worktree list|create|remove|trust   # Worktrees, .worktreeinclude hydration, trusted hooks
kith integrate <branch> [--squash|--rebase|--cleanup|--dry-run|--verify cmd]
kith mutex <name> -- <cmd>               # Serialized FIFO command lock
kith run [--worktree] -- <cmd>           # Run any CLI agent inside a managed session
kith install / uninstall / doctor / gc   # Setup, full teardown, diagnostics, and cleanup
```

## Scope and architecture

- **Local only & tiny:** Single static Go binary (~12 MB) + one background daemon (`kithd`, ~5-30 MB RAM). State lives outside your repos at `~/.local/share/kith/state.db` so iCloud/Dropbox/Google Drive never corrupt SQLite WAL files.
- **Private:** Local Unix socket only (`kithd.sock`) with state in `~/.local/share/kith/state.db`. Zero telemetry, no account, and no repo or model data leaves your machine. The only outbound HTTP in `kith` is `kith module install` fetching SHA-256-verified release binaries from GitHub (skipped when given a local path). If you open a pull request from Fleet, it pushes that branch with your own `git` and `gh`, and your agents talk to their own providers as they always do.
- **Cooperating clients:** Hooks protect Claude Code, Cursor and Antigravity automatically, and Codex once you approve them there; Gemini and other MCP clients coordinate through 6 compact MCP tools (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`). For OS-level process sandboxing alongside Kith, see [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead) ([using with Kith](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md)).
- **Modular by design:** `kith-fleet` runs as an isolated sidecar module over `kithd.sock` with its own SQLite database (`~/.local/share/kith/modules/fleet.db`), leaving Kith Core lean and standalone. See [docs/roadmap.md](docs/roadmap.md).

## Building from source

Requires Go 1.27+ (and Xcode Command Line Tools on macOS for the menu bar app):

```sh
make build        # build bin/kith
make build-fleet  # build bin/kith-fleet sidecar module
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
