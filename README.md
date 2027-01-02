<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/lockup-dark.png">
    <img src="assets/brand/lockup.png" alt="Kith" width="190">
  </picture>
</h1>

<p align="center"><strong>See every coding agent on your machine, answer the one that's waiting,<br>and keep them all off each other's files.</strong></p>

<p align="center">
  <a href="https://github.com/connorhriley/kith/releases"><img src="https://img.shields.io/github/v/release/connorhriley/kith?color=178a4a" alt="Latest release"></a>
  <a href="https://www.npmjs.com/package/kith-coord"><img src="https://img.shields.io/npm/v/kith-coord?color=178a4a" alt="npm version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licence-MIT-178a4a" alt="MIT licence"></a>
</p>

<p align="center">
  <a href="https://connorhriley.github.io/kith/">Website</a> · <a href="#install">Install</a> · <a href="#what-works-with-each-agent">Your agents</a> · <a href="docs/usage.md">Guide</a> · <a href="https://github.com/connorhriley/kith/discussions">Discussions</a>
</p>

<a href="https://connorhriley.github.io/kith/kith-060-fleet-16x9.mp4"><img src="assets/brand/fleet-window.png" alt="The Kith Fleet window: a Codex session asks to run a command, next to the changes it made and a list of every other agent." width="100%"></a>

<p align="center"><sub><a href="https://connorhriley.github.io/kith/kith-060-fleet-16x9.mp4">Watch the 15-second demo</a>, made with sample projects.</sub></p>

You have six agents open, and one of them has been waiting on a yes for the last ten minutes. Kith shows you which one, what it changed and what it's asking. It works with Claude Code, Codex, Cursor, Gemini CLI and others, in the terminal and editor you already use.

## Try it in 10 seconds

This lists the agents running on your machine now. It downloads Kith the first time, and doesn't add hooks or change any settings.

```sh
npx -y kith-coord fleet
```

## Kith Fleet

Start your agents the way you always do and they turn up in Fleet, grouped by repository. Open it with `kith fleet` in a terminal, including over SSH, or press `Cmd+Shift+K` on a Mac.

- **Answer from one place.** Claude Code's questions, plans and permission prompts take one click or key, and so do Codex's permission prompts. On a Mac, Kith tells you when someone is waiting.
- **Hand off a task.** Say what needs doing, which folders it may touch and the test it has to pass. It runs in its own worktree while you carry on, and if another task is using those folders, it waits its turn.
- **See a conflict before you merge it.** Kith tries the merges in the background and tells you when two agents are heading for the same lines. If your branch has moved on, it can send the agent back to sort it out.
- **Review it like a colleague's work.** In the Mac window, click a line to comment on it, and your comments go to the agent together. Then land it on your branch or open a pull request.

<img src="assets/brand/fleet-landing.png" alt="A finished task in Kith Fleet, with a warning that it will conflict with another agent's work, the file where that happens, and a comment on one line of its diff." width="100%">

You can start a task from the command line too. Nothing lands until you say so:

```sh
kith dispatch "Add webhook retry backoff" \
  --scope "src/webhooks/**" \
  --verify "go test ./..."
```

## Keeping agents off each other's files

When one agent edits a file, Kith marks it as taken. If a second one tries to change it, the edit is stopped before it's written, and the agent is told why:

```text
[KITH LOCK GUARD] Write to "src/token.ts" conflicts with claude-f4a432e4 (claude, branch main)
(Auto-locked on Edit) (claim: src/token.ts). Edit an uncontested file, inspect peers with
`kith brief`, or clear a stale session with `kith session clear claude-f4a432e4`.
```

The check takes about 7 ms. You can switch from blocking to warnings, or pause it, from the Mac menu bar.

### Why not just Git worktrees?

Worktrees give each agent its own folder, and Kith can create and manage them for you. They don't help with the rest:

| What goes wrong | With worktrees alone | With Kith |
| --- | --- | --- |
| Two agents change the same lines | You find out when you merge | You're told while they're still working |
| An agent runs `git add .` in a shared checkout | Everyone's work is staged together | It's blocked, and `kith commit` takes only that agent's files |
| A new worktree has no `.env` | You copy it by hand | `kith worktree create` copies it |
| Two agents run `npm install` or want port 3000 | They collide | `kith mutex` queues commands, and agents can ask for a free port |
| A branch breaks the tests | You find out after merging | `kith integrate --verify "npm test"` merges only if they pass |

