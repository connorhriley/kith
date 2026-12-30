package glob

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

const (
	MaxPatternBytes      = 512
	MaxBraceGroups       = 8
	MaxBraceCombinations = 64
)

var (
	braceRegexMu    sync.RWMutex
	braceRegexCache = make(map[string]*regexp.Regexp)
)

// Validate rejects pathological claim patterns that could cause excessive matching work.
func Validate(raw string) error {
	s := strings.TrimSpace(raw)
	if len(s) > MaxPatternBytes {
		return fmt.Errorf("claim pattern exceeds %d bytes", MaxPatternBytes)
	}
	if strings.HasPrefix(s, LiteralPrefix) || IsSymbol(s) {
		return nil
	}
	groups := 0
	for seg := range strings.SplitSeq(cleanPath(s), "/") {
		combos := 1
		inBrace := false
		alts := 0
		for i := 0; i < len(seg); i++ {
			switch seg[i] {
			case '{':
				if inBrace {
					return fmt.Errorf("nested brace groups are not supported in claim pattern %q", raw)
				}
				inBrace = true
				alts = 1
			case ',':
				if inBrace {
					alts++
				}
			case '}':
				if inBrace {
					inBrace = false
					groups++
					if groups > MaxBraceGroups {
						return fmt.Errorf("claim pattern has too many brace groups (max %d)", MaxBraceGroups)
					}
					if alts > MaxBraceCombinations || combos > MaxBraceCombinations/alts {
						return fmt.Errorf("claim pattern brace expansion exceeds limit (%d)", MaxBraceCombinations)
					}
					combos *= alts
				}
			}
		}
	}
	return nil
}

const SymbolPrefix = "symbol:"

// LiteralPrefix marks a path whose glob characters are ordinary filename characters.
const LiteralPrefix = "file:"

// Brackets are absent on purpose: `app/[id]/page.tsx` is a filename, not a character class.
const metaChars = "*?{}"

// Literal returns the pattern that claims exactly path, even if its name holds glob characters.
func Literal(path string) string {
	p := cleanPath(path)
	if strings.ContainsAny(p, metaChars) || strings.HasPrefix(p, LiteralPrefix) || IsSymbol(p) {
		return LiteralPrefix + p
	}
	return p
}

// LiteralPath returns the single file path a pattern names, or false for globs and symbols.
func LiteralPath(pattern string) (string, bool) {
	if after, ok := strings.CutPrefix(pattern, LiteralPrefix); ok {
		return cleanPath(after), true
	}
	if IsSymbol(pattern) || strings.ContainsAny(pattern, metaChars) {
		return "", false
	}
	return pattern, true
}

// FoldCase lowercases the path part of a pattern; symbol names keep their case.
func FoldCase(pattern string) string {
	if file, sym, ok := ParseSymbol(pattern); ok {
		return SymbolPrefix + strings.ToLower(file) + "#" + sym
	}
	return strings.ToLower(pattern)
}

// IsSymbol reports whether pattern is a symbol-scoped claim (`symbol:<file>#<name>`).
func IsSymbol(pattern string) bool {
	return strings.HasPrefix(pattern, SymbolPrefix)
}

// ParseSymbol splits `symbol:<file>#<name>` into file and symbol parts.
func ParseSymbol(pattern string) (file, symbol string, ok bool) {
	if !IsSymbol(pattern) {
		return "", "", false
	}
	body := strings.TrimPrefix(pattern, SymbolPrefix)
	idx := strings.LastIndexByte(body, '#')
	if idx <= 0 || idx >= len(body)-1 {
		return "", "", false
	}
	return cleanPath(body[:idx]), body[idx+1:], true
}

// IsLiteral reports whether pattern contains no glob metacharacters and is not a symbol scope.
func IsLiteral(pattern string) bool {
	_, ok := LiteralPath(pattern)
	return ok
}

// Normalize cleans a file or glob pattern into canonical forward-slash repo-relative form.
func Normalize(raw string) string {
	s := strings.TrimSpace(raw)
	if IsSymbol(s) {
		file, sym, ok := ParseSymbol(s)
		if ok {
			return SymbolPrefix + file + "#" + sym
		}
		return s
	}
	if after, ok := strings.CutPrefix(s, LiteralPrefix); ok {
		return Literal(after)
	}
	return cleanPath(s)
}

func cleanPath(s string) string {
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	if s == "" || s == "." {
		return ""
	}
	// Preserve trailing `/**` or `**` accurately without path.Clean collapsing globs weirdly.
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." && len(out) > 0 && out[len(out)-1] != ".." && out[len(out)-1] != "**" {
			out = out[:len(out)-1]
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "/")
}

// Match reports whether literal repo-relative file path `target` matches glob `pattern`.
// Supports `*`, `?`, `[...]`, and `**` across path segments.
func Match(pattern, target string) bool {
	p := cleanPath(pattern)
	t := cleanPath(target)
	if p == "" || t == "" {
		return false
	}
	if p == "**" || p == t {
		return true
	}
	pSegs := strings.Split(p, "/")
	tSegs := strings.Split(t, "/")
	return matchSegments(pSegs, tSegs)
}

func matchSegments(pSegs, tSegs []string) bool {
	memo := make(map[int]bool)
	cols := len(tSegs) + 1
	var dfs func(pi, ti int) bool
	dfs = func(pi, ti int) bool {
		key := pi*cols + ti
		if v, ok := memo[key]; ok {
			return v
		}
		var res bool
		switch {
		case pi == len(pSegs) && ti == len(tSegs):
			res = true
		case pi == len(pSegs):
			res = false
		case pSegs[pi] == "**":
			// Match zero segments or consume one target segment.
			res = dfs(pi+1, ti) || (ti < len(tSegs) && dfs(pi, ti+1))
		case ti == len(tSegs):
			res = false
		default:
			if matchSegment(pSegs[pi], tSegs[ti]) {
				res = dfs(pi+1, ti+1)
			}
		}
		memo[key] = res
		return res
	}
	return dfs(0, 0)
}

