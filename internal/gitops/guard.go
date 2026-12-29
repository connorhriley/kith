package gitops

import (
	"fmt"
	"path"
	"strings"
)

// CheckSharedBashSafety catches git commands that would clobber sibling agents in a shared
// checkout. Returns (safe, reason). It reads the command's words, so text that only mentions a
// git command (a search, a commit message, a heredoc) is left alone.
func CheckSharedBashSafety(command string, hasPeers bool, inIsolatedWorktree bool, sessionID string) (bool, string) {
	if inIsolatedWorktree || !hasPeers || strings.TrimSpace(command) == "" {
		return true, ""
	}
	ownIndex := strings.Contains(command, "GIT_INDEX_FILE=")
	for _, words := range shellCommands(command, 0) {
		sub, args := gitSubcommand(words)
		if sub == "" || (sub == "commit" && ownIndex) {
			continue
		}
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
	flags []string
	paths []string
}

func (a gitArgs) has(names ...string) bool {
	for _, f := range a.flags {
		for _, n := range names {
			if f == n || strings.HasPrefix(f, n+"=") {
				return true
			}
			// Short flags can be bundled: -df holds -f.
			if len(n) == 2 && !strings.HasPrefix(f, "--") && strings.Contains(f[1:], n[1:]) {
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
		if a.has("-b") && !a.has("-f", "--force") && len(a.paths) <= 1 {
			return ""
		}
		if len(a.paths) > 0 || a.has("-f", "--force", "-B") {
			return "git checkout" + tail
		}
	case "switch":
		if a.has("-c", "--create") && !a.has("-f", "--force", "--discard-changes") && len(a.paths) <= 1 {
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
}

var wrapperCommands = map[string]bool{
	"sudo": true, "env": true, "command": true, "exec": true, "nohup": true, "nice": true, "time": true,
	"timeout": true, "xargs": true, "stdbuf": true,
}

// commandStart skips assignments, shell keywords and wrappers such as sudo.
func commandStart(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		eq := strings.IndexByte(w, '=')
		switch {
		case shellPrefixes[w], eq > 0 && !strings.ContainsAny(w[:eq], "/-. "):
			words = words[1:]
		case wrapperCommands[path.Base(w)]:
			words = words[1:]
			for i, next := range words {
				if b := path.Base(next); strings.EqualFold(b, "git") || shellNames[b] || b == "eval" {
					return words[i:]
				}
			}
			return nil
		default:
			return words
		}
	}
	return nil
}

func gitSubcommand(words []string) (string, gitArgs) {
	words = commandStart(words)
	if len(words) == 0 || !strings.EqualFold(path.Base(words[0]), "git") {
		return "", gitArgs{}
	}
	words = words[1:]
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		switch words[0] {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env":
			if len(words) < 2 {
				return "", gitArgs{}
			}
			words = words[2:]
		default:
			words = words[1:]
		}
	}
	if len(words) == 0 {
		return "", gitArgs{}
	}
	var a gitArgs
	onlyPaths := false
	for _, w := range words[1:] {
		switch {
		case onlyPaths:
			a.paths = append(a.paths, w)
		case w == "--":
			onlyPaths = true
		case len(w) > 1 && w[0] == '-':
			a.flags = append(a.flags, w)
		default:
			a.paths = append(a.paths, w)
		}
	}
	return strings.ToLower(words[0]), a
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
				out = append(out, shellCommands(words[i+2], depth+1)...)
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
	inWord, skipWord := false, false
	var docs []heredoc

	endWord := func() {
		if inWord && !skipWord {
			words = append(words, word.String())
		}
		if inWord {
			skipWord = false
		}
		word.Reset()
		inWord = false
	}
	endCommand := func() {
		endWord()
		skipWord = false
		if len(words) > 0 {
			p.commands = append(p.commands, words)
		}
		words = nil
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
		case c == '<' || c == '>':
			// A redirection's target is not an argument; neither is a leading fd number.
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset()
				inWord = false
			}
			endWord()
			for p.pos < len(p.src) && strings.IndexByte("<>&|", p.src[p.pos]) >= 0 {
				p.pos++
			}
			skipWord = p.peek() != '('
		case c == '&' && p.peek() == '>':
			endWord()
		case c == ')' && nested:
			endCommand()
			return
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
