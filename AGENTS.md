# Working on Kith

Kith looks after other people's uncommitted work. Keeping that work safe comes before everything else.

## Check your change

```sh
make test       # go vet and all Go tests, with the race detector
make editor     # the VS Code and Cursor extension: types, build, tests, package
make menubar    # the macOS app: build and tests (macOS only)
make check      # everything CI runs on Linux, including formatting and release files
```

For one package: `go test -race ./internal/engine -run TestName`.

## Keep in mind

- `make install` replaces the Kith that is running on this machine. Run it only when asked.
- Don't test against the running daemon. Point `KITH_STATE_DIR` and `KITH_SOCKET` at a temporary folder.
- `internal/engine` holds its lock only for memory. Write a session that was copied under the lock with `cloneSessionRecord`, and a lock with `saveLock`, so a late write can't undo a newer one.
- Hooks must let the agent carry on when Kith itself fails. Only a real conflict blocks.
- A change to a tool, command or flag also needs `docs/`, `docs/protocol/tools.v1.json` and `CHANGELOG.md`.

See [CONTRIBUTING.md](CONTRIBUTING.md) for where things live.
