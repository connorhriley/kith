# Install Kith as an MCP server

Kith keeps coding agents off each other's files. This page is for Cline and other MCP clients that set servers up for you. For everything else, see the [README](README.md).

## What you need

- macOS, Linux or WSL. On Windows, run it inside WSL.
- Git 2.38 or newer
- Node.js 20 or newer, if you use `npx`

## Add the server

```json
{
  "mcpServers": {
    "kith": {
      "command": "npx",
      "args": ["-y", "kith-coord", "mcp"]
    }
  }
}
```

Or install Kith itself, which needs no Node.js, and use `kith` as the command with `mcp` as its only argument:

```sh
brew install connorhriley/tap/kith
```

No API key or account is needed.

## Tools

- `kith_brief`: see who is working in a repository, which files they have taken, and recent handoffs
- `kith_work`: start a session and say what you're working on
- `kith_claim`: take files or folders, or give them back
- `kith_handoff`: leave a note for the next agent
- `kith_finish`: finish a session, with a commit of only your own files if you want one, and give everything back
- `kith_resource`: queue for a shared command, or get a free local port

Agents connected only through MCP have to call these tools themselves. Kith can also stop clashing edits automatically in some agents. [See which ones](README.md#what-works-with-each-agent).

## Privacy and limits

Local Unix socket only (`kithd.sock`) with state in `~/.local/share/kith/state.db`. Zero telemetry, no account, and no repo or model data leaves your machine. The only outbound HTTP in `kith` is `kith module install` fetching SHA-256-verified release binaries from GitHub (skipped when given a local path). If you open a pull request from Fleet, it pushes that branch with your own `git` and `gh`, and your agents talk to their own providers as they always do. If you use `npx`, npm and the launcher download Kith first.

Kith isn't a sandbox, and it can't tell you the code is right.
