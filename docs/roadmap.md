# Roadmap

## 0.5.0 (shipped)

Stops parallel agents on the same repo from overwriting each other's files, tangling commits, editing against stale `HEAD`, clashing on ports or `npm install`, or merging broken branches.

- Single static Go binary (`kith`) and one local background daemon (`kithd`, ~3-10 MB RAM, ~3 ms hooks) backed by `~/.local/share/kith/state.db` outside cloud-synced folders.
- Compact 6-tool MCP server (`kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, `kith_resource`).
- Native macOS menu bar app (`Kith.app`) subscribed directly to `kithd.sock` for live sessions, locks, worktrees, enforcement (`Block` / `Warn` / `Paused`), handoffs, and conflict notifications.
- VS Code and Cursor extension backed directly by the Go binary.

## 0.6.0: Kith Fleet

<p align="center">
  <img src="../assets/brand/fleet-header.png" alt="Kith Fleet: See which agent needs you." width="100%">
</p>

Once agents stop clobbering each other's files, the next headache is having 6 or 10 sessions open across terminal tabs and not knowing which one is waiting on an approval prompt, which one finished tests, or which worktree is ready to merge.

Core stays small, local, and MIT-licensed. **Kith Fleet** (`kith-fleet`, including `kith dispatch`) will ship as an opt-in binary that plugs into `kithd.sock` and shows up inside the same Kith menu bar:

- **Module contract (`kithd.sock` v1 + `kith module`):** Discovers opt-in binaries in `~/.local/share/kith/modules/kith-<name>`, registers them on `kithd.sock`, and exposes typed slots inside the existing menu bar.
- **Live attention queue:** Shows which open agent is waiting for input, blocked, running tests, or ready to merge, with a shortcut to focus its window or terminal.
- **Scope-aware dispatch:** Launch and queue worktree runs from the menu bar or `kith dispatch` with `.env` carryover and `kith brief` context. Non-overlapping tasks run in parallel, overlapping ones wait their turn, and passing branches merge cleanly.

## Later: Kith Cloud / Enterprise

Team workflows build directly on top of the local daemon's `{id, machine_id, repo_id}` event cursor:

- Syncing claims, active branches, handoffs, and Fleet runs across teammates and remote boxes so two people (or cloud agents) don't collide on the same files.
- Shared searchable handoff history across sessions and machines.
- Cross-repo conflict checks, team merge gates, SSO, and audit logs.
