# Releasing Kith

Pushing a `vX.Y.Z` tag runs [`.github/workflows/release.yml`](.github/workflows/release.yml) on that commit. `main` is protected: merge the release commit first, then tag the merge commit.

The tag must point at a commit that contains `.github/workflows/release.yml`. GitHub runs the workflow from the tagged commit.

## Cut a release

1. Keep versions synchronized across all release manifests. Set the same `X.Y.Z` in:
   - `package.json` (`version`)
   - `internal/version/version.go` (`Version`)
   - `extensions/editor/package.json` (`version`)
   - `plugins/kith/.claude-plugin/plugin.json` (`version`)
   - `.claude-plugin/marketplace.json` (`plugins[0].version`)
   - `gemini-extension.json` (`version`)
   - `.cursor-plugin/plugin.json` (`version`)
   - `packaging/homebrew/kith.rb` (`version`)
   - `server.json` (`version` and `packages[0].version`)
   - A new `## X.Y.Z (YYYY-MM-DD)` section at the top of `CHANGELOG.md`
2. Verify locally before merging:

```sh
make check
make menubar        # on macOS
npm run release:check
```

   To try pull requests against GitHub as well, make a private throwaway repository called `kith-pr-test` with a `check.sh` and a workflow that runs it on pull requests. `KITH_LIVE_PR_REPO=you/kith-pr-test go test ./internal/fleet -run TestLivePullRequest -v` then takes one pull request from a failing check to merged.

3. Merge to `main` and verify pull-request CI (`go-test (ubuntu-latest)` and `go-test (macos-latest)` in `.github/workflows/ci.yml`, plus CodeQL).
4. Tag the merge commit and push the tag:

```sh
git checkout main
git pull
git tag vX.Y.Z
git push origin vX.Y.Z
```

You can also run the Release workflow manually with **Use workflow from** set to that tag. Any other ref fails `scripts/check-release-manifest.mjs` before publishing.

## What the release workflow does

1. **Verify (`verify`)**: Runs `KITH_REQUIRE_RELEASE_TAG=1 node scripts/check-release-manifest.mjs` to validate the tag, synchronized versions across Go/npm/editor/Claude plugin/Homebrew/`server.json`, and non-empty `CHANGELOG.md` notes.
2. **CI (`ci`)**: Calls `.github/workflows/ci.yml` (Go formatting check, `go vet`, `go test -race ./...` on Linux and macOS, 4-target static Go cross-compile, native universal macOS menu bar build/test, and VS Code/Cursor extension check & VSIX packaging).
3. **Build and attest (`build-portable`, `build-menubar`, `build-artifacts`)**: On Linux, cross-compiles static Go binaries (`kith-*` and `kith-fleet-*` for `darwin/arm64`, `darwin/amd64`, `linux/amd64`, `linux/arm64`) and packages `kith-editor.vsix`. On macOS, builds universal `kith-menubar`. A last job, the only one allowed to sign, generates `SHA256SUMS.txt`, and publishes SLSA build provenance attestations via `actions/attest-build-provenance`.
4. **GitHub Release (`github-release`)**: Creates or updates the GitHub release using the matching `CHANGELOG.md` section and uploads all binaries, `kith-editor.vsix`, and `SHA256SUMS.txt`.
5. **npm (`publish-npm`)**: Publishes the thin zero-dependency `kith-coord` npm launcher with OIDC trusted publishing (`npm publish --provenance --access public`, with the npm that ships with Node 24) unless `kith-coord@X.Y.Z` is already live on npm. No `NPM_TOKEN` is used.
6. **MCP Registry (`mcp-registry`)**: Waits for `kith-coord@X.Y.Z` to appear on npm, verifies `mcp-publisher` by SHA-256, and publishes `server.json` via GitHub OIDC. If only this step fails, fix `server.json` on `main` and run the **MCP Registry** workflow by hand.
7. **Editor Marketplaces (`editor`)**: Publishes `artifacts/kith-editor.vsix` to VS Code Marketplace and Open VSX (using `@vscode/vsce` and `ovsx`, both pinned by the lockfile in `extensions/editor`) when `VSCE_PAT` / `OVSX_PAT` secrets are configured.

After the GitHub Release finishes, update `connorhriley/homebrew-tap` (`Formula/kith.rb`) with the release's `SHA256SUMS.txt` digests. Test it with `brew install` before you push it.

## One-time npm trusted publisher

On npmjs.com, open **kith-coord → Settings → Trusted Publisher**, choose **GitHub Actions**, and enter:

| Field | Value |
| --- | --- |
| Organization or user | `connorhriley` |
| Repository | `kith` |
| Workflow filename | `release.yml` |
| Environment name | `release` |

All four values are case-sensitive. Ensure **Allowed actions** enables direct `npm publish`. After the first trusted publish succeeds, keep **Publishing access** set to require 2FA and disallow legacy tokens.

## GitHub environment and optional secrets

Publishing jobs use the `release` GitHub environment. Leave required reviewers unset for unattended tag releases.

| Secret | Registry |
| --- | --- |
| `VSCE_PAT` | VS Code Marketplace, publisher `kith-coord` |
| `OVSX_PAT` | Open VSX, namespace `kith-coord` |

When either secret is absent, its publish step is skipped cleanly.
