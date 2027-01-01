package gitops

import (
	"math/rand/v2"
	"testing"
)

func TestGuardBlocksCommandsThatLosePeerWork(t *testing.T) {
	for _, c := range []string{
		"git stash", "git stash push -m x", "git stash -u", "git stash drop", "git stash clear",
		"git reset --hard", "git reset --quiet --hard", "git reset HEAD~1 --hard", "git reset \\\n --hard",
		"git clean -fd", "git clean -d -f", "git clean --force",
		"git checkout -f main", "git checkout main", "git checkout -- .", "git checkout HEAD src/a.go", "git checkout -b x origin/main",
		"git switch other", "git switch --discard-changes main",
		"git restore src/a.go", "git restore .", "git restore --staged --worktree src",
		"git add -A", "git add .", "git add ./", "git add -u", "git add -v -A", "git add *", "git add :/",
		"git merge feature", "git rebase main", "git pull --rebase", "git branch -D x",
		"git commit -am x", "git commit", "cd src && git commit -m x", "git -C . -c a.b=c commit -m x", "/usr/bin/git commit -m x",
		"FOO=1 git commit -m x", "sudo git reset --hard", "env A=b git reset --hard", "if true; then git reset --hard; fi",
		"bash -c 'git reset --hard'", "bash -lc \"git stash\"", "eval 'git reset --hard'", "echo $(git reset --hard)", "echo \"$(git stash)\"", "echo `git stash`",
		"(git reset --hard)", "git status 2>&1; git stash 2>/dev/null", "bash <<EOF\ngit reset --hard\nEOF", "cat <<EOF\nhi\nEOF\ngit reset --hard",
		"git status # fine\ngit stash", "git commit -m \"$(cat <<'EOF'\nmsg (one)\nEOF\n)\"",
		// Crafted bypasses: GIT_INDEX_FILE= outside the git command itself, or option values masquerading as safe flags.
		"echo GIT_INDEX_FILE= && git commit -m x",
		"git commit -m GIT_INDEX_FILE=foo",
		"GIT_INDEX_FILE= git commit -m x",
		"git commit -m --dry-run",
		"git commit -m --help",
		"git commit -am --dry-run",
		"git clean -f -e -n",
		"git clean -f -en",
		"git clean -f -e --dry-run",
		"git clean -f -e --help",
		"git stash push -m --help",
		"git merge -m --help feature",
		"git restore -sStash src/a.go",
		"git checkout -b --force main",
		"git checkout --orphan empty",
		"git pull --rebase -o --rebase=false",
	} {
		if ok, _ := CheckSharedBashSafety(c, true, false, "s", ""); ok {
			t.Errorf("allowed %q", c)
		}
	}
}

func TestGuardAllowsHarmlessCommands(t *testing.T) {
	for _, c := range []string{
		"git log --grep commit", "git show commit", "git log --oneline # git commit", "grep -rn 'git commit' docs", "echo \"use git commit\"",
		"git diff -- src/a.go", "git diff commit.go", "git status", "git config commit.gpgsign false", "git help rebase", "git log --format=%H commit.go",
		"git add src/a.go", "git add .gitignore", "git stash list", "git restore --staged src/a.go", "git clean -nfd", "git checkout -b mine", "git switch -c mine",
		"git merge-base a b", "git log --merges", "git pull --ff-only", "git reset -q HEAD -- a.go", "git commit --dry-run",
		"kith commit -m 'git commit fix'", "kith commit -m \"$(cat <<'EOF'\ngit commit and git reset --hard\nEOF\n)\"",
		"cat > notes.md <<'EOF'\ngit reset --hard\nEOF", "GIT_INDEX_FILE=/tmp/i git commit -m x", "env GIT_INDEX_FILE=/tmp/i git commit -m x", "go test ./... && echo done",
	} {
		if ok, why := CheckSharedBashSafety(c, true, false, "s", ""); !ok {
			t.Errorf("blocked %q: %s", c, why)
		}
	}
}

func TestGuardSurvivesMalformedInput(t *testing.T) {
	const alphabet = "git commit reset --hard '\"`$()<>|&;#\\\nEOF-<<"
	r := rand.New(rand.NewPCG(1, 2))
	for range 50000 {
		b := make([]byte, r.IntN(60))
		for j := range b {
			b[j] = alphabet[r.IntN(len(alphabet))]
		}
		CheckSharedBashSafety(string(b), true, false, "s", "")
	}
}