## Install

For macOS, Linux and WSL, with Git 2.38 or newer.

```sh
brew install connorhriley/tap/kith
```

Or use the install script, which checks each download against its SHA-256:

```sh
curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh | bash
```

Then connect your agents:

```sh
kith install --dry-run   # see every change first
kith install             # connect your agents and start Kith
kith doctor              # check it worked
```

If you use Codex, [approve Kith's hooks there](docs/integrations.md#approving-the-codex-hooks) too. `kith uninstall` takes it all out again.

<details>
<summary><strong>Claude Code plugin, VS Code and Cursor</strong></summary>

<br>

**Claude Code plugin**, if you'd rather not install anything else:

```text
/plugin marketplace add connorhriley/kith
/plugin install kith@kith
```

**VS Code and Cursor:** the extension marks files an agent has taken and lists your agents in a sidebar. Get it from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith) or [Open VSX](https://open-vsx.org/extension/kith-coord/kith), which Cursor uses. Open VSX can be a version or two behind. For the latest, download `kith-editor.vsix` from [Releases](https://github.com/connorhriley/kith/releases/latest) and run:

```sh
cursor --install-extension kith-editor.vsix
```

</details>

## What works with each agent

| | Shows in Fleet | Clashing edits | When it asks you something | Takes tasks |
| --- | --- | --- | --- | --- |
| **Claude Code** | Yes | Stopped | Answer in Fleet | Yes |
| **Codex** | Yes | Stopped, once you approve the hooks | Answer permission prompts in Fleet, once you approve the hooks | Yes |
| **Cursor** | Yes | Stopped | Fleet opens the project | No |
| **Antigravity** | Yes | Stopped | Fleet opens the app | No |
| **Gemini CLI** | Yes | Not stopped automatically | Fleet opens its terminal | Yes |
| **OpenCode, Aider** | Yes | Not stopped automatically | Fleet opens its terminal | No |

For agents that aren't stopped automatically, `kith run --worktree -- <command>` gives each one its own worktree. Any MCP client can also coordinate through Kith's six tools. The Fleet window and notifications are Mac only; on Linux and WSL, Fleet runs in the terminal and opens `tmux` panes. [More about each agent](docs/integrations.md).

## Everyday commands

```sh
kith fleet                        # every agent, live
kith status                       # who is working in this repo, and on what
kith commit -m "..." <files>      # commit only your own files
kith worktree create <name>       # a new worktree, with your .env files
kith integrate <branch>           # merge a worktree's branch back
kith audit                        # where agents have been colliding
```

Everything else is in the [guide](docs/usage.md).

## Privacy and limits

- **It runs on your machine.** Local Unix socket only (`kithd.sock`) with state in `~/.local/share/kith/state.db`. Zero telemetry, no account, and no repo or model data leaves your machine. The only outbound HTTP in `kith` is `kith module install` fetching SHA-256-verified release binaries from GitHub (skipped when given a local path). If you open a pull request from Fleet, it pushes that branch with your own `git` and `gh`, and your agents talk to their own providers as they always do.
- **It isn't a sandbox.** Kith works with agents that cooperate, through their hooks and tools. A program that writes straight to disk gets past it. For a sandbox, pair it with [claude-bulkhead](https://github.com/dooly6276/claude-bulkhead/blob/main/docs/using-with-kith.md).
- **It can't tell you the code is right.** Two changes can merge cleanly and still break each other, so give tasks a test to pass.

## Learn more

[Guide](docs/usage.md) · [Integrations](docs/integrations.md) · [Reliability](docs/reliability.md) · [Architecture](docs/architecture.md) · [Roadmap](docs/roadmap.md) · [Changelog](CHANGELOG.md) · [MCP Registry](https://registry.modelcontextprotocol.io/v0.1/servers/io.github.connorhriley%2Fkith/versions/latest) · [Glama](https://glama.ai/mcp/servers/connorhriley/kith)

[![connorhriley/kith MCP server](https://glama.ai/mcp/servers/connorhriley/kith/badges/score.svg)](https://glama.ai/mcp/servers/connorhriley/kith)

Found a bug or have an idea? [Open an issue](https://github.com/connorhriley/kith/issues) or [start a discussion](https://github.com/connorhriley/kith/discussions). To build Kith yourself, see [CONTRIBUTING.md](CONTRIBUTING.md).

[MIT licensed](LICENSE).
