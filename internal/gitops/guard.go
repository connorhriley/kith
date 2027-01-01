package gitops

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// CheckSharedBashSafety catches git commands that would clobber sibling agents in a shared
// checkout. Returns (safe, reason). It reads the command's words, so text that only mentions a
// git command (a search, a commit message, a heredoc) is left alone.
//
// root is the checkout, used to tell whether an absolute path a command writes to is inside it.
func CheckSharedBashSafety(command string, hasPeers bool, inIsolatedWorktree bool, sessionID, root string) (bool, string) {
	if inIsolatedWorktree || !hasPeers || strings.TrimSpace(command) == "" {
		return true, ""
	}
	for _, words := range shellCommands(command, 0) {
		sub, args, ownIndex := gitSubcommand(words)
		if sub == "" || (sub == "commit" && ownIndex) {
			continue
		}
		args.writes = slices.DeleteFunc(args.writes, func(p string) bool { return !insideCheckout(p, root) })
		if reason := gitRisk(sub, args); reason != "" {
			if sub == "add" || sub == "commit" {
				reason += fmt.Sprintf(" Commit only your files with: kith commit --session %s -m \"<message>\"", sessionID)
			}
			return false, reason
		}
	}
	return true, ""
}

type gitArgs struct {
	flags  []string
	paths  []string
	writes []string // files its output goes to
}

// writeMark starts a word that stands for a file the command's output is written to. A shell word can't contain it.
const writeMark = "\x00>"

// insideCheckout reports whether a path typed in a command is in the checkout. Relative paths are taken to be.
func insideCheckout(p, root string) bool {
	if p == "" || strings.HasPrefix(p, "~") || strings.HasPrefix(p, "$") {
		return false
	}
	if !filepath.IsAbs(p) {
		return !strings.HasPrefix(filepath.Clean(p), "..")
	}
	if root == "" {
		return false
	}
	p = filepath.Clean(p)
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		p = filepath.Join(dir, filepath.Base(p))
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func (a gitArgs) has(names ...string) bool {
	for _, f := range a.flags {
		for _, n := range names {
			if f == n || strings.HasPrefix(f, n+"=") {
				return true
			}
		}
	}
	return false
}

func gitRisk(sub string, a gitArgs) string {
	const tail = " is blocked in a shared checkout while sibling sessions are active."
	if a.has("--help") {
		return ""
	}
	switch sub {
	case "show", "cat-file":
		// Restores an old version over whatever is in the file now, like git restore.
		if len(a.writes) > 0 {
			return fmt.Sprintf("git %s over %s%s Write it outside the checkout instead, such as in /tmp.", sub, a.writes[0], tail)
		}
	case "reset":
		if a.has("--hard", "--merge", "--keep") {
			return "git reset --hard" + tail
		}
	case "clean":
		if a.has("-f", "--force") && !a.has("-n", "--dry-run") {
			return "git clean -f" + tail
		}
	case "checkout":
		// Creating a branch at HEAD changes no files. Everything else replaces them.
		if a.has("-b") && !a.has("-f", "--force", "--orphan") && len(a.paths) == 0 {
			return ""
		}
		if len(a.paths) > 0 || a.has("-f", "--force", "-B", "--orphan") {
			return "git checkout" + tail
		}
	case "switch":
		if a.has("-c", "--create") && !a.has("-f", "--force", "--discard-changes", "--orphan") && len(a.paths) == 0 {
			return ""
		}
		return "git switch" + tail
	case "restore":
		if !a.has("--staged", "-S") || a.has("--worktree", "-W") {
			return "git restore" + tail
		}
	case "stash":
		if len(a.paths) > 0 {
			switch a.paths[0] {
			case "list", "show", "create", "store", "apply", "pop":
				return ""
			}
		}
		return "git stash" + tail
	case "rebase":
		if !a.has("--show-current-patch") {
			return "git rebase" + tail
		}
	case "pull":
		if a.has("--rebase", "-r") && !a.has("--rebase=false") {
			return "git pull --rebase" + tail
		}
	case "merge":
		return "git merge" + tail
	case "branch":
		if a.has("-D") || (a.has("-d", "--delete") && a.has("-f", "--force")) {
			return "git branch -D" + tail
		}
	case "add":
		if a.has("-A", "--all", "-u", "--update") {
			return "Staging the entire shared tree is blocked while sibling sessions are active."
		}
		for _, p := range a.paths {
			switch strings.TrimSuffix(p, "/") {
			case ".", "*", ":", "":
				return "Staging the entire shared tree is blocked while sibling sessions are active."
			}
		}
	case "commit":
		if !a.has("--dry-run") {
			return "Direct git commit on the shared index risks sweeping in sibling edits."
		}
	}
	return ""
}

var shellNames = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

var shellPrefixes = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true, "{": true,
	"coproc": true,
}

