# CLI & Workflow Guide

Kith gives you two layers that work together:

1. **Kith Fleet (`kith fleet`, `kith dispatch`, `Cmd+Shift+K` on macOS):** Every running agent on your machine, grouped by repository. See which one is asking you something, read its diff, reply, open its window, and run tasks in their own worktrees.
2. **Kith Core (`kith` + `kithd`):** ~7 ms pre-edit collision guard, scoped shared-checkout commits, `.worktreeinclude` reflink worktrees, verified merges, FIFO command mutexes, localhost port leases, and durable handoffs.

## Kith Fleet

### Live view (`kith fleet`)

Run `kith fleet` from any directory (no prior `kith install` required):

```sh
kith fleet            # Live view
kith fleet ls         # Plain list
kith fleet ls --json  # Machine-readable snapshot
```

Keys:

| Key | Action |
| --- | --- |
| `j` / `k` or `Up` / `Down` | Select an agent or task. You can also click it |
| `Enter` | Open its `tmux` pane, terminal tab, editor window or app |
| `1`-`9` | Pick an answer when Claude Code asks a question |
| `a` / `A` / `d` | Allow once, always allow (saves the rule shown), or deny. `a` also approves a plan |
| `r` | Reply. Answers an open prompt in your own words, reaches a working Claude Code or Codex session at its next step, and wakes an idle Claude Code one. A finished task continues in the same worktree. For other agents Fleet copies the text and opens their window |
| `Tab` | Next agent that is waiting on you |
| `l` | Verify and land a finished task (squash, then remove its worktree). If it can't land, this says why |
| `u` | Have a task's agent settle its conflict with your branch. If the conflict is still on its way, this writes the agent a message about it, and you send it |
| `p` | Open a pull request for a finished task (press twice), or push its latest changes |
| `n` | New task |
| `x` | Stop a running task, discard a finished one (press twice), or release a session's file locks |
| `Space` / `PgUp` / `PgDn`, `f` | Scroll the details, full screen. The mouse wheel scrolls too |
| `?` | Every key |
| `q` | Quit |

Fleet uses the mouse, so to select text hold `Fn` in Terminal, `Option` in iTerm2 or `Shift` in most others.

For a finished task, the details start with where it stands: its check, whether it will land, the files it changed and its answer. The diff comes next, then how it got there.

On macOS, press **`Cmd+Shift+K`** anywhere (or choose **Open Fleet** in `Kith.app`) for the same view in a window.

In the window, `Cmd+1` to `Cmd+9` pick an answer, `Cmd+Return` allows or approves, and `Cmd+J` goes to the next agent waiting on you. `Kith.app` also sends a notification when an agent has been waiting for a few seconds or finishes a longer piece of work. It stays quiet while you are in Fleet or in the app that agent runs in.

Prompts stay open in Claude Code as well, so you can answer in either place. Codex can't do that, so Fleet takes its permission prompts only while you are looking at another app, and hands them back when you go to Codex ([details](integrations.md#approving-the-codex-hooks)). Scripted runs (`claude -p`) are left alone. Sessions that were open before `kith install` may need a restart to pick up the new hooks.

### Scope-aware parallel dispatch (`kith dispatch`)

Dispatch isolated agent runs into hydrated worktrees with explicit file/glob scopes:

```sh
kith dispatch "Add webhook retry backoff" \
  --scope "src/webhooks/**" \
  --verify "go test ./..." \
  --runner claude

# Non-overlapping scopes run in parallel automatically;
# overlapping scopes queue FIFO and start as soon as the conflicting run finishes.
kith dispatch "Add billing CSV export" \
  --scope "src/billing/**" \
  --verify "go test ./..." \
  --runner codex
```

Or press `n` in `kith fleet`, or `Cmd+N` in the Mac window, and fill in a form instead. Fleet offers the folders that change most, shows who is already working in them, and suggests the test commands it finds in the repository. Before you start, it says whether the task begins now or what it waits for.

