# Install

Kith ships as a single static Go binary (`kith`) with **zero Node.js runtime dependency**. It requires **Git 2.38+** on **macOS (Apple Silicon / Intel), Linux (amd64 / arm64), or WSL on Windows**.

Git commits and worktree integrations require a configured Git identity (`user.name` and `user.email`). Kith does not modify your global Git identity.

## Install options

| Method | Command | Notes |
| --- | --- | --- |
| **Homebrew** (macOS / Linux) | `brew install connorhriley/tap/kith && kith install` | Installs native Go `kith` plus macOS `kith-menubar`. |
| **Curl script** (macOS / Linux) | `curl -fsSL https://raw.githubusercontent.com/connorhriley/kith/main/install.sh \| bash` | Downloads and SHA-256-verifies the exact release binary into `~/.local/share/kith/bin/`. |
| **npm / npx launcher** | `npm i -g kith-coord && kith install` or `npx -y kith-coord audit` | Zero-dependency thin launcher that downloads and caches the SHA-256-verified Go binary on first run. |
| **Claude Code plugin** | `/plugin marketplace add connorhriley/kith` then `/plugin install kith@kith` | Uses `npx -y kith-coord` automatically; safe to combine with `kith install`. |
| **VS Code / Cursor extension** | Download `kith-editor.vsix` from [Releases](https://github.com/connorhriley/kith/releases) (or search `kith-coord.kith` in Open VSX / VS Code Marketplace) | Lightweight sidebar and Explorer badges calling the native Go `kith` binary; marketplaces can trail by a patch. |

## Global setup (`kith install`)

Running `kith install [workspace-dir]` performs four non-destructive steps:

1. Registers Kith's compact 6-tool MCP server (`kith mcp`) for detected clients:
   - Claude Code (`~/.claude.json`)
   - Claude Desktop (`~/Library/Application Support/Claude/claude_desktop_config.json`)
   - Cursor (`~/.cursor/mcp.json`)
   - Antigravity (`~/.gemini/config/mcp_config.json`)
   - Codex (`~/.codex/config.toml`)
2. Installs fast Unix-socket hooks for **Claude Code** (`~/.claude/settings.json`) and **Cursor** (`~/.cursor/hooks.json`).
3. Starts the single-owner background daemon (`kithd` at `~/.local/share/kith/kithd.sock`) and installs its macOS LaunchAgent (`dev.kith.daemon`).
4. On macOS, loads the native Liquid Glass menu bar control plane (`dev.kith.radar`) when `kith-menubar` is installed beside `kith`.

Verify everything with `kith doctor`. Remove all Kith client entries, hooks, and LaunchAgents cleanly at any time with `kith uninstall`.

## Upgrading from 0.3.x

1. Install the 0.5.0 Go binary via Homebrew, `install.sh`, or `npm i -g kith-coord@0.5.0`.
2. Run `kith install` to update client MCP entries, hooks, and macOS LaunchAgents to point directly at the Go binary.
3. Verify with `kith doctor`.

Legacy repository-local `.coord/state.db` files are imported read-only (workflow mode and up to 40 recent handoffs) the first time `kithd` inspects a repository; legacy files are never altered or deleted automatically.

## Building from source

```sh
git clone https://github.com/connorhriley/kith.git
cd kith
make build
make test
make menubar   # macOS only
make install   # installs into ~/.local/share/kith/bin and runs `kith install`
```
