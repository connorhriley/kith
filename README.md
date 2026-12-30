<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/readme-header-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="assets/brand/readme-header-light.png">
    <img src="assets/brand/readme-header-dark.png" alt="Kith: Stop parallel coding agents from overwriting each other's work." width="82%">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/connorhriley/kith/releases"><img src="https://img.shields.io/github/v/release/connorhriley/kith" alt="GitHub release"></a>
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/v/kith-coord" alt="npm version"></a>
  <a href="https://github.com/connorhriley/kith/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/connorhriley/kith/ci.yml?label=CI" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-MIT-22C55E" alt="MIT licence"></a>
  <a href="https://registry.modelcontextprotocol.io/v0.1/servers/io.github.connorhriley%2Fkith/versions/latest"><img src="https://img.shields.io/badge/MCP%20Registry-io.github.connorhriley%2Fkith-6b4fbb" alt="MCP Registry"></a>
  <a href="https://glama.ai/mcp/servers/connorhriley/kith"><img src="https://glama.ai/mcp/servers/connorhriley/kith/badges/score.svg" alt="connorhriley/kith MCP server"></a>
</p>

<p align="center">
  <a href="#install">Install</a> · <a href="#what-kith-prevents">What it prevents</a> · <a href="#worktrees">Worktrees</a> · <a href="#menu-bar-and-editor">macOS &amp; Editor</a> · <a href="#architecture">Architecture</a> · <a href="docs/usage.md">CLI &amp; API</a>
</p>

If you run two or three coding agents in the same repo, you already know what happens. Two sessions edit the same file and whoever writes last clobbers the other. One agent commits with `git add .` and sweeps someone else's half-finished work into its diff. Another keeps editing against an old `HEAD` after a peer pushed a commit, or two sessions trip over `npm install` and port `3000` at once.

<p align="center">
  <img src="https://connorhriley.com/kith-demo/kith-short.gif" alt="Two agents try to edit src/auth.js. Kith refuses the second edit before anything is written and names the session that holds the file." width="92%">
</p>
<p align="center"><sub>Real Kith 0.5.1 hook output from a throwaway test repo, slowed down so you can read it. Edits are scripted through <code>kith hook pre</code>.</sub></p>

Kith runs locally in the background so you can run Claude Code, Cursor, Codex, Antigravity, Gemini, or any MCP client in parallel on the same codebase. Overlapping edits get blocked in ~3 ms before a write lands, commits stay scoped to one session's files, sessions get a one-time heads-up if `HEAD` changes under them, ports and installs queue cleanly, worktree merges are tested before updating `main`, and handoff notes carry over between runs.

Everything runs on your machine.

## Install

Requires Git 2.38+ on macOS, Linux, or WSL.

Check whether your repo actually has cross-branch file overlaps first (read-only, no hooks or daemon added to your clients):

```sh
npx -y kith-coord audit
```

If it does, install Kith:

```sh
# Homebrew (macOS / Linux)
brew install connorhriley/tap/kith

# Or curl (macOS / Linux, SHA-256 verified)
curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh | bash
```

Connect your installed agents, hooks, and menu bar:

```sh
kith install
kith doctor
```

`kith install` adds `kith mcp` to detected clients (Claude Code, Claude Desktop, Cursor, Antigravity, Codex), sets up pre/post/stop hooks for Claude Code and Cursor, starts `kithd`, and installs the macOS menu bar app (`Kith.app`).

Other installs:

- **Claude Code plugin:**
  ```text
  /plugin marketplace add connorhriley/kith
  /plugin install kith@kith
  ```
