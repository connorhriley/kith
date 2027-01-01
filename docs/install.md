# Install

Kith 0.6 ships as static Go binaries (`kith` + sidecar module `kith-fleet`) with **zero Node.js runtime dependency**. It requires **Git 2.38+** on **macOS (Apple Silicon / Intel), Linux (amd64 / arm64), or WSL on Windows**.

Git commits and worktree integrations require a configured Git identity (`user.name` and `user.email`). Kith does not modify your global Git identity.

## Try it first (zero config changes)

```sh
npx -y kith-coord fleet      # Every running agent, live
npx -y kith-coord audit      # Read-only collision and hotspot scan for the current repo
```

## Install options

| Method | Command | Notes |
| --- | --- | --- |
| **Homebrew** (macOS / Linux) | `brew install connorhriley/tap/kith && kith install` | Installs native Go `kith`, `kith-fleet`, and macOS `kith-menubar`. |
| **Curl script** (macOS / Linux) | `curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh \| bash` | Downloads and SHA-256-verifies `kith`, `kith-fleet` (skip with `KITH_NO_FLEET=1`), and macOS `kith-menubar`. |
| **npm / npx launcher** | `npm i -g kith-coord && kith install` | Thin zero-dependency launcher that downloads and caches SHA-256-verified Go binaries on first run. |
| **Claude Code plugin** | `/plugin marketplace add connorhriley/kith` then `/plugin install kith@kith` | Uses `npx -y kith-coord` automatically; defers cleanly when `kith install` hooks are present. |
| **VS Code / Cursor extension** | Search `kith-coord.kith` in Extensions (Open VSX / VS Code Marketplace) | Explorer badges (`C1`, `X1`, `!`), accessible Fleet sidebar, and direct `kithd.sock` connection. |

## Global setup (`kith install`)

Preview every planned change first with `kith install --dry-run`, then run `kith install`:

1. Registers Kith's compact 6-tool MCP server (`kith mcp`) for detected clients:
   - Claude Code (`~/.claude.json`)
   - Claude Desktop (`~/Library/Application Support/Claude/claude_desktop_config.json`)
   - Cursor (`~/.cursor/mcp.json`)
   - Antigravity (`~/.gemini/config/mcp_config.json`)
   - Codex (`~/.codex/config.toml`, and hooks in `~/.codex/hooks.json` that you then approve in Codex)
2. Installs fast Unix-socket hooks for **Claude Code** (`~/.claude/settings.json`: `SessionStart`, `UserPromptSubmit`, `Notification`, `PreToolUse`, `PostToolUse`, `PermissionRequest`, `Stop`) and **Cursor** (`~/.cursor/hooks.json`: `sessionStart`, `beforeSubmitPrompt`, `preToolUse`, `postToolUse`, `stop`).
3. Starts the single-owner background daemon (`kithd` at `~/.local/share/kith/kithd.sock`) and installs its macOS LaunchAgent (`dev.kith.daemon`).
4. When `kith-fleet` is installed, registers its LaunchAgent (`dev.kith.module.fleet`) so Fleet stays up to date.
5. On macOS, builds and registers `~/.local/share/kith/Kith.app` (`dev.kith.radar`) for notifications, the menu bar and the Fleet window (`Cmd+Shift+K`).

Verify everything with `kith doctor`. Manage sidecar modules with `kith module list|install|remove`. Remove all Kith client entries, hooks, LaunchAgents, and `Kith.app` cleanly at any time with `kith uninstall` (preview with `kith uninstall --dry-run`).

## Upgrading from 0.5.x or 0.3.x

1. Upgrade via Homebrew (`brew upgrade kith`), `install.sh`, or `npm i -g kith-coord@latest`.
2. Run `kith install` to update hooks (including `UserPromptSubmit`, `Notification` and `PermissionRequest`, which tell Fleet when an agent is asking you something and let you answer there), LaunchAgents, and `Kith.app`.
3. Verify with `kith doctor`.

Legacy repository-local `.coord/state.db` files from 0.3.x are imported read-only (workflow mode and up to 40 recent handoffs) the first time `kithd` inspects a repository; legacy files are never altered or deleted automatically.

## Building from source

```sh
git clone https://github.com/connorhriley/kith.git
cd kith
make build        # build bin/kith
make build-fleet  # build bin/kith-fleet
make test         # go vet ./... and go test -race ./...
make menubar      # build universal bin/kith-menubar + Swift tests (macOS only)
make install      # installs binaries into ~/.local/share/kith and runs kith install
```
