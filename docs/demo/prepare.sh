# shellcheck shell=bash
# Sourced from the repository root by docs/demo/demo.tape.
# Prepares /tmp/shop and wraps `kith begin` / `kith complete` so typed commands
# stay short and session tokens are never printed.
# Do not execute this file on its own: the wrapper has to stay in the tape's shell.
#
# Uses `node dist/cli/index.js` from this checkout when that build exists,
# otherwise `kith` on PATH. claim.jq and complete.jq live next to this file.

DEMO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$DEMO_DIR/../.." && pwd)"

if [[ -f "$REPO_ROOT/dist/cli/index.js" ]]; then
  KITH_CLI="$REPO_ROOT/dist/cli/index.js"
elif command -v kith >/dev/null 2>&1; then
  KITH_CLI="$(command -v kith)"
else
  echo "Need a built Kith CLI (dist/cli/index.js) or kith on PATH" >&2
  if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
    return 1
  fi
  exit 1
fi

mkdir -p /tmp/kith-bin /tmp/kith-demo-tokens
chmod 700 /tmp/kith-demo-tokens
if [[ -x "$KITH_CLI" && "$KITH_CLI" != *.js ]]; then
  ln -sfn "$KITH_CLI" /tmp/kith-bin/kith-real
else
  cat > /tmp/kith-bin/kith-real << INNER
#!/bin/sh
exec node "$KITH_CLI" "\$@"
INNER
  chmod +x /tmp/kith-bin/kith-real
fi
export PATH="/tmp/kith-bin:$PATH"

unset PROMPT_COMMAND
PS1='shop $ '
export COLUMNS=120

cd /tmp || return
rm -rf shop
mkdir shop
cd shop || return
git init -q -b main
git config user.email "demo@kith.local"
git config user.name "Kith demo"
mkdir -p src
printf '%s\n' 'export function login() { return false; }' > src/auth.mjs
printf '%s\n' 'export function charge() { return 0; }' > src/billing.mjs
printf '%s\n' '.coord/' > .gitignore
git add .
git commit -q -m "Initial modules"
# Default mode is already worktrees; an explicit set keeps the tape reproducible.
kith-real mode worktrees >/dev/null

kith() {
  if [[ "${1:-}" == begin ]]; then
    shift
    local agent="" scope="" title="Active work" client="cli"
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --agent) agent=$2; shift 2 ;;
        --scope) scope=$2; shift 2 ;;
        --title) title=$2; shift 2 ;;
        --worktree) shift ;;
        *) shift ;;
      esac
    done
    case "$agent" in
      auth) title="Add a login check"; client="claude-code" ;;
      billing) title="Change the login check"; client="cursor" ;;
    esac
    local raw
    raw=$(mktemp /tmp/kith-demo-tokens/begin.XXXXXX)
    command kith-real begin --agent "$agent" --client "$client" --owner-pid "$$" --title "$title" --scope "$scope" --worktree \
      >"$raw"
    local st=$?
    jq -r '.sessionToken // empty' "$raw" > "/tmp/kith-demo-tokens/$agent"
    jq -r -f "$DEMO_DIR/claim.jq" "$raw"
    rm -f "$raw"
    # Off-screen edit in the new worktree so complete has something to merge.
    if [[ $st -eq 0 && "$agent" == auth && -d .coord/worktrees/auth ]]; then
      printf '%s\n' 'export function login() { return true; }' > .coord/worktrees/auth/src/auth.mjs
    fi
    return "$st"
  fi
  if [[ "${1:-}" == complete ]]; then
    shift
    local agent="" verify=""
    local -a rest=()
    while [[ $# -gt 0 ]]; do
      case "$1" in
        --agent) agent=$2; shift 2 ;;
        --verify) verify=$2; shift 2 ;;
        *) rest+=("$1"); shift ;;
      esac
    done
    if [[ -z "${KITH_SESSION_TOKEN:-}" && -f "/tmp/kith-demo-tokens/$agent" ]]; then
      export KITH_AGENT_ID="$agent"
      export KITH_SESSION_TOKEN
      KITH_SESSION_TOKEN=$(cat "/tmp/kith-demo-tokens/$agent")
    fi
    local raw
    raw=$(mktemp /tmp/kith-demo-tokens/complete.XXXXXX)
    command kith-real complete --agent "$agent" --verify "$verify" "${rest[@]}" >"$raw" 2>/dev/null
    local st=$?
    jq -r -f "$DEMO_DIR/complete.jq" "$raw"
    rm -f "$raw"
    unset KITH_SESSION_TOKEN KITH_AGENT_ID
    return "$st"
  fi
  command kith-real "$@"
}