var wrapperCommands = map[string]bool{
	"sudo": true, "env": true, "command": true, "exec": true, "nohup": true, "nice": true, "time": true,
	"timeout": true, "xargs": true, "stdbuf": true, "doas": true, "setsid": true, "caffeinate": true, "builtin": true,
	"ionice": true, "chrt": true, "taskset": true, "flock": true, "watch": true, "arch": true, "find": true, "parallel": true,
}

// commandStart skips assignments, shell keywords and wrappers such as sudo.
func commandStart(words []string) []string {
	rest, _ := commandStartWithEnv(words)
	return rest
}

func isGitBinary(w string) bool {
	b := strings.ToLower(path.Base(w))
	return b == "git" || b == "git.exe"
}

func isOwnIndexAssign(w string) bool {
	val, ok := strings.CutPrefix(w, "GIT_INDEX_FILE=")
	return ok && strings.TrimSpace(val) != ""
}

// commandStartWithEnv strips leading shell keywords, env assignments, and wrappers while tracking
// whether a non-empty GIT_INDEX_FILE assignment was scoped specifically to this command.
func commandStartWithEnv(words []string) ([]string, bool) {
	ownIndex := false
	for len(words) > 0 {
		w := words[0]
		eq := strings.IndexByte(w, '=')
		switch {
		case shellPrefixes[w]:
			words = words[1:]
		case eq > 0 && !strings.ContainsAny(w[:eq], "/-. "):
			if isOwnIndexAssign(w) {
				ownIndex = true
			}
			words = words[1:]
		case wrapperCommands[path.Base(w)]:
			wrapper := path.Base(w)
			words = words[1:]
			for i, next := range words {
				if wrapper == "env" && isOwnIndexAssign(next) {
					ownIndex = true
				}
				if b := path.Base(next); isGitBinary(next) || shellNames[b] || b == "eval" {
					return words[i:], ownIndex
				}
			}
			return nil, false
		default:
			return words, ownIndex
		}
	}
	return nil, false
}

// subcommandOptionTakesValue reports whether flag consumes the following argv word for sub.
func subcommandOptionTakesValue(sub, flag string) bool {
	switch sub {
	case "commit":
		switch flag {
		case "-m", "--message", "-F", "--file", "-c", "--reedit-message", "-C", "--reuse-message",
			"--fixup", "--squash", "-t", "--template", "--cleanup", "--author", "--date",
			"--trailer", "--pathspec-from-file", "-u", "--untracked-files":
			return true
		}
	case "clean":
		return flag == "-e" || flag == "--exclude"
	case "checkout":
		switch flag {
		case "-b", "-B", "--orphan", "--conflict", "--pathspec-from-file":
			return true
		}
	case "switch":
		switch flag {
		case "-c", "--create", "-C", "--force-create", "--orphan", "--conflict":
			return true
		}
	case "restore":
		switch flag {
		case "-s", "--source", "--conflict", "--pathspec-from-file":
			return true
		}
	case "stash":
		switch flag {
		case "-m", "--message", "--pathspec-from-file":
			return true
		}
	case "merge":
		switch flag {
		case "-m", "--message", "-F", "--file", "-s", "--strategy", "-X", "--strategy-option",
			"--into-name", "--cleanup":
			return true
		}
	case "pull":
		switch flag {
		case "-s", "--strategy", "-X", "--strategy-option", "-o", "--server-option",
			"-j", "--jobs", "--depth", "--shallow-since", "--shallow-exclude",
			"--negotiation-tip", "--upload-pack", "--cleanup":
			return true
		}
	case "rebase":
		switch flag {
		case "--onto", "-x", "--exec", "-s", "--strategy", "-X", "--strategy-option", "--empty":
			return true
		}
	case "branch":
		switch flag {
		case "-u", "--set-upstream-to", "--points-at", "--merged", "--no-merged",
			"--contains", "--no-contains", "--sort", "--format", "--column", "--color":
			return true
		}
	case "add":
		return flag == "--pathspec-from-file" || flag == "--chmod"
	case "reset":
		return flag == "--pathspec-from-file"
	}
	return false
}

// subcommandShortFlagOptionalAttached reports short flags that may carry an attached inline value
// (e.g. `git commit -Skeyid`) so trailing characters are not misread as bundled short flags.
func subcommandShortFlagOptionalAttached(sub string, ch byte) bool {
	return sub == "commit" && ch == 'S'
}

