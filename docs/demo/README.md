# Re-render the demo

`demo.gif` records the built CLI. `auth` claims `src/auth.mjs` in a worktree, `billing` is refused the same file, `auth` merges after `node --check`, and `git log` shows that commit.

From the repository root, install [VHS](https://github.com/charmbracelet/vhs) from its GitHub release binary, plus ttyd and ffmpeg. Git, Node, and jq are required too. Build this checkout, then render:

```sh
pnpm install
pnpm build
vhs docs/demo/demo.tape
```

That writes `docs/demo/demo.gif`. When `dist/cli/index.js` exists, the tape runs it with `node`. Otherwise it uses `kith` on `PATH`.

`prepare.sh` is sourced by the tape and is not meant to be executed on its own. The wrapper has to stay in that shell. It creates `/tmp/shop`, adds `--owner-pid`, `--client`, and `--title`, keeps the session token off screen, edits the auth worktree, and prints one line from the JSON with `claim.jq` and `complete.jq` in this directory.
