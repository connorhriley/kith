![Kith: Parallel agents. Shared direction.](banner.png)

# Kith for VS Code and Cursor

Live coordination sidebar, Explorer ownership badges, local diagnostics, and bundled native MCP setup for running parallel coding agents at scale in VS Code and Cursor. No global npm install is required.

## What it adds to your editor

- **Native Kith sidebar:** Surfaces conflicts first, then active and watching sessions (`[C1] Claude`, `[X1] Codex`, `[U1] Cursor`) ordered by live state (**Blocked**, **Ready for review**, **Working**, **Idle**) with clickable file/symbol claims, merge-train status, held resources, and open tasks.
- **Explorer ownership badges:** Color-codes claimed files and folders per agent (`C1`, `X1`, `U1`) and marks recorded conflicts with `!` (**Kith: Fleet Decorations**, `kith.fleetDecorations`, enabled by default).
- **One-click maintenance & diagnostics:** Run **Refresh**, **Collision & Churn Audit**, **Doctor**, storage health **Repair** / **Compact**, confirmed **GC**, and per-agent **Release Session** directly from the sidebar. When idle, shows hook status and one-click global setup.
- **Bundled native MCP server:** Registers Kith through the editor's native MCP API (`kith.mcp.profile` defaults to `compact`, with `full` available). Existing Kith entries, peer MCP servers, hooks, and permissions are preserved untouched.

## Install

Install **Kith** (`kith-coord.kith`) from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith) or [Cursor / Open VSX](https://open-vsx.org/extension/kith-coord/kith), or search for `kith-coord.kith` in Extensions. To select **0.3.0** explicitly with your editor CLI on `PATH`:

```sh
code --install-extension kith-coord.kith@0.3.0
cursor --install-extension kith-coord.kith@0.3.0
```

Without the CLI, download `kith-editor.vsix` from the [v0.3.0 GitHub Release](https://github.com/connorhriley/kith/releases/tag/v0.3.0) and install it through **Extensions -> Install from VSIX**.

**Upgrading to 0.3.0:** Stop existing Kith connections first, back up stopped coordination state (including SQLite sidecars), and retain worktrees. The storage schema stays 3 and the protocol stays 1.6.0, so existing schema-3 databases open without a migration. After upgrading, run `kith install` if you also use global hooks or the macOS menu bar so client entries point to the current runtime. See [recovery guidance](../../docs/reliability.md#recovery).

Open a trusted local Git workspace with **Node.js 22.13+ on 22.x or 24+** installed. Kith detects Node automatically; **Kith: Node Path** (`kith.nodePath`) lets you select a specific binary. VS Code 1.102+ or a Cursor version exposing its MCP extension API is required.

## Usage

Tell your agent which repository contains the task. One MCP connection supports multiple repositories through Kith's `repository` argument while keeping ownership scoped per repository.

Run **Kith: Install Global Hooks & Autostart** (`kith.installGlobal`) in a trusted workspace to run `kith install <workspace> --human` in a terminal for detected clients. The VSIX bundles the JavaScript server without the native macOS `kith-menubar` binary, so macOS menu-bar autostart still uses `kith install` from the CLI package.

Click **Kith** in the Status Bar or open the Activity Bar view to inspect workspace coordination. Observations read existing state offline without creating a database, altering leases, or deleting files. When no task has begun, the view shows **Watching only** alongside your global hook status. Unavailable scans stay explicit. No telemetry or model calls are added.

## Development

From the repository root, install core dependencies with `pnpm install --frozen-lockfile`, then run:

```sh
npm --prefix extensions/editor ci --ignore-scripts
npm --prefix extensions/editor run check
npm --prefix extensions/editor run package
npm --prefix extensions/editor run test:host
```

The VSIX is written to `artifacts/kith-editor.vsix`. Host validation opens an editor window with a disposable profile and synthetic Git workspace. On macOS only, this empty test profile uses Electron's mock Keychain to avoid native credential prompts; never sign into it. Set `KITH_EDITOR_EXECUTABLE` to test Cursor, or `KITH_EDITOR_VERSION` to test a specific VS Code release. Never use an active production workspace as the test profile.

Native API references: [VS Code MCP provider](https://code.visualstudio.com/api/extension-guides/ai/mcp#register-an-mcp-server-in-your-extension), [Cursor MCP registration](https://cursor.com/docs/extension-api). See [client validation](../../docs/client-validation.md#editor-marketplaces-and-signed-in-chats) for version-specific evidence and boundaries.
