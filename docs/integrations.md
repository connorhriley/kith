# Client integrations

For CLI-generated configuration, install Kith persistently or build and link the checkout first. On macOS/Linux, generated configurations use the `kith` executable already on PATH; they do not download an unverified package at hook execution time.

Claude Code can load the same hooks and MCP server as a plugin (`/plugin marketplace add connorhriley/kith`, then `/plugin install kith@kith`). The plugin runs `npx -y kith-coord` and defers when `kith install` or `kith init` has already registered the Claude hook. Use one or both; `kith doctor` does not fail when both are present. Cursor, Codex, and the menu bar still come from `kith install`. See [which to use](install.md#which-to-use).

| Selection | Files and behavior |
| --- | --- |
| `claude` | Merges Kith into `.mcp.json`; adds Claude edit hooks only when selected explicitly with `--only` and without `--mcp-only` |
| `codex` | Appends a Kith MCP table to `.codex/config.toml`, forwarding session environment names; preserves existing TOML and custom Kith servers |
| `cursor` | Merges `.cursor/mcp.json`; adds `.cursor/hooks.json` guards only when selected explicitly without `--mcp-only` |
| `agents` | Updates only the marked Kith block in AGENTS.md and creates a generic `.agent/skills/kith/SKILL.md` |
| `brief` | Adds a Claude Code `SessionStart` hook running `kith brief --quiet` (only when selected explicitly) |
| `git` | Installs a pre-commit hook only when one does not exist; uses an in-repository Git hooks path and skips external hooks directories |
| `shims` | Creates optional `.coord/bin/npm`, `pnpm`, and `yarn` wrappers |

## VS Code and Cursor extension

Install **Kith** (`kith-coord.kith`) from the [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=kith-coord.kith) or [Cursor / Open VSX](https://open-vsx.org/extension/kith-coord/kith). Open a trusted local Git checkout with a supported Node installation, then approve the bundled server through the editor's native MCP controls. No global npm install or hand-written MCP entry is required for this path.

The extension preserves existing project/global Kith entries and suppresses its duplicate registration when one exists. Other MCP servers, hooks and permissions remain untouched. Custom entries continue to use their configured launcher; installing the extension does not replace it. Use a unique agent ID, pass the original absolute `repository` on each call, and edit only the worktree returned by `kith_begin_work`. The small status view is read-only. See [extension settings](../extensions/editor/README.md) and [recorded native checks](client-validation.md#editor-marketplaces-and-signed-in-chats).

## Start with MCP

Choose global `kith setup` for an existing desktop/user-wide client connection, or project `kith init` for checkout-scoped configuration and instructions. You do not need to run both for the same client. An existing global connection can use `kith init --only agents` to add just project guidance. Configuration changes do not prove native connection or ownership.

```sh
kith init --dry-run
kith init
```

Default setup configures Claude, Codex, Cursor and agent instructions through MCP. To select clients use `--mcp-only --only claude,codex,agents`. Review and commit setup files, then restart the client. Begin directly with `kith_begin_work` (starts the session and claims files) and `isolateWorktree: true`; edit the returned worktree, report files through `kith_record_file_edit`, serialize commands sharing mutable resources with `kith_run_with_mutex`, and complete with a project verification command. The MCP connection retains its capability without shell exports. Keep that connection alive; owned calls renew leases, so heartbeat only while idle before expiry. Edit reports publish extracted signatures automatically. Completion runs integration verification; avoid duplicating it unless project policy or diagnosis requires it. See [runnable workflows](usage.md).

Default setup and `--mcp-only` select client configurations and agent instructions; it does not install Claude/Cursor edit hooks, Git hooks or shims. It never removes existing hooks. If tool hooks already exist, init warns to review their session requirements. This option cannot be combined with `--only git` or `shims`. Existing integrations may need manual migration if created by the initial prototype.

## Session-start brief and workflow mode

`kith init --only brief` adds one Claude Code `SessionStart` hook that runs `kith brief --quiet`: read-only, no session, silent when there is nothing to report, and never able to fail a session. It merges with any hooks already present. `kith init --mode main|worktrees` records how the repository's agents share files and makes the generated guidance (`AGENTS.md` block and skill file) describe it; without `--mode`, init keeps the recorded mode. Guidance you have edited is still never overwritten (see `--refresh-guidance`).

## Optional hooks and CLI sharing

Select clients explicitly without `--mcp-only` to add edit hooks, for example `kith init --only claude,cursor,agents`. Add `git` for the optional staged-file guard. Preview with `--dry-run` first.

Before launching a hook client, run `eval "$(kith session start --agent <id> --owner-pid "$$" --shell)"`. The client, its MCP process, and hooks must inherit both `KITH_AGENT_ID` and `KITH_SESSION_TOKEN`. Use that same agent ID in MCP calls. A missing/forged/expired token blocks hook mutations for a session that presents an identity. See [session setup](sessions-and-mutexes.md).

**Hooks adopt an existing worktree when the context is unambiguous.** Claude Code sets the hook `cwd` to the worktree root while `${CLAUDE_PROJECT_DIR}` stays on the checkout where the session started. A joined `pre`, `post`, or `pre-commit` hook registers that linked worktree for the session when it is the only match in `git worktree list`, the session has no different worktree, and no other live agent owns the path. A hook whose `cwd` is the primary checkout does not adopt anything. The same registration is `kith adopt` or `kith_adopt_worktree` when you want it explicit. Kith does not delete that directory.

**Hooks govern sessions that joined.** A process with no Kith identity at all (no `--agent`, no `--session-token`, and neither `KITH_AGENT_ID` nor `KITH_SESSION_TOKEN` in its environment) is not a participant: it cannot hold a claim, so there is nothing to enforce. Its `pre`, `post` and `pre-commit` hooks allow immediately, print nothing, and never open the coordination database. An editor, a plain terminal, CI or another agent client is therefore never blocked by a repository that has Kith hooks installed. A process that names an agent but cannot prove it (missing or forged token) is still refused. Pass `--require-session` to a hook command, or set `KITH_REQUIRE_SESSION=1`, to restore fail-closed behaviour for processes with no identity. Separate stateless shell calls cannot retain this setup. Prefer MCP and isolated worktrees when a persistent launcher environment is unavailable; AGENTS.md guidance alone cannot enforce writes.

Shims are inactive until `.coord/bin` is prepended to PATH. Use an absolute path, for example `export PATH="$PWD/.coord/bin:$PATH"` at the repository root. Wrappers remove that directory from PATH before invoking the real package manager, avoiding recursive self-invocation. They serialize selected install/add/remove commands through the resource broker; leases renew while commands run, and FIFO tickets persist across releases. Protected work must remain in the supervised command group.

Automated end-to-end tests launch real MCP SDK clients over stdio and execute generated hook commands, including worktree edits, Git hooks, verification, completion, and disconnect handling. The runnable `pnpm demo` covers two independent clients integrating separate worktrees. These validate the protocol and adapter boundary; native client versions must also pass the opt-in [client validation runner](client-validation.md). GUI behavior and other releases still need separate checks. Follow [Claude's hook reference](https://code.claude.com/docs/en/hooks) and [MCP guide](https://code.claude.com/docs/en/mcp) when adapting the generated configuration.

Codex reads project settings only for trusted projects. Review `.codex/config.toml` and trust the repository through Codex before connecting. Approve Kith tools in your client as needed; unattended Codex rejects tools requiring approval even when its process exits zero. Generated settings preserve the client approval policy. Existing custom Kith TOML tables are preserved with a warning when capability forwarding needs review.

Setup creates client files that embed this machine's paths (`.mcp.json`, `.claude/settings.json`, `.cursor/*`, `.codex/config.toml`, `.agent/skills/kith/SKILL.md`). When it creates one from nothing it also lists it in the repository's own `.git/info/exclude` (never the shared `.gitignore`), so it stays out of `git status` and accidental commits; uninstall restores that file with the rest. Files that already existed or are tracked are never hidden, and `AGENTS.md` stays visible because it is meant to be reviewed and shared.

Generated Claude pre-hooks use `onFailure: "block"` so a missing executable, timeout or abnormal hook exit cannot silently permit an edit on clients supporting this field. Run init again to upgrade prior generated hooks. Validate your installed client version before relying on hook failure handling.


## Enforcement modes

```sh
kith init --only claude,cursor,git,agents --enforcement block --dry-run
kith init --only claude,cursor,git,agents --enforcement block
```

`block` is the default for optional hooks: conflicting native file writes are denied; unclaimed files are claimed before writes. Risky recognized Git commands are refused while they could replace a peer's shared checkout or shared refs. In an isolated worktree, `git update-ref` of `HEAD` or that worktree's own branch is allowed when no other active agent shares the worktree or the branch. In a shared checkout, a compare-and-swap `update-ref` of `HEAD` or the current branch is allowed only when it is a one-commit fast-forward of the caller's own files; shell variables in that shape are checked after the command and reverted when the check fails. Updates to another agent's branch, stdin batches, `git merge`, missing compare-and-swap values, and ref commands the guard cannot parse stay refused while a peer is genuinely active in that checkout or holds claims, locks, resources, or a worktree there. An idle registered session does not count, and `git merge-base` is not a merge. See [committing while other sessions are active](sessions-and-mutexes.md). `warn` permits policy conflicts and returns warnings; it never steals the peer's claim or attributes their file to the warning agent. `off` skips claim/risky-command enforcement. All modes still require valid session ownership and contained file paths. This switch affects hooks, not MCP/CLI ownership, locks or integration checks. Rerun init with a different mode to update recognized Kith hooks without duplicating them or deleting unrelated hooks.

Cursor's native `preToolUse`/`postToolUse` adapter handles `Shell`, `Write` and `Delete` matcher payloads, returns Cursor permission/context JSON, and sets `failClosed:true` on pre-hooks. The generated Claude pre-hook uses `onFailure:"block"`. These fields depend on client versions; see [Cursor's hook reference](https://cursor.com/docs/hooks), [Claude's hook reference](https://code.claude.com/docs/en/hooks), and the [validation matrix](client-validation.md). A pattern-based shell guard cannot parse every shell program or prevent bypasses. Worktrees remain the recommended default.

## Diagnose and undo setup

`kith doctor /absolute/checkout` checks Node/Git versions, supported platform, project and global MCP launcher files, recorded session environment, guard failure policy and worktree health. It recognizes global setup before the first task creates project state; a missing database is distinct from damaged state. It also reports a stale `state.db-wal`: the main file is healthy, but replaying the WAL regresses the fencing counter or fails integrity. `kith repair` copies a backup and moves that WAL aside without deleting it. Missing launcher files and connections pinned to a different checkout require setup review. It does not execute configured hooks, establish project trust, authenticate clients or prove that a supplied token is valid. Native Windows is reported limited: MCP coordination is tested, while supervised mutex commands and shell hooks require macOS/Linux or WSL. A missing/broken check exits nonzero and leaves configuration and state untouched. `kith doctor` does not move the WAL; `kith repair` does, and only after the backup.

Before writing selected client files, init persists private original-byte/mode backups in the shared coordination directory's `setup/` subdirectory. Each checkout has its own ledger. An exclusive `setup.lock` serializes cooperative setup/uninstall. A partial write can leave configuration requiring review; original backups remain available. Stop clients and inspect a stale lock before removing it manually. Never delete the ledger as routine cleanup.

```sh
kith uninstall --dry-run
kith uninstall
```

Uninstall restores the exact original bytes/permissions or deletes files created by tracked setup **only while their contents and permissions still match Kith's recorded write**. Edited files are preserved and listed in `needsReview` (nonzero exit); review/remove their Kith entries manually. State, worktrees, recovery copies and the `.coord/` ignore rule are retained. Empty directories can remain. Files installed by versions predating setup tracking are not guessed at or removed: a later init can record only the state it actually observed. Damaged or redirected backup metadata is refused before configuration restoration. This is reversible configuration cleanup, not a project/worktree deletion command.


## Registry installation

The package is `kith-coord`, and its binary remains `kith`. Install it persistently (`npm install --global kith-coord@0.2.6`) before `kith init`, because generated configurations launch `kith` on PATH. Invoking init through npx alone does not create that persistent executable.

An MCP client can instead use a pinned registry launcher without a global install:

```json
{"mcpServers":{"kith":{"command":"npx","args":["--yes","--package","kith-coord@0.2.6","kith","mcp","--repo","/absolute/checkout"]}}}
```

Use a version you have verified; the unrelated npm package named `kith` is not Kith's distribution. Hook commands still need their configured executable to remain available. The clean-package smoke check exercises the installed binary, library, supervised worker and actual MCP discovery/status in a separate consumer.


## Native Windows setup

Version 0.1.1 generates MCP configuration using the current absolute Node executable and built CLI path, avoiding `.cmd` launcher/shell quoting. Use `kith init --mcp-only` and review the generated paths; rerun setup if the Node/Kith installation moves. Native Windows setup refuses shell hooks and shims before configuration writes. Supervised mutex commands are also refused. Use WSL for those full workflows. The `npx` example above is a POSIX launcher; do not assume a native Windows client can spawn `npx.cmd` directly. See [platform proof and limits](client-validation.md#native-windows).


## Configure detected local clients

From 0.1.7, `npx --yes --package kith-coord@0.2.6 kith setup /absolute/checkout` is the single setup path. Versions through 0.1.6 need a persistent npm installation first. Setup retains the exact bundled runtime under `~/.local/share/kith/runtimes/`, validates actual MCP discovery without selecting a repository, configures supported detected clients and adds marked project guidance. Clearing the original npx cache does not break its launcher. Repeat setup reuses identical content. `kith install` removes retained runtimes under `~/.local/share/kith/runtimes/` that no live hook, MCP entry, or login agent still names, and keeps a runtime any of those configs still point at. A damaged selected runtime is refused rather than overwritten. Custom launchers remain custom. `kith doctor` fails when one of those configs points at a different Kith version than the CLI you just ran, and tells you to run `kith install`.

**From 0.1.8,** `kith install` is the single onboarding command and `kith setup` remains an alias. Both retain the runtime above, and on macOS they open read-only Radar and register a login LaunchAgent (`dev.kith.radar`) unless `--no-radar` or `--no-autostart` is passed. Repeating setup keeps an existing view and its selected workspace; use its **Switch Workspace** menu to change projects. `--dry-run` previews without launching. Linux and Windows skip the menu-bar view and use `kith watch`. Radar makes no model calls. A Radar startup failure is reported with a nonzero exit while preserving completed client setup; rerun after resolving the error. `kith uninstall` removes the LaunchAgent, global hooks and global MCP entries it recorded.

Retained runtimes are not automatically deleted by uninstall because existing or edited client configurations may still reference them. Global setup outside a Git checkout does not create one whole-machine coordination database. Project guidance joins the existing original-byte setup ledger. An older project schema is refused before changing clients: stop all coordinators and follow the upgrade procedure first.


`kith setup --dry-run` previews configuration for detected existing clients; omit `--dry-run` to apply it. It works from HOME without creating a project database there. Global Claude Desktop, Claude Code, Codex and Antigravity entries use this installation's Node and CLI paths and can select a different Git repository on each MCP call. No disk-wide scan or shared current-project switch is involved. Clients started inside a Git checkout use that checkout by default. Desktop clients started at `/` or HOME connect without opening a coordinator; their agent supplies an absolute `repository` path for the task.

Run `kith setup /absolute/checkout` inside a project to configure its Cursor entry as well. Project entries and explicit `mcp --repo /absolute/checkout` remain pinned to that checkout. Existing hooks and approval settings are untouched. Custom Kith transports or wrappers that cannot be safely recognized are preserved and reported for manual review, with a nonzero exit. Detection/configuration is not proof that a particular GUI client connected; restart or reconnect that client after setup and check its server status. VS Code is not an automatic setup adapter.

Project configuration uses the existing checkout setup ledger. Global client files use a private `~/.coord/setup/` ledger: `kith uninstall --repo "$HOME" --dry-run` previews restoring those unchanged writes. As with project uninstall, edited files and backups are retained. Configuration already overwritten by older untracked setup cannot be reconstructed; recover an earlier copy manually. All selected configuration is parsed and checked before writes, and backups precede each write. A partial setup can still require manual review; rerunning does not discard recovery material.

Generated launchers use absolute paths from the current installation. Rerun setup after moving Node or Kith. MCP connections retain capabilities as usual; setup neither creates a session nor changes ownership rules.