func gitSubcommand(words []string) (string, gitArgs, bool) {
	words, ownIndex := commandStartWithEnv(words)
	if len(words) == 0 || !isGitBinary(words[0]) {
		return "", gitArgs{}, false
	}
	var a gitArgs
	words = slices.DeleteFunc(slices.Clone(words[1:]), func(w string) bool {
		file, ok := strings.CutPrefix(w, writeMark)
		if ok {
			a.writes = append(a.writes, file)
		}
		return ok
	})
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		switch words[0] {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env", "--super-prefix", "--list-cmds":
			if len(words) < 2 {
				return "", gitArgs{}, false
			}
			words = words[2:]
		default:
			words = words[1:]
		}
	}
	if len(words) == 0 {
		return "", gitArgs{}, false
	}
	sub := strings.ToLower(words[0])
	onlyPaths := false
	rest := words[1:]
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		switch {
		case onlyPaths:
			a.paths = append(a.paths, w)
		case w == "--":
			onlyPaths = true
		case strings.HasPrefix(w, "--"):
			a.flags = append(a.flags, w)
			if !strings.Contains(w, "=") && subcommandOptionTakesValue(sub, w) && i+1 < len(rest) {
				i++
			}
		case len(w) > 1 && w[0] == '-':
			for j := 1; j < len(w); j++ {
				sf := "-" + w[j:j+1]
				a.flags = append(a.flags, sf)
				if subcommandOptionTakesValue(sub, sf) {
					if j+1 < len(w) {
						// Remaining bytes are the attached option value (e.g. -en, -mfoo).
						break
					}
					if i+1 < len(rest) {
						i++
					}
					break
				}
				if subcommandShortFlagOptionalAttached(sub, w[j]) && j+1 < len(w) {
					break
				}
			}
		default:
			a.paths = append(a.paths, w)
		}
	}
	return sub, a, ownIndex
}

const maxShellNesting = 8

// shellCommands splits a shell script into the word lists of its simple commands, including those
// inside $(...), backticks, `sh -c` and eval.
func shellCommands(script string, depth int) [][]string {
	if depth > maxShellNesting {
		return nil
	}
	p := &shellParser{src: strings.ReplaceAll(script, "\\\n", ""), depth: depth}
	p.parse(false)
	out := p.commands
	for _, words := range p.commands {
		words = commandStart(words)
		if len(words) < 2 {
			continue
		}
		if words[0] == "eval" {
			out = append(out, shellCommands(strings.Join(words[1:], " "), depth+1)...)
			continue
		}
		if !shellNames[path.Base(words[0])] {
			continue
		}
		for i, w := range words[1 : len(words)-1] {
			if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.Contains(w, "c") {
				for _, script := range words[i+2:] {
					if !strings.HasPrefix(script, "-") { // options, or "--", can come before the script
						out = append(out, shellCommands(script, depth+1)...)
						break
					}
				}
				break
			}
		}
	}
	return out
}

type heredoc struct {
	delim string
}

type shellParser struct {
	src      string
	pos      int
	depth    int
	commands [][]string
}

