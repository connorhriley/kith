# Second Kith CLI recording: overlapping claims, a worktree, and a verified merge.
#
# From the repository root, after `pnpm build`, with vhs, ttyd, ffmpeg, git,
# node, and jq. Uses `dist/cli/index.js` from this checkout, or `kith` on PATH:
#   vhs docs/demo/demo.tape
#
# Commands and flags checked against docs/usage.md:
#   kith begin --agent <id> --scope <g> --worktree
#   kith complete --agent <id> --verify <cmd>
#   git log --oneline -3
# Hidden setup (docs/demo/prepare.sh) adds --owner-pid, --client and --title,
# saves the session token off-screen so complete can authorize, edits the
# worktree after the first claim, and prints one line from the JSON (begin and
# complete have no TTY human format). Session tokens are never printed.

Output docs/demo/demo.gif

Require node
Require git
Require jq

Set Shell "bash"
Set FontFamily "JetBrains Mono"
Set FontSize 20
Set LineHeight 1.2
Set Width 1280
Set Height 760
Set Padding 28
Set Theme "Catppuccin Mocha"
Set TypingSpeed 50ms
Set Framerate 20
Set WindowBar Colorful

Hide
Type "source docs/demo/prepare.sh"
Enter
Type "clear"
Enter
Show

Type "# agent auth"
Enter
Type "kith begin --agent auth --scope src/auth.mjs --worktree"
Enter
Sleep 1.6s

Type "# agent billing"
Enter
Type "kith begin --agent billing --scope src/auth.mjs --worktree"
Enter
Sleep 2.4s

Type "# agent auth"
Enter
Type "kith complete --agent auth --verify 'node --check src/auth.mjs'"
Enter
Sleep 2.6s

Type "git log --oneline -3"
Enter
Sleep 8s
