# Roadmap

The product gate is a developer completing a real task with cooperating agents: connect, claim, edit separate worktrees, coordinate shared resources, verify/integrate, and recover without losing unfinished work.

## Keep the core small

MCP is the default agent interface. Keep one shared ownership ledger per Git common directory, capability-owned sessions, renewable command exclusion, conservative Git integration and retained-work recovery. Global connections select a repository per task. CLI inspection, the optional menu and editor adapters expose the same core; they do not become fleet controllers. Preserve existing client configuration and review gates.

## Current delivery gates

1. **Truthful observations.** Missing/future file times must not appear as fresh activity. Differing dirty copies, recorded ownership, unavailable scans and verified merge results remain distinct. No writer attribution or compatibility guarantee from polling.
2. **One onboarding journey.** Explain global setup versus project init once; diagnose both without writes. Configuration is not connection or ownership. Keep MCP-only use free of manual capability exports and preserve custom entries/hooks/permissions.
3. **Actual workflow completion.** Use current Kith fixes as real project work through scoped claims, isolated edits, normal verification and integration. Record native client versions separately from MCP fixtures. Validate failure/repair/retry and preserved target bytes; internal checks are not external adoption.
4. **Followable recovery.** Exercise disconnect, expiry, failed checks, partial setup, interrupted migration and damaged-state refusal. Preserve worktrees and matching stopped database/sidecars; no automatic repair, forced claim release or deletion of `.coord`.
5. **Exact release evidence.** Require all six Linux/macOS and both Windows jobs on the candidate, including any editor checks, plus the exact packed-package consumer. Verify registry bytes and tag workflows after publication. Maintain versioned client evidence and honest platform limits.

Published 0.1.7 / protocol 1.5 is on npm, including durable setup and compact MCP replies. Kith 0.1.8 advances the additive protocol to 1.6 (handoffs, the brief, workflow mode, lease receipts and quieter status) and keeps storage schema 3, with an optional handoffs table that older binaries ignore. Each candidate must pass its own combined core/platform, bundled-server and clean-install gates before publication; a green prior release does not certify a new branch.

0.2.0 registers a linked worktree an agent already has (Claude Code's `.claude/worktrees/<name>` layout first, and any other `git worktree list` entry) instead of always creating one. 0.2.1 keeps that protocol and schema and hardens crash recovery, staging, and fail-closed checks. 0.2.2 keeps that protocol and schema and fixes process-identity checks and shadow-index paths. 0.2.3 keeps that protocol and schema. `-h` and subcommand `--help` print that command's usage instead of running it. 0.2.4 keeps that protocol and schema and stops an idle desktop session from blocking `git merge`. 0.2.5 keeps that protocol and schema and stops conflict checks from leaving `kith-observe-*` temp directories behind. 0.2.6 keeps that protocol and schema. A stale WAL no longer blocks every shell hook, and `kith repair` moves that WAL aside without deleting it. Publish that package from the merged release commit; a green pull request is not a registry release.

Unreleased 0.3.0 keeps protocol 1.6.0 and storage schema 3, adding lazy-split CLI startup, `kith audit` and `kith events`, subagent scopes, automatic cloud-sync state isolation, `kith repair --dry-run` / `--force`, automatic `.env` carryover on Kith-created worktrees, automatic `HEAD` drift notices in hooks, the native editor Webview sidebar, and the folded-K macOS menu bar.

## Deferred

No new dashboard, fleet spawning, model router, automatic merges, semantic scoring, writer-PID attribution, whole-Mac crawler or new adapters are planned in this reliability pass. Prioritize concrete blocked workflows over feature requests. Actual external task completion remains a separate product-validation gate.
