<p align="center">
  <img src="assets/brand/readme-header.png" alt="Kith: Parallel agents. Shared direction. Local coordination for coding agents at scale." width="100%">
</p>

<p align="center">
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/v/kith-coord" alt="npm version"></a>
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/dm/kith-coord" alt="npm downloads"></a>
  <a href="https://github.com/connorhriley/kith/actions/workflows/ci.yml"><img src="https://github.com/connorhriley/kith/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/connorhriley/kith/actions/workflows/windows.yml"><img src="https://github.com/connorhriley/kith/actions/workflows/windows.yml/badge.svg" alt="Windows validation"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-MIT-22C55E" alt="MIT licence"></a>
  <a href="https://registry.modelcontextprotocol.io/v0.1/servers/io.github.connorhriley%2Fkith/versions/latest"><img src="https://img.shields.io/badge/MCP%20Registry-io.github.connorhriley%2Fkith-6b4fbb" alt="MCP Registry"></a>
  <a href="https://glama.ai/mcp/servers/connorhriley/kith"><img src="https://glama.ai/mcp/servers/connorhriley/kith/badges/score.svg" alt="connorhriley/kith MCP server"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> · <a href="#what-kith-handles-automatically">What it handles</a> · <a href="#editor-sidebar-and-macos-menu-bar">Editor &amp; macOS</a> · <a href="#why-not-just-git-worktrees">Why not worktrees</a> · <a href="#how-kith-compares">Compare</a> · <a href="docs/install.md">Install</a> · <a href="docs/usage.md">CLI &amp; API</a>
</p>

Running multiple coding agents on one repository breaks down fast. Sessions edit the same files in parallel, miss `.env` setup in fresh worktrees, fight over dev-server ports and package installs, lose track of upstream edits after `HEAD` moves, or merge work that never passed tests.

**Kith** is the local coordination layer for running coding agents at scale across Claude Code, Cursor, Codex, and any MCP client. It gives parallel sessions exclusive file ownership, automatic worktree adoption or isolation, port and command locks, verified staging merges, read-only repo audits, and live status in VS Code, Cursor, and the macOS menu bar. Everything runs in local SQLite on your machine: no account, no coordination server, no model proxy, and no new workflow commands to memorize.

**Status: pre-1.0 beta.** The CLI and MCP tool surface may change between minor versions; [CHANGELOG.md](CHANGELOG.md) records every change.

## Quick start

Requires **Git 2.38+** and **Node.js 22.13+ on 22.x, or Node.js 24+**.

### 1. Audit any repository first (zero install)

Inspect recent branch overlap, hot-file churn, and recorded collision history in any Git repository without installing hooks or writing `.coord` state:

```sh
npx kith-coord audit
```

### 2. Install Kith globally (CLI, auto hooks, MCP, macOS menu bar)

```sh
# Homebrew (macOS / Linux)
brew install connorhriley/tap/kith

# Or npm
npm i -g kith-coord

# Configure detected MCP clients, hooks, and macOS menu bar
kith install
kith doctor
```

`kith install` pins a local runtime outside the npx cache, registers Kith (`kith mcp --compact`) for each detected MCP client, installs silent-solo `--auto` hooks for Claude Code and Cursor, and loads the folded-K macOS menu bar (`dev.kith.radar`). If no supported MCP client is detected yet, `kith install` skips client setup and `kith doctor` exits with status 1; configure a client and rerun both commands.

### 3. Client-specific installs

- **Claude Code only (plugin, no global npm install):**
  ```text
  /plugin marketplace add connorhriley/kith
  /plugin install kith@kith
  ```
- **VS Code and Cursor (extension with bundled MCP server and live sidebar):**
  Search `kith-coord.kith` in Extensions, or see [extensions/editor](extensions/editor/README.md).

## See it in action

![auth claims src/auth.mjs, billing is refused that file, auth lands a verified merge, and git log shows the commits](docs/demo/demo.gif)

`auth` claims `src/auth.mjs` in a worktree. `billing` is refused the same file before it edits. `auth` integrates only after `node --check` passes in a staging worktree, and `git log` shows the result. Re-render from [docs/demo](docs/demo/README.md).

<details>
<summary>CLI claim and scoped commit walkthrough (recorded from the real CLI)</summary>

![auth claims src/auth.mjs, billing is refused, auth commits, and kith status lists the claim](assets/demo/claims.gif)

`auth` (Claude Code) claims `src/auth.mjs`. `billing` (Cursor) attempts to claim the same path and is refused. `auth` edits the file and `kith commit` records only that session's claimed path through a temporary Git index. `kith status` lists both sessions and the active claim. Reproduce from a built checkout with `pnpm build && vhs assets/demo/claims.tape` (using [`claim.jq`](assets/demo/claim.jq)).

</details>

## What Kith handles automatically

Kith stays out of your way until concurrent work actually collides, so you do not have to babysit agent sessions by hand.

