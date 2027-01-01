# Client Integrations

Kith integrates with coding agents and editors through four clean layers:

1. **Discovery (`kith fleet`):** Finds live `claude`, `codex`, `gemini`, `opencode`, and `aider` processes on your machine (repo, branch, controlling TTY) without any setup.
2. **Global hooks (`kith install`):** ~7 ms pre/post/stop/event hooks for Claude Code, Codex, Cursor and Antigravity (blocks conflicting edits, guards shared-checkout Git commands, and tells Fleet when an agent is asking you something).
3. **Compact 6-tool MCP server (`kith mcp`):** Structured coordination (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`) for Claude Code, Claude Desktop, Cursor, Antigravity, and Codex.
4. **Native UIs:** macOS `Kith.app` (menu bar and the Fleet window, `Cmd+Shift+K`), plus the VS Code / Cursor extension (`kith-coord.kith`).

## Client matrix

| Client | MCP (`kith mcp`) | Edit & Git Hooks | Tells Fleet it is asking | Discovery | Open its window |
| --- | --- | --- | --- | --- | --- |
| **Claude Code** | Auto (`~/.claude.json`) | Auto (`~/.claude/settings.json` or plugin) | Deterministic (`Notification`, `UserPromptSubmit`, `PermissionRequest`), and you can answer in Fleet | Yes | Exact session in the Claude desktop app / `tmux` pane / Terminal tab / iTerm2 session |
| **Cursor** | Auto (`~/.cursor/mcp.json`) | Auto (`~/.cursor/hooks.json`) | `beforeSubmitPrompt` + activity | Yes | Opens the project folder in Cursor |
| **Codex** | Auto (`~/.codex/config.toml`) | Auto (`~/.codex/hooks.json`), once you approve them in Codex | `PermissionRequest`, and you can answer in Fleet | Yes | Exact `tmux` pane / Terminal tab / iTerm2 session |
| **Codex in the ChatGPT app** | Shares `~/.codex/config.toml` | Shares `~/.codex/hooks.json` | Permission prompts, which you can answer in Fleet, and questions, read from Codex's own log | While the app is open, for 12 hours after the last activity | Exact thread |
| **Gemini CLI** | Manual / CLI | Via `kith run` / MCP | Activity + Dispatch runner | Yes | Exact `tmux` pane / Terminal tab / iTerm2 session |
| **Antigravity** | Auto (`~/.gemini/config/mcp_config.json`) | Auto (`~/.gemini/config/hooks.json`) | Activity | Yes | Brings Antigravity forward |
| **Claude Desktop** | Auto (`claude_desktop_config.json`) | MCP coordination | Activity | Yes | Activates Claude Desktop |
| **OpenCode / Aider** | Manual / CLI | Via `kith run` | Activity | Yes | Exact terminal pane/tab |

Opening a window depends on the system. macOS supports everything in the table. In Terminal and iTerm2, Kith finds the exact tab. Ghostty, Warp, WezTerm and Alacritty only come forward. On Linux and WSL, Kith switches to the agent's `tmux` pane, and without `tmux` it tells you the folder and process instead. The Fleet window and notifications are macOS only. Use `kith fleet` elsewhere.

### Approving the Codex hooks

Codex runs a hook only after you have reviewed it. After `kith install`, open Codex and review Kith's hooks: type `/hooks` in the CLI, or use the review screen in the app. `kith doctor` says whether that is done. Kith never approves them for you. If an update changes a hook, Codex asks again.

Codex waits for a permission hook before it shows its own prompt. Fleet therefore takes the prompt only while you are looking at another app, and for at most two minutes. It goes back to Codex when you switch to Codex, click **Open**, or don't answer in time. If Fleet isn't running, Codex asks as usual.

## One-command setup & teardown

Preview every file Kith will touch before applying:

```sh
kith install --dry-run
kith install
kith doctor
```

Remove all Kith entries cleanly while preserving every other MCP server and custom hook:

```sh
kith uninstall --dry-run
kith uninstall
```

`kith uninstall` removes Kith MCP blocks (Claude Code, Claude Desktop, Cursor, Antigravity, Codex), all Kith hooks in Claude Code (`~/.claude/settings.json`), Codex (`~/.codex/hooks.json`), Cursor (`~/.cursor/hooks.json`) and Antigravity (`~/.gemini/config/hooks.json`), macOS LaunchAgents (`dev.kith.daemon`, `dev.kith.radar`, `dev.kith.module.fleet`), and `~/.local/share/kith/Kith.app`. It then stops Fleet, including any task it is running, and Kith's daemon.

## Claude Code plugin

You can install Kith directly inside Claude Code without Homebrew or `install.sh`:

```text
/plugin marketplace add connorhriley/kith
/plugin install kith@kith
```

The plugin runner (`plugins/kith/hooks/run.mjs`) defers automatically when global `kith install` hooks are already registered in `~/.claude/settings.json` (it never trusts untrusted repository-local `.claude/settings.json` files to disable hooks) and fails open on runtime errors.

## VS Code and Cursor extension (`kith-coord.kith`)

Install `kith-coord.kith` from the VS Code Marketplace, Open VSX, or `kith-editor.vsix` from GitHub Releases.

- Connects directly to `~/.local/share/kith/kithd.sock` (falling back to the native Go `kith` binary when needed).
- Renders Explorer ownership badges (`C1`, `X1`, `U1`, `!` for conflicts) and an accessible WCAG 2.2 AA Fleet sidebar with clickable locked files, Audit/Doctor/GC actions, and live `kith.binaryPath` reload.
- Hardens file opening with `realpathSync.native` against open workspace folders and worktrees.

## Temporary bypass & enforcement modes

- Switch global enforcement live between **`Block`**, **`Warn`**, and **`Paused`** from `Kith.app` (or CLI). Because installed hooks defer to the daemon's live mode, switching to `Warn` or `Paused` stops blocking immediately across all open Claude Code and Cursor sessions.
- Set `KITH_HOOKS=off` in one shell to bypass hooks for that shell without touching any config file.