- **VS Code and Cursor (`kith-coord.kith`):**
  Download the current `kith-editor.vsix` from [Releases](https://github.com/connorhriley/kith/releases) (VS Code Marketplace and Open VSX can trail by a patch). See [extensions/editor](extensions/editor/README.md).

## Example

```sh
# Session A edits src/auth.ts (hooks lock it automatically, or claim it explicitly)
kith claim --agent auth -- src/auth.ts

# Session B tries to edit src/auth.ts and gets refused before writing
kith claim --agent billing -- src/auth.ts
# refused: src/auth.ts is locked by auth

# Commit only Session A's files even while Session B has dirty changes in the repo
kith commit -m "Add token refresh" src/auth.ts

# Or isolate in a worktree (with .env copied) and merge only if tests pass
kith worktree create auth
kith integrate kith/auth --verify "go test ./..."
```

## What Kith prevents

When agents work on separate files, Kith stays silent. It only steps in when two sessions are about to collide.

| Failure | How Kith handles it |
| --- | --- |
| Two agents edit the same file | Pre-tool hooks check `kithd` over a local Unix socket (~3 ms) and refuse overlapping edits. Switch between `Block`, `Warn`, and `Paused` in the menu bar, or set `KITH_HOOKS=off` for one shell. |
| One agent commits another agent's changes | `kith commit` stages only the caller's claimed or touched files using a temporary `GIT_INDEX_FILE` and CAS `update-ref`, leaving other dirty files intact. |
| An agent edits stale files after a peer commits | Hooks track each session's `lastSeenHead` and inject a one-time warning when `HEAD` changes overlapping paths. |
| Dev servers or installs fight over shared state | `kith mutex` queues commands FIFO with renewable leases and process-group cleanup; `kith_resource` hands out free IPv4/IPv6 localhost ports. |
| Fresh worktrees fail to boot without `.env` | `kith worktree create` (and MCP `isolateWorktree: true`) stores worktrees under `~/.local/share/kith/worktrees/` and safely copies root `.env*` files (`O_NOFOLLOW`, `O_EXCL`, `<= 256 KB`; opt out with `KITH_COPY_ENV=0`). |
| A broken branch lands on `main` | `kith integrate --verify "<cmd>"` merges in a detached staging worktree, protects overlapping dirty files on the target branch, runs your check, and advances the ref via CAS only if it passes. |
| The next session starts cold | Scoped handoff notes (`kith handoff`, `kith_handoff`, or the menu bar) stay attached to the repo and appear in `kith brief`. |
| Cloud sync corrupts repo-local databases | State lives outside your repos in `~/.local/share/kith/state.db` behind one SQLite WAL writer, out of iCloud, Google Drive, Dropbox, and OneDrive folders. |

## Worktrees

Git worktrees give each agent a separate directory and branch, which avoids shared-checkout overwrites while editing. They still leave gaps: you don't learn two branches rewrote the same file until merge time, `.env` files have to be copied by hand, agents edit against an old `main` without knowing it moved, ports and installs collide, merges aren't checked before updating `main`, and handoffs aren't carried between sessions.

Kith supports **`main` mode** (shared checkout with file locks and scoped `kith commit`) and **`worktrees` mode** (isolated worktrees with `.env` carryover and verified staging merges).

| | Plain Git worktrees | Kith |
| --- | --- | --- |
| Overlapping edits | Found at merge time | Refused in ~3 ms before the second write |
| Shared-checkout commits | Manual staging | Scoped `kith commit` per session |
| Local `.env` files | Copied by hand | Copied safely on Kith-created worktrees |
| `HEAD` drift | Fails silently | One-time hook notice on overlapping files |
| Ports and `npm install` | Unmanaged | `kith mutex` and `kith_resource` |
| Pre-merge check | Manual | Detached staging merge with `--verify` and CAS ref update |
| Overview across repos | `git worktree list` | macOS menu bar, Explorer badges, `kith top`, `kith audit` |

## Menu bar and editor

When five agents are active across a few repos, half the friction is just knowing who holds which files.

- **macOS menu bar (`Kith.app`):** Native Swift menu subscribed to `kithd.sock` (`0%` idle CPU). Lists active sessions and locked files across repos, opens files in your editor, lets you unlock a file or clear a session, switches enforcement (`Block` / `Warn` / `Paused`), manages worktrees and handoffs, and sends native macOS notifications when a conflict is blocked.
- **VS Code and Cursor (`kith-coord.kith`):** Adds a session sidebar and puts agent lock badges (`C1`, `X1`, `U1`, `!`) directly on files in Explorer so you can see who owns a file before editing it.

## Architecture

Kith is a single static Go binary (~8 MB) paired with one local background daemon (`kithd`, ~3-10 MB RAM). Hooks, MCP clients, the CLI, the macOS menu bar, and the editor extension all talk JSON-RPC over `~/.local/share/kith/kithd.sock`. Active sessions, locks, mutexes, and port leases stay in memory behind one SQLite WAL writer (`~/.local/share/kith/state.db`), so parallel builders never contend on database file locks.

The MCP server exposes 6 tools (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`) to keep context overhead small. Opt-in modules like `kith-fleet` (0.6.0) attach to the same socket as separate binaries so the core stays lean. See [docs/roadmap.md](docs/roadmap.md).

### Scope and limits

- **Cooperating clients:** Locks apply to agents wired through Kith hooks or MCP. Claude Code and Cursor have native edit-blocking hooks; Codex CLI and other MCP clients coordinate through the 6 MCP tools. For OS-level process guardrails alongside Kith, see [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead) ([using with Kith](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md)).
- **Local only:** Kith runs entirely locally and never proxies model calls or uploads repo data.
- **Merge checks:** Without `--verify`, `kith integrate` still verifies a clean merge and refuses to clobber overlapping dirty files on the target branch, leaving the target ref unchanged on error.

## Commands

- `kith` / `kith status` / `kith top`: active sessions, locks, and live terminal view
- `kith brief` / `kith audit` / `kith events`: session briefing, collision/churn audit, and event log
- `kith mode [main|worktrees]`: switch between shared checkout and isolated worktrees
- `kith worktree create|list|remove` and `kith integrate [--verify "<cmd>"]`: worktrees and staging merges
- `kith commit -m "<msg>" [files...]`: commit only one session's files
- `kith mutex <name> -- <cmd>` and `kith run [--worktree] -- <cmd>`: serialized commands and managed runner
- `kith install` / `kith uninstall` / `kith doctor` / `kith gc`: setup, checks, and cleanup

## Building from source

Requires Go 1.24+ (and Xcode Command Line Tools on macOS for the menu bar app):

```sh
make build        # build bin/kith
make test         # go vet ./... and go test -race ./...
make menubar      # build universal bin/kith-menubar and run Swift tests (macOS)
make editor       # test editor extension and package artifacts/kith-editor.vsix
make cross        # build static darwin/{arm64,amd64} and linux/{amd64,arm64} binaries
```

## Docs

- [Architecture](docs/architecture.md): Go daemon, socket protocol, SQLite state, and Git plumbing
- [Install](docs/install.md): Homebrew, `install.sh`, npm launcher, Claude plugin, and editor setup
- [CLI & workflow guide](docs/usage.md): workflows and command reference
- [Reliability](docs/reliability.md): guarantees, limits, and recovery
- [Roadmap](docs/roadmap.md): 0.6.0 modules, Kith Fleet, and what comes next
- [Changelog](CHANGELOG.md): release notes

[MIT licensed](LICENSE). [Code of Conduct](CODE_OF_CONDUCT.md).