| Problem at scale | What Kith does |
| --- | --- |
| Overlapping file edits across sessions | Silent-solo `--auto` hooks stay at **Watching only** for one agent. When another writer overlaps, Kith joins automatically and refuses conflicting exclusive claims before edits land. |
| Worktree sprawl and duplicate checkouts | Adopts linked worktrees already created by Claude Code (`--worktree`), Claude Squad, CCManager, Orca, or Orchestrator.inc instead of creating a second one, and never deletes a worktree it did not create. |
| Broken local setup in fresh worktrees | Carries over untracked/gitignored root `.env`, `.env.local`, `.env.development`, and `.env.development.local` files when Kith creates a worktree (`KITH_COPY_ENV=0` opts out). |
| Agents editing stale files after merges | When `HEAD` advances and commits touch paths overlapping an active agent's claims or recent edits, hooks append a one-time notice telling the agent to re-read before editing. |
| Dev-server port clashes and racing installs | `kith dev` and `kith port` allocate non-overlapping local ports. `kith mutex` serializes package installs, builds, and database migrations under named locks. |
| Dirty shared-checkout commits | `kith commit` stages and commits only the calling session's paths through a temporary Git index, preventing `git add -A` from sweeping up another agent's work. |
| Unverified merges reaching your branch | Finishing a worktree runs your project's check inside a staging worktree. If the check fails or dirties the staging tree, the target branch stays untouched and the source worktree remains for repair. |
| Lost context between sessions | Scoped handoff notes survive session boundaries and surface to whichever agent works that scope next (`kith brief`). |
| Cloud-synced repo corruption (Google Drive, iCloud, Dropbox, OneDrive) | Brand-new repositories inside cloud-synced folders automatically store SQLite state outside sync under `~/.local/share/kith/repos/`. `kith repair` safely recovers skewed WAL or sync-conflict sidecars. |

## Editor sidebar and macOS menu bar

Running multiple agents should not mean grepping terminal tabs to see who is stuck.

- **VS Code and Cursor Webview sidebar (`kith-coord.kith`):** Surfaces conflicts first, then active and watching sessions ordered by live state (**Blocked**, **Ready for review**, **Working**, **Idle**) with clickable file claims, merge-train status, held resources, and open tasks. Includes Explorer file ownership badges (`C1`, `X1`, `U1`, plus `!` on conflicts) and inline actions for **Audit**, **Doctor**, **Repair**, confirmed **GC**, and per-agent **Release Session**.
- **Native macOS menu bar (`kith-menubar`):** Installed automatically by `kith install` on macOS (Apple Silicon and Intel). Displays live session counts and attention badges from the folded-K menu bar icon, with quick workspace switching, queued tasks, checkouts, and one-click terminal actions. Linux and Windows use `kith watch`.

Both views are local status and maintenance surfaces, not agent launchers or chat wrappers.

## How it works

Each agent session has an ID and claims the paths or globs it will modify. Kith persists claims, locks, handoffs, and an append-only event log in local SQLite (`.coord/state.db`, or under `~/.local/share/kith/repos/` when isolated from cloud sync). An exclusive claim overlapping a live claim is refused immediately, with no lock taken.

In the default `worktrees` mode, `--worktree` (MCP `isolateWorktree: true`) isolates tasks in separate Git worktrees. `kith mode main` keeps all agents in one shared checkout while still enforcing claims and scoped commits.

```mermaid
sequenceDiagram
  participant A as Agent A
  participant K as Kith
  participant B as Agent B
  A->>K: claim src/auth.mjs
  K-->>A: exclusive claim, optional worktree
  B->>K: claim src/auth.mjs
  K-->>B: refused, overlap
  A->>K: kith commit, then verify
  K-->>A: integrate, or leave the target unchanged
```

Everything stays on your machine. CLI and MCP clients share the same SQLite state with no background daemon server to manage, no account required, and no model API calls.

## Why not just git worktrees?

A Git worktree gives each agent a directory and a branch. It does not track who owns which paths, so parallel sessions still edit the same files on separate branches and only collide at merge time. It does not copy local `.env` files, warn agents when `HEAD` moves under their edits, reserve dev ports, serialize installs, gate merges behind your test suite, or leave handoff notes for the next session.

Kith uses worktrees when you want separate directories, and adds the ownership, locks, visibility, and verified integration on top.

| | Git worktrees | Kith |
| --- | --- | --- |
| Separate working files | One directory and branch per checkout | Adopted or isolated worktree per task, plus `kith mode main` for one shared checkout |
| Overlapping edits | Discovered at merge time | Exclusive claim refused before the second agent edits |
| Local `.env` setup | Manual copy per worktree | Carried over automatically on Kith-created worktrees |
| Upstream `HEAD` drift | Agent edits stale files silently | One-time hook notice when `HEAD` modifies overlapping paths |
| Dev-server ports | Not handled | `kith dev` and `kith port` reserve non-overlapping ports |
| Shared installs and databases | Not handled | `kith mutex` serializes named commands |
| Check before integration | Manual | Your check runs in a staging worktree; failure leaves target unchanged |
| Live visibility | `git worktree list` | Editor sidebar, Explorer badges, macOS menu bar, `kith status`, `kith brief`, `kith audit` |
| Next session context | Nothing carried across | Scoped handoff notes for whoever touches that path next |
| Hosted service | None | None |

