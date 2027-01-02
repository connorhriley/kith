![Kith for VS Code and Cursor: See who owns each file.](https://raw.githubusercontent.com/connorhriley/kith/main/extensions/editor/banner.png)

# Kith for VS Code and Cursor

When several coding agents are active in the same repo, it's easy to open a file one of them is mid-edit on or lose track of a blocked session. This extension puts live Kith file locks, conflicts, and active sessions right inside VS Code and Cursor.

- Files and folders locked by an agent get Explorer badges (`C1`, `X1`, `U1`) and conflicts show `!` (`kith.fleetDecorations`, on by default).
- The session sidebar puts conflicts first, followed by active agents sorted by state (**Blocked**, **Ready for review**, **Working**, **Idle**) with clickable locked files and symbols.
- Run **Refresh**, **Collision & Churn Audit**, **Doctor**, **GC**, or **Release Session** directly from the sidebar.
- Registers `kith mcp` through the editor's MCP API without touching your existing MCP servers, hooks, or settings.

## Install

1. Install Kith (`brew install connorhriley/tap/kith` or `install.sh`) and run `kith install`.
2. Install **Kith** (`kith-coord.kith`) from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith) or [Open VSX](https://open-vsx.org/extension/kith-coord/kith):

```sh
code --install-extension kith-coord.kith@0.6.0
cursor --install-extension kith-coord.kith@0.6.0
```

Or download `kith-editor.vsix` from [Releases](https://github.com/connorhriley/kith/releases/tag/v0.6.0) and open **Install from VSIX** in the Extensions view.

The extension connects directly to the local `kithd` Unix socket (falling back to the native Go `kith` binary from `~/.local/share/kith/bin/kith`, Homebrew, or `PATH`; override with `kith.binaryPath`).

## Development

```sh
make build
npm --prefix extensions/editor ci --ignore-scripts
npm --prefix extensions/editor run check
npm --prefix extensions/editor run package
```

Packages `artifacts/kith-editor.vsix`.
