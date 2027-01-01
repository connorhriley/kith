# Verification & Test Matrix

Kith verifies every core package, module, native macOS surface, editor extension, and release manifest automatically in CI (`.github/workflows/ci.yml`) and locally via `make check`.

## Automated verification commands

| Layer | Command | What it verifies |
| --- | --- | --- |
| **Go formatting & static analysis** | `make fmt-check && go vet ./...` | Zero unformatted files, clean static checks across `cmd/kith`, `cmd/kith-fleet`, and all `internal/*` packages |
| **Go unit, concurrency & race suite** | `go test -race ./...` | Engine locking, `ReapExpired` live-lock extension, explicit worktree isolation, daemon socket permissions/peer UID/shutdown teardown, SQLite store rejoin & per-repo event pruning, MCP per-repo sessions & EOF cleanup, glob DoS bounds, Bash guard bypasses, `.worktreeinclude` reflinks & SHA-256 hook trust, `kith merge` detached-child verification & `--squash`/`--rebase`/`--cleanup`, and Fleet scope-aware dispatch scheduler |
| **Cross-platform static builds** | `make cross` | Compiles static `kith` and `kith-fleet` binaries for `darwin/arm64`, `darwin/amd64`, `linux/amd64`, and `linux/arm64` |
| **macOS menu bar and Fleet window** | `make menubar` | Universal (`arm64` + `x86_64`) compilation of `RadarProcess.swift`, `ClientIcons.swift`, `FleetHUD.swift`, and `main.swift`, ad-hoc signing, and `tests/menubar/main.swift` (daemon payload adaptation, AppleScript `argv` isolation, instance locking) |
| **VS Code / Cursor extension** | `make editor` | TypeScript strict typecheck, bundle build, automated daemon-backed tests, and `artifacts/kith-editor.vsix` packaging |
| **Release & packaging manifests** | `npm run release:check` | Synchronized version across `package.json`, `internal/version/version.go`, `extensions/editor/package.json`, `plugins/kith/.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json`, `packaging/homebrew/kith.rb`, `server.json`, and `CHANGELOG.md` |

## Pre-commit hook

Enable the bundled local guardrails once per clone:

```sh
git config core.hooksPath .githooks
```

This runs `gofmt`, `git diff --cached --check`, `go vet ./...`, and `node scripts/check-release-manifest.mjs` before every commit.