## How Kith compares

Most multi-agent tools separate agents into worktrees, containers, or VMs. Isolation stops two agents typing into the same directory, but it does not coordinate shared files across branches, shared local ports and installs, or verified merges. Kith is the local coordination layer underneath whichever agents and launchers you already run.

| If you use... | It gives you | Kith adds |
| --- | --- | --- |
| [Claude Code `--worktree`](https://code.claude.com/docs/en/worktrees) | A worktree per session under `.claude/worktrees/<name>`, and messages between sessions | Adopts that checkout instead of creating a second worktree. Shares file claims across Claude Code, Codex, Cursor, and other MCP clients; adds port/command locks and checked integration |
| [Orca](https://github.com/stablyai/orca), [Orchestrator.inc](https://github.com/OrchestratorInc/agent-orchestrator), [Claude Squad](https://github.com/smtg-ai/claude-squad), [CCManager](https://github.com/kbwo/ccmanager) | An app or TUI that launches agents in separate worktrees | Adopts each linked worktree and enforces file ownership *across* them, refusing overlapping claims before a second cooperating agent edits |
| [container-use](https://github.com/dagger/container-use) | A container and branch per agent | Claims, locks, and checked integration without container overhead. `container-use` isolates more strongly; Kith coordinates cooperating agents |
| [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead), [using with Kith](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md) | Hooks blocking cross-session kills, port clashes, `git add -A` sweeps, and RAM overload | Exclusive file claims, per-agent `kith commit`, and checked staging integration. Bulkhead covers process/machine safety that Kith does not; they work side by side |
| [MCP Agent Mail](https://github.com/Dicklesworthstone/mcp_agent_mail_rust) | Agent identities, inboxes, and advisory reservations via a local server | Enforced claims through hooks, worktree adoption/isolation, and checked integration with no server to leave running. Agent Mail handles messaging; Kith does not |

### Boundaries (what Kith is not)

- **Not an agent launcher or model proxy:** Kith does not spawn agents, choose models, or wrap LLM API calls.
- **Not a process sandbox:** Claims bind clients that call Kith or whose auto hooks have joined. Native edit-blocking hooks run in Claude Code and Cursor; Codex CLI and other MCP clients coordinate through the MCP tool surface.
- **Explicit locks for shared commands:** Port and command locks apply through `kith dev`, `kith port`, `kith mutex`, or the optional package-manager shims rather than intercepting every arbitrary shell command.
- **Honest integration gates:** With no verification command supplied, worktree integration still requires a clean Git merge and leaves the target branch unchanged on conflict.

The full boundary specification is in the [reliability contract](docs/reliability.md). Scope matching follows a [documented grammar](docs/path-and-scope-rules.md). Contract-change reports and exact-name reuse hints are advisory.

## Install notes and day-to-day commands

- **Directory MCP discovery:** Scanners read the committed [`.mcp.json`](.mcp.json) (`npx -y kith-coord mcp` over stdio), which does not pin a checkout or install hooks.
- **Plugin + global install together:** Safe to combine. The Claude Code plugin hooks exit immediately when `kith install` has already registered the matching hook, and `kith doctor` treats that cleanly. See [Install](docs/install.md#which-to-use).
- **Daily commands:** `kith`, `kith status`, `kith brief`, `kith audit`, `kith events`, `kith run`, `kith gc`, `kith doctor`, `kith repair` (with `--dry-run` or `--force`), or `kith help --all`. Set `KITH_HOOKS=off` to bypass hooks for the current process.
- **Workflow guide:** See [Workflows](docs/usage.md#how-a-task-moves-through-kith), [Adopt a worktree](docs/usage.md#adopt-a-worktree-that-already-exists), and [Install](docs/install.md).

## Project status

The test suite exercises process contention, session ownership, command cancellation and disconnects, generated hooks, MCP workflows, worktree integration, repair paths, the native macOS helper, and the editor extension across Ubuntu, macOS, and Windows. The CI badge reflects the latest hosted run.

- [Reliability contract](docs/reliability.md): behaviour, boundaries, and recovery
- [Architecture](docs/architecture.md): storage, adapters, and Git integration
- [Roadmap](docs/roadmap.md): priorities and completion gates
- [Changelog](CHANGELOG.md): behaviour changes and migration notes
- [Client validation](docs/client-validation.md): version-specific native evidence

## Contributing

The most useful contributions reproduce a concrete failure or improve a real multi-agent workflow. Include a disposable fixture, expected behaviour, and a way to verify the change. Start with [CONTRIBUTING.md](CONTRIBUTING.md).

For bugs, use the [bug report form](https://github.com/connorhriley/kith/issues/new?template=bug_report.yml). For a proposed workflow, use the [feature request form](https://github.com/connorhriley/kith/issues/new?template=feature_request.yml). Keep tokens, source snapshots, and `.coord` state out of public diagnostics; use [SECURITY.md](SECURITY.md) for sensitive reports.

[MIT licensed](LICENSE). Participation follows the [community expectations](CODE_OF_CONDUCT.md).
