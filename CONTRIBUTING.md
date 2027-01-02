# Contributing to Kith

Kith coordinates other people's uncommitted work. Preserving that work comes before convenience, automatic recovery, or speed claims.

## Development

Requirements:

- Go 1.27.5 (matches `go.mod`)
- Git 2.38+
- Node.js 20+ (used for the VS Code / Cursor editor extension and build/check scripts)
- macOS with Xcode Command Line Tools (`swiftc`, `lipo`, `codesign`) if working on `src/menubar/`

Common commands:

```sh
make build          # Build ./bin/kith
make build-fleet    # Build ./bin/kith-fleet, the Kith Fleet module
make test           # Run go vet ./... and go test -race ./...
make fmt-check      # Verify gofmt formatting
make menubar        # Build and test native macOS menu bar (macOS only)
make editor         # Typecheck, bundle, test, and package extensions/editor
make check          # Full local verification (fmt, vet, race tests, editor, scripts, manifests)
```

Equivalent npm scripts are defined in `package.json` (`npm run build`, `npm run test`, `npm run fmt:check`, `npm run check`, `npm run build:menubar`, `npm run test:menubar`, `npm run editor:check`, `npm run release:check`).

For the editor extension workspace:

```sh
npm --prefix extensions/editor ci --ignore-scripts
npm --prefix extensions/editor run check
npm --prefix extensions/editor run package
```

### Pre-commit hook

Enable the repository pre-commit hook once per clone to run `gofmt`, `git diff --cached --check`, `go vet ./...`, and `node scripts/check-release-manifest.mjs` automatically before each commit:

```sh
git config core.hooksPath .githooks
```

## Where to start

| Area | Start here | Useful contribution |
| --- | --- | --- |
| CLI & hooks | `cmd/kith/`, `internal/hook/`, `internal/install/` | Reproducible hook payload edge cases, install/uninstall/doctor checks |
| Coordination engine & daemon | `internal/engine/`, `internal/daemon/`, `internal/store/` | Races, session lifecycle, lock matching, SQLite durability |
| Git isolation & merges | `internal/gitops/`, `internal/worktree/`, `internal/merge/` | Fixtures preserving uncommitted work after failed operations |
| MCP server | `internal/mcp/server.go` | Tool schema clarity, contention signaling, client compatibility |
| Editor extension | `extensions/editor/src/`, `extensions/editor/test/` | Accessibility, diagnostics, workspace safety, daemon RPC integration |
| macOS menu bar | `src/menubar/`, `tests/menubar/` | UI responsiveness, daemon push handling, notification behavior |

For a first contribution, prefer a small reproduction or documentation fix over changes to locking or recovery semantics. Discuss larger changes in an issue before implementing them.

## Proposing changes

Open a focused issue or pull request describing the concrete problem, current behavior, desired behavior, and a reproducible example. For bugs, include OS, Go/Git versions, relevant commands, and redacted diagnostics. Never attach secrets or a live `~/.local/share/kith/state.db`.

Keep pull requests small enough to review. Add regression coverage for data loss, races, security boundaries, lifecycle changes, and failure paths. Tests should assert outcomes (such as preserved bytes, rejected escapes, or unique lock owners) rather than mirror implementation details.

Run `make check` (plus `make menubar` on macOS) before opening a PR. Do not claim a latency, security property, or compatibility guarantee without reproducible evidence.

## Releasing

Releases are cut by merging the release commit to `main` and pushing a `vX.Y.Z` tag. See [RELEASING.md](RELEASING.md) for version sync locations, manifest checks (`npm run release:check`), SLSA build provenance, npm trusted publishing, MCP Registry publishing, and editor marketplace setup.

Report security issues through [private vulnerability reporting](https://github.com/connorhriley/kith/security/advisories/new), as described in [SECURITY.md](SECURITY.md).