In the terminal form, `Tab` and the arrows move around, `Space` chooses, `Ctrl+J` adds a line to your request and `Enter` starts the task. You can also click, and paste several lines at once. `Esc` goes back and keeps what you wrote. To run a shell command instead of an agent, use `kith dispatch --cmd`.

Flags:

- `--runner <claude|codex|gemini|cmd>` (defaults to the one you last used in this repo, then the first one installed)
- `--cmd "<shell command>"` (custom command when using `--runner cmd`)
- `--scope "<pat1,pat2>"` (repeatable or comma-separated glob scopes)
- `--verify "<cmd>"` (verification command run before marking `ready_to_merge`; the agent is told about it, and Claude may run this exact command itself unless it contains `*`, `,` or brackets. If it fails, your next reply takes the output along)
- `--auto-merge` (optional; by default completed runs hold at **Ready to merge** for diff review)

Inspect or finish runs from the CLI at any time:

```sh
kith fleet diff <run-id>
kith fleet logs <run-id>
kith fleet land <run-id>              # squash-merges and cleans up worktree + branch
kith fleet jump <session-or-run-id>
kith fleet cancel <run-id>
```

### What a task starts from

A task starts from the last commit on the branch you have checked out. Files you haven't committed stay where they are and the task doesn't see them, so Fleet tells you how many there are. Commit first if the task needs them.

### When a task gets stuck

A task that fails says why and stays in the list. **Try again** (`t` in the terminal, or `kith fleet retry <run-id>`) starts it once more in the same worktree. An agent that had already begun carries on from there, and one that never got going is given the whole task again.

If Claude Code or Codex is signed out, the form says so before you start, and **Sign in** opens the agent's own sign-in in Terminal. The `claude` command has its own sign-in, separate from the Claude app.

### Before you land

Fleet shows whether a finished task lands cleanly on the branch you have checked out. It warns you when that branch has moved on and now conflicts, when changes you haven't committed are in the way, or when an agent in another worktree is changing the same lines. This needs Git 2.38 or newer, and leaves your checkouts and repository alone. New files over 1 MB are not looked at until they are committed.

| Mac window | `kith fleet` | Command | What it does |
|---|---|---|---|
| **Have … fix it** | `u` | `kith fleet update <run-id>` | Merges your branch into the task's worktree and has its agent resolve the conflicts |
| **Open PR** | `p`, twice | `kith fleet pr <run-id>` | Pushes the task's branch and opens a pull request with your task as the description |
| **Land** | `l` | `kith fleet land <run-id>` | Runs the check again, then squashes it onto your branch as one commit. The task's title is the commit's, with the whole request under it if the title was shortened |

