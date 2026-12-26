![Kith: Parallel agents. Shared direction.](banner.png)

# Kith for VS Code and Cursor

Live coordination sidebar, Explorer ownership badges, local diagnostics, and native MCP setup for running parallel coding agents at scale in VS Code and Cursor, backed directly by the native Go `kith` binary.

## What it adds to your editor

- **Native Kith sidebar:** Surfaces conflicts first, then active and watching sessions (`[C1] Claude`, `[X1] Codex`, `[U1] Cursor`) ordered by live state (**Blocked**, **Ready for review**, **Working**, **Idle**) with clickable file/symbol claims, merge-train status, held resources, and open tasks.
- **Explorer ownership badges:** Color-codes claimed files and folders per agent (`C1`, `X1`, `U1`) and marks recorded conflicts with `!` (**Kith: Fleet Decorations**, `kith.fleetDecorations`, enabled by default).
- **One-click maintenance and diagnostics:** Run **Refresh**, **Collision & Churn Audit**, **Doctor**, confirmed **GC**, and per-agent **Release Session** directly from the sidebar.
- **Native MCP registration:** Registers the compact 6-tool Kith MCP server (`kith mcp`) through the editor's native MCP API while preserving existing MCP entries, hooks, and tool permissions.

## Install

1. Install the native Kith Go binary (`brew install connorhriley/tap/kith` or `install.sh`) and run `kith install`.
2. Install **Kith** (`kith-coord.kith`) from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith) or [Cursor / Open VSX](https://open-vsx.org/extension/kith-coord/kith):

```sh
code --install-extension kith-coord.kith@0.5.0
cursor --install-extension kith-coord.kith@0.5.0
```

Or download `kith-editor.vsix` from the [v0.5.0 GitHub Release](https://github.com/connorhriley/kith/releases/tag/v0.5.0) and install via **Extensions -> Install from VSIX**.

The extension auto-detects `kith` at `~/.local/share/kith/bin/kith`, Homebrew, or `PATH`. Use **Kith: Binary Path** (`kith.binaryPath`) to point to a custom location.

## Development

```sh
make build
npm --prefix extensions/editor ci --ignore-scripts
npm --prefix extensions/editor run check
npm --prefix extensions/editor run package
```

The VSIX (`~112 KB`) is written to `artifacts/kith-editor.vsix`.
