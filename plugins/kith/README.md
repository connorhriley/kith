# Kith

This plugin runs the Kith MCP server and Claude Code hooks for parallel coding agents at scale. The server runs the published `kith-coord` package (`kith mcp --compact`). Once a second writer overlaps and the session has joined, the hooks block edits to files a peer agent owns and notify agents when upstream `HEAD` commits touch their active files. When that joined session's directory is unambiguously a linked worktree, including Claude Code's `.claude/worktrees/<name>` checkout, the hooks adopt that worktree instead of creating a second one. The primary checkout is not adopted, and Kith does not delete a worktree it did not create.

You need Git 2.38 or newer, and Node.js 22.13 or newer on the 22.x line, or Node.js 24 or newer. Shell hooks need macOS, Linux, or WSL.

In Claude Code:

```text
/plugin marketplace add connorhriley/kith
/plugin install kith@kith
```

The plugin does not configure Cursor, Codex, or the menu bar. If `kith install` has already registered the same Claude hook, the plugin hook exits and the tool call is checked once. The full install and the file-ownership workflow are in the [Kith README](https://github.com/connorhriley/kith#readme).