A pull request needs a remote and a signed-in [GitHub CLI](https://cli.github.com). While it is open, merge it there. Fleet follows its checks and clears the task away once it is merged.

In the Mac window, the bar above the diff says where the work stands, with the next step beside it. Every changed file is listed underneath, and the ones that will conflict are marked. Click a file to go to its diff.

Click a line number in the diff to comment on that line. Your comments are sent together with your next message.

You take these steps yourself: Kith refuses them when they come from inside a coding agent, a script without a terminal, cron or CI.

## Shared checkout (`main` mode) vs. isolated worktrees (`worktrees` mode)

Check or switch a repository's default workflow mode:

```sh
kith mode             # Show current workflow mode
kith mode main        # Agents edit the shared checkout with ~7 ms file locks
kith mode worktrees   # Agents default to isolated Git worktrees
```

### Shared checkout workflow

1. Hooks automatically claim files on `Edit`/`Write`/`MultiEdit`/`NotebookEdit` and block conflicting sibling edits in ~7 ms (including the holder's task context and a pivot hint).
2. Destructive whole-repo Git commands (`git add .`, `git commit`, `git reset --hard`, `git checkout`, `git stash`) are blocked while peer sessions are active.
3. Commit only your session's files cleanly with `kith commit`:

```sh
kith commit -m "Add token rotation" src/auth/token.ts
```

`kith commit` stages into a temporary `GIT_INDEX_FILE`, writes the commit via `git commit-tree`, advances the branch with compare-and-swap `git update-ref`, and resyncs only those paths in the primary index without touching peer edits.

### Isolated worktree workflow

```sh
# Create an isolated worktree (hydrates .env*, .worktreeinclude caches via reflinks,
# and runs trusted .kith.toml setup hooks)
kith worktree create auth

# Inspect worktrees
kith worktree list

# Trust or untrust repo-defined .kith.toml [worktree] setup/teardown hooks
kith worktree trust
kith worktree untrust

# Verify and merge into the primary branch
kith integrate kith/auth --verify "go test ./..."
kith integrate kith/auth --squash --cleanup --verify "go test ./..."
kith integrate kith/auth --rebase --cleanup -m "Add auth flow"
kith integrate kith/auth --dry-run

# Remove a worktree manually
kith worktree remove <path>      # refuses if uncommitted or ignored files would be lost; --force overrides
```

#### `.worktreeinclude` and `.kith.toml`

Add a `.worktreeinclude` file at the repo root listing gitignored build/dependency caches to copy-on-write reflink into fresh worktrees instantly (`cp -cR` on macOS APFS, `cp --reflink=auto` on Linux):

```text
node_modules
.venv
.next/cache
```

Optional `.kith.toml` hooks execute **only** after explicit SHA-256 approval via `kith worktree trust`:

```toml
[worktree]
setup = "npm install --prefer-offline"
teardown = "rm -rf .tmp-cache"
verify = "go test ./..."
```

## Claims, handoffs, mutexes, and managed runs

```sh
# Manual status and briefs
kith [dir]
kith status [dir] [--watch] [--json]
kith top [dir]                        # Push-driven terminal watch view
kith brief [dir] [--quiet] [--json]   # Agent-friendly summary of active work & handoffs

# Explicit claims (paths, globs, directories, file:<literal>, symbol:<file>#<name>)
kith claim "src/auth/**" --reason "Refactor JWT middleware"
kith claim --release "src/auth/**"

# Handoff notes between sessions
kith handoff write --kind progress "Finished JWT validation; refresh endpoint remaining" src/auth/jwt.go
kith handoff list

# Serialized FIFO command mutex (prevents colliding npm install / migrations / builds)
kith mutex npm-install -- npm install
# After 5 minutes, let the next agent in when the lease runs out (the command keeps running)
kith mutex --max-hold 300 test-suite -- npm test

# Run any headless CLI agent inside a managed Kith session (honors --worktree even in main mode)
kith run --worktree --title "Fix webhook retries" -- codex exec "Fix webhook retries"

# Audit collisions, cross-branch overlap, and churn hotspots (read-only)
kith audit [dir] [--days 14] [--json]

# Tail durable coordination events
kith events [dir] [--since 0] [--limit 50] [--json]

# Manage sessions, modules, diagnostics, and garbage collection
kith session clear [session-id]
kith module list|install|remove
kith doctor [dir]                # starts kithd if it isn't running
kith gc [dir] [--dry-run]
```

## MCP tools (6-tool compact surface)

MCP clients (`claude`, `codex`, `cursor`, `antigravity`, Claude Desktop) talk to `kith mcp`:

1. `kith_brief`: Active sessions, claims, tasks, and open handoffs for `repo`.
2. `kith_work`: Register session, declare task title/intent, lock explicit `scopeGlobs`, optionally create an isolated worktree (`isolateWorktree: true`).
3. `kith_claim`: Acquire or release file, glob, `file:<literal>`, or `symbol:<file>#<name>` locks.
4. `kith_handoff`: Record `progress`, `blocked`, `done`, or `abandoned` handoff notes (with optional `releaseTask: true`).
5. `kith_finish`: Finish or abandon a session, optionally running a scoped `commitMessage` commit and releasing all claims.
6. `kith_resource`: Acquire, release, or list FIFO command mutexes and collision-free localhost TCP ports.

See [docs/protocol.md](protocol.md) for full request/response schemas and [docs/path-and-scope-rules.md](path-and-scope-rules.md) for claim grammar.