func matchSegment(pat, name string) bool {
	if pat == "*" || pat == name {
		return true
	}
	if len(pat) > MaxPatternBytes*2 {
		return pat == name
	}
	// Match `{a,b}` brace alternation in linear time using Go's RE2 engine (no exponential recursion).
	if strings.IndexByte(pat, '{') >= 0 && strings.IndexByte(pat, '}') >= 0 {
		if re := compileBraceSegment(pat); re != nil {
			return re.MatchString(name)
		}
	}
	ok, err := path.Match(strings.ReplaceAll(pat, "[", "\\["), name)
	if err != nil {
		return pat == name
	}
	return ok
}

func compileBraceSegment(pat string) *regexp.Regexp {
	braceRegexMu.RLock()
	if re, ok := braceRegexCache[pat]; ok {
		braceRegexMu.RUnlock()
		return re
	}
	braceRegexMu.RUnlock()

	var b strings.Builder
	b.WriteString("(?s)^")
	writeGlobFragment := func(s string) {
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case '*':
				b.WriteString(".*")
			case '?':
				b.WriteByte('.')
			default:
				b.WriteString(regexp.QuoteMeta(s[i : i+1]))
			}
		}
	}

	i := 0
	for i < len(pat) {
		if pat[i] == '{' {
			closeRel := strings.IndexByte(pat[i+1:], '}')
			if closeRel >= 0 {
				body := pat[i+1 : i+1+closeRel]
				if strings.IndexByte(body, '{') < 0 {
					b.WriteString("(?:")
					for idx, alt := range strings.Split(body, ",") {
						if idx > 0 {
							b.WriteByte('|')
						}
						writeGlobFragment(alt)
					}
					b.WriteByte(')')
					i += closeRel + 2
					continue
				}
			}
		}
		writeGlobFragment(pat[i : i+1])
		i++
	}
	b.WriteByte('$')

	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	braceRegexMu.Lock()
	if len(braceRegexCache) >= 512 {
		clear(braceRegexCache)
	}
	braceRegexCache[pat] = re
	braceRegexMu.Unlock()
	return re
}

// Overlaps reports whether two Kith claim patterns (files, globs, or symbol scopes) can collide.
func Overlaps(rawA, rawB string) bool {
	a := Normalize(rawA)
	b := Normalize(rawB)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}

	fileA, symA, isSymA := ParseSymbol(a)
	fileB, symB, isSymB := ParseSymbol(b)
	switch {
	case isSymA && isSymB:
		return fileA == fileB && symA == symB
	case isSymA:
		return covers(b, fileA)
	case isSymB:
		return covers(a, fileB)
	}

	if a == "**" || b == "**" {
		return true
	}
	if p, ok := LiteralPath(a); ok {
		return covers(b, p)
	}
	if p, ok := LiteralPath(b); ok {
		return covers(a, p)
	}
	// Both are globs: intersect segment-by-segment conservatively and exactly for common prefix/suffix forms.
	return globsIntersect(strings.Split(a, "/"), strings.Split(b, "/"))
}

// covers reports whether pattern includes the literal file path.
func covers(pattern, file string) bool {
	if p, ok := LiteralPath(pattern); ok {
		return p == file
	}
	return Match(pattern, file)
}

func globsIntersect(a, b []string) bool {
	memo := make(map[int]bool)
	cols := len(b) + 1
	var dfs func(i, j int) bool
	dfs = func(i, j int) bool {
		key := i*cols + j
		if v, ok := memo[key]; ok {
			return v
		}
		var res bool
		switch {
		case i == len(a) && j == len(b):
			res = true
		case i < len(a) && a[i] == "**":
			res = dfs(i+1, j) || (j < len(b) && dfs(i, j+1))
		case j < len(b) && b[j] == "**":
			res = dfs(i, j+1) || (i < len(a) && dfs(i+1, j))
		case i == len(a) || j == len(b):
			res = false
		default:
			if segmentsCanOverlap(a[i], b[j]) {
				res = dfs(i+1, j+1)
			}
		}
		memo[key] = res
		return res
	}
	return dfs(0, 0)
}

func segmentsCanOverlap(a, b string) bool {
	if a == b || a == "*" || b == "*" {
		return true
	}
	if !strings.ContainsAny(a, metaChars) {
		return matchSegment(b, a)
	}
	if !strings.ContainsAny(b, metaChars) {
		return matchSegment(a, b)
	}
	// Check literal prefix and suffix compatibility for two wildcard segments (e.g. `*.ts` vs `*.py`).
	preA, sufA := literalAffixes(a)
	preB, sufB := literalAffixes(b)
	minPre := min(len(preB), len(preA))
	if preA[:minPre] != preB[:minPre] {
		return false
	}
	minSuf := min(len(sufB), len(sufA))
	if sufA[len(sufA)-minSuf:] != sufB[len(sufB)-minSuf:] {
		return false
	}
	return true
}

func literalAffixes(seg string) (prefix, suffix string) {
	for i := 0; i < len(seg); i++ {
		if strings.IndexByte(metaChars, seg[i]) >= 0 {
			prefix = seg[:i]
			break
		}
		if i == len(seg)-1 {
			prefix = seg
		}
	}
	for i := len(seg) - 1; i >= 0; i-- {
		if strings.IndexByte(metaChars, seg[i]) >= 0 {
			suffix = seg[i+1:]
			break
		}
		if i == 0 {
			suffix = seg
		}
	}
	return prefix, suffix
}
