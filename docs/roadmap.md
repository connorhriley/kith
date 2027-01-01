# Roadmap

## 0.5.0 (shipped)

Stops parallel agents on the same repo from overwriting each other's files, tangling commits, editing against stale `HEAD`, clashing on ports or `npm install`, or merging broken branches.

- Single static Go binary (`kith`) and one local background daemon (`kithd`, ~5-30 MB RAM, ~7 ms hooks) backed by `~/.local/share/kith/state.db` outside cloud-synced folders.
- Compact 6-tool MCP server (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`).
- Native macOS menu bar app (`Kith.app`) subscribed directly to `kithd.sock` for live sessions, locks, worktrees, enforcement (`Block` / `Warn` / `Paused`), handoffs, and conflict notifications.
- VS Code and Cursor extension backed directly by the Go binary.

## 0.6.0: Kith Fleet (shipped)

<p align="center">
  <img src="../assets/brand/fleet-window.png" alt="The Kith Fleet window" width="100%">
</p>

Once agents stop clobbering each other's files, the next headache is having 6 or 10 sessions open across terminal tabs and not knowing which one is waiting on an approval prompt, which one finished tests, or which worktree is ready to merge.

Core stays small, local, and MIT-licensed. **Kith Fleet** (`kith-fleet`, including `kith dispatch`) ships as a cleanly decoupled sidecar binary speaking the `kithd.sock` v1 module contract:

- **Module contract (`kithd.sock` v1 + `kith module`):** Discovers module binaries in `~/.local/share/kith/modules/kith-<name>`, registers them on `kithd.sock`, and renders typed slots inside `Kith.app`.
- **Kith Fleet:** Finds running `claude`, `codex`, `gemini`, `opencode` and `aider` processes, shows which one is asking you something, takes your reply, and opens its window (`tmux`, Terminal.app, iTerm2, Cursor, VS Code, Ghostty, Claude Desktop).
- **Land forecast and review:** Trial merges across every worktree show conflicts before they happen. Comment on a diff line, have the agent settle a conflict, and land the task or open a pull request.
- **Worktrees and dispatch:** `.worktreeinclude` copy-on-write reflinks, explicitly trusted `.kith.toml` setup/teardown hooks (`kith worktree trust`), `kith integrate --squash|--rebase|--cleanup|--dry-run`, and parallel `kith dispatch` tasks you read and land from the terminal or the Mac window.

## Later: Kith Cloud / Enterprise

Team workflows build directly on top of the local daemon's `{id, machine_id, repo_id}` event cursor:

- Syncing claims, active branches, handoffs, and Fleet runs across teammates and remote boxes so two people (or cloud agents) don't collide on the same files.
- Shared searchable handoff history across sessions and machines.
- Cross-repo conflict checks, team merge gates, SSO, and audit logs.
