# Roadmap

The product gate is a developer completing real parallel-agent work reliably: connect, claim, edit in shared or isolated checkouts, coordinate shared resources, verify and integrate cleanly, and recover without losing unfinished work.

## Delivered in 0.5.0

- **Single-binary Go core and `kithd` daemon:** Replaced the multi-process Node.js/TypeScript engine with a single ~8 MB static Go binary and a single-owner local daemon (`~3-10 MB` RAM, `~3-4 ms` hooks, `~/.local/share/kith/state.db` outside cloud sync, periodic passive WAL checkpointing).
- **Compact 6-tool MCP surface:** Standardized on `kith_brief`, `kith_work`, `kith_claim`, `kith_handoff`, `kith_finish`, and `kith_resource`.
- **Full native macOS Liquid Glass control plane:** `kith-menubar` subscribed directly over `kithd.sock` with uniform monochrome client marks, clickable locked/changed files, force-unlock, worktree lifecycle, live enforcement toggle (`Block` / `Warn` / `Paused`), inline handoff notes, live activity log, and daemon/client management.
- **Native Go editor extension:** VS Code / Cursor extension delegates directly to `kith` (`112 KB` VSIX, no bundled Node server).
- **Zero-Node distribution:** Static binaries for macOS (`arm64`/`amd64`) and Linux (`amd64`/`arm64`), `install.sh`, Homebrew tap, and thin SHA-256-verified npm launcher.

## Next directions (0.6.0+)

With the fast Go daemon, monotonic `{id, machine_id, repo_id}` event log, and native macOS control plane settled, future releases focus on moving beyond reactive conflict prevention:

1. **Cross-agent continuity and context fabric:** Automatic diff/commit-grounded session summaries and compact live briefings across Claude, Codex, Cursor, Antigravity, Gemini, and Devin with minimal manual handoffs.
2. **Model-agnostic local mission control:** Launching and supervising isolated agent runs directly from Kith, surfacing live agent state (editing, testing, waiting on input, ready to integrate), and automating verified merge queue landings.
3. **Multi-machine and team coordination:** Optional encrypted sync relay over Kith's event cursor so claims, active branches, and handoffs span teammates and remote/cloud agents.