// parse reads commands until the end of input, or the ")" closing a substitution when nested.
func (p *shellParser) parse(nested bool) {
	var words []string
	var word strings.Builder
	inWord, skipWord, hereString := false, false, false
	var docs []heredoc
	var fed []string      // text a shell in this command would run from its input
	var writes []string   // files this command's output goes to, marked
	var pipedGit []string // the git command whose output this one reads
	toFile := false       // the word being read is one of those files

	endWord := func() {
		if inWord && !skipWord {
			words = append(words, word.String())
		}
		if inWord {
			if hereString {
				fed = append(fed, word.String())
			}
			if toFile {
				writes = append(writes, writeMark+word.String())
			}
			skipWord, hereString, toFile = false, false, false
		}
		word.Reset()
		inWord = false
	}
	endCommand := func() {
		endWord()
		skipWord = false
		if len(words) > 0 {
			p.commands = append(p.commands, slices.Concat(words, writes))
			start := commandStart(words)
			if len(start) > 0 && shellNames[path.Base(start[0])] {
				for _, script := range fed {
					p.commands = append(p.commands, shellCommands(script, p.depth+1)...)
				}
			}
			if len(pipedGit) > 0 && len(start) > 0 {
				files := writes // git show … | cat > file
				if path.Base(start[0]) == "tee" {
					for _, w := range start[1:] {
						if !strings.HasPrefix(w, "-") {
							files = append(files, writeMark+w)
						}
					}
				} else if path.Base(start[0]) != "cat" {
					files = nil // It makes something new of it.
				}
				p.commands = append(p.commands, slices.Concat(pipedGit, files))
			}
		}
		words, fed, writes, pipedGit, hereString, toFile = nil, nil, nil, nil, false, false
	}

	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch {
		case c == '\\':
			if p.pos < len(p.src) {
				word.WriteByte(p.src[p.pos])
				p.pos++
			}
			inWord = true
		case c == '\'':
			end := strings.IndexByte(p.src[p.pos:], '\'')
			if end < 0 {
				end = len(p.src) - p.pos
			}
			word.WriteString(p.src[p.pos : p.pos+end])
			p.pos = min(p.pos+end+1, len(p.src))
			inWord = true
		case c == '"':
			p.doubleQuoted(&word)
			inWord = true
		case c == '`' || (c == '$' && p.peek() == '('):
			p.substitution(c)
			word.WriteString("$()")
			inWord = true
		case c == '#' && !inWord:
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		case c == '\n':
			line := words
			if inWord && !skipWord {
				line = append(append([]string(nil), words...), word.String())
			}
			endCommand()
			for _, d := range docs {
				p.skipHeredoc(d, line)
			}
			docs = nil
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '<' && strings.HasPrefix(p.src[p.pos:], "<") && !strings.HasPrefix(p.src[p.pos:], "<<"):
			endWord()
			p.pos++
			docs = append(docs, heredoc{delim: p.heredocDelim()})
		case c == '<' && strings.HasPrefix(p.src[p.pos:], "<<"):
			endWord()
			p.pos += 2
			skipWord, hereString = true, true
		case c == '<' || c == '>':
			// A redirection's target is not an argument; neither is a leading fd number.
			output := c == '>'
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				output = output && word.String() == "1"
				word.Reset()
				inWord = false
			}
			endWord()
			for p.pos < len(p.src) && strings.IndexByte("<>&|", p.src[p.pos]) >= 0 {
				output = output && p.src[p.pos] != '&' // >&2 is not a file
				p.pos++
			}
			skipWord = p.peek() != '('
			toFile = output && skipWord
		case c == '&' && p.peek() == '>':
			endWord()
		case c == ')' && nested:
			endCommand()
			return
		case c == '|' && p.peek() != '|':
			endWord()
			var piped []string
			if start := commandStart(words); len(start) > 1 && (start[0] == "echo" || start[0] == "printf") {
				piped = []string{strings.Join(start[1:], " ")}
			}
			var git []string
			if sub, _, _ := gitSubcommand(words); sub == "show" || sub == "cat-file" {
				git = words
			}
			endCommand()
			fed, pipedGit = piped, git
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			endCommand()
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCommand()
}

func (p *shellParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *shellParser) doubleQuoted(word *strings.Builder) {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch {
		case c == '"':
			return
		case c == '\\' && p.pos < len(p.src):
			word.WriteByte(p.src[p.pos])
			p.pos++
		case c == '`' || (c == '$' && p.peek() == '('):
			p.substitution(c)
			word.WriteString("$()")
		default:
			word.WriteByte(c)
		}
	}
}

// substitution collects the commands inside $(...) or backticks; open has already been read.
func (p *shellParser) substitution(open byte) {
	if open == '`' {
		end := strings.IndexByte(p.src[p.pos:], '`')
		if end < 0 {
			end = len(p.src) - p.pos
		}
		p.commands = append(p.commands, shellCommands(p.src[p.pos:p.pos+end], p.depth+1)...)
		p.pos = min(p.pos+end+1, len(p.src))
		return
	}
	p.pos++
	if p.depth >= maxShellNesting {
		p.pos = len(p.src)
		return
	}
	p.depth++
	p.parse(true)
	p.depth--
}

func (p *shellParser) heredocDelim() string {
	rest := p.src[p.pos:]
	trimmed := strings.TrimLeft(strings.TrimPrefix(rest, "-"), " \t")
	p.pos += len(rest) - len(trimmed)
	end := strings.IndexAny(trimmed, " \t\n;|&<>)")
	if end < 0 {
		end = len(trimmed)
	}
	p.pos += end
	return strings.Trim(trimmed[:end], "'\"\\")
}

// skipHeredoc passes over a heredoc body, which is data unless a shell is reading it.
func (p *shellParser) skipHeredoc(d heredoc, line []string) {
	start := p.pos
	bodyEnd := len(p.src)
	for p.pos < len(p.src) {
		lineStart := p.pos
		end := strings.IndexByte(p.src[p.pos:], '\n')
		if end < 0 {
			p.pos = len(p.src)
		} else {
			p.pos += end + 1
		}
		if strings.TrimSpace(p.src[lineStart:p.pos]) == d.delim {
			bodyEnd = lineStart
			break
		}
	}
	for _, w := range line {
		if shellNames[path.Base(w)] {
			p.commands = append(p.commands, shellCommands(p.src[start:bodyEnd], p.depth+1)...)
			return
		}
	}
}
