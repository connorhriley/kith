package repo

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Layout describes a discovered Git repository or linked worktree.
type Layout struct {
	CheckoutRoot     string `json:"checkoutRoot"`
	GitDir           string `json:"gitDir"`
	CommonGitDir     string `json:"commonGitDir"`
	IsLinkedWorktree bool   `json:"isLinkedWorktree"`
	RepoID           string `json:"repoId"`
}

// Discover resolves the Git repository containing startDir without spawning git
// in the common case (walking up for `.git` via os.Lstat in <0.1 ms).
func Discover(startDir string) (*Layout, error) {
	if strings.TrimSpace(startDir) == "" {
		return nil, errors.New("empty start directory")
	}
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return nil, err
	}
	cur := physicalExisting(abs)
	info, err := os.Stat(cur)
	if err == nil && !info.IsDir() {
		cur = filepath.Dir(cur)
	}

	for {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Lstat(dotGit)
		if err == nil {
			if fi.IsDir() {
				common := cleanReal(dotGit)
				root := cleanReal(cur)
				return &Layout{
					CheckoutRoot:     root,
					GitDir:           common,
					CommonGitDir:     common,
					IsLinkedWorktree: false,
					RepoID:           computeRepoID(common, root),
				}, nil
			}
			if fi.Mode().IsRegular() {
				gitDir, err := parseGitFile(dotGit, cur)
				if err == nil {
					common := resolveCommonDir(gitDir)
					root := cleanReal(cur)
					return &Layout{
						CheckoutRoot:     root,
						GitDir:           gitDir,
						CommonGitDir:     common,
						IsLinkedWorktree: gitDir != common,
						RepoID:           computeRepoID(common, root),
					}, nil
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil, os.ErrNotExist
}

// DiscoverChildren returns immediate child Git repositories under a workspace parent dir
// (for example, /Users/user/Briefed containing platform, core, intelligence, etc.).
func DiscoverChildren(parentDir string) []*Layout {
	abs, err := filepath.Abs(parentDir)
	if err != nil {
		return nil
	}
	real := cleanReal(abs)
	entries, err := os.ReadDir(real)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []*Layout
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" {
			continue
		}
		sub := filepath.Join(real, entry.Name())
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			continue
		}
		layout, err := Discover(sub)
		if err != nil || seen[layout.CommonGitDir] {
			continue
		}
		seen[layout.CommonGitDir] = true
		out = append(out, layout)
	}
	return out
}

// NormalizeRelPath converts a raw file path (absolute or relative) to a canonical
// forward-slash path inside repoRoot. Returns an error if the path escapes repoRoot.
func NormalizeRelPath(repoRoot, rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", errors.New("empty path")
	}
	root := cleanReal(repoRoot)
	var candidate string
	if filepath.IsAbs(trimmed) {
		candidate = trimmed
	} else {
		candidate = filepath.Join(root, trimmed)
	}
	resolved := physicalExisting(candidate)
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", err
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q is outside repository %q", rawPath, root)
	}
	return rel, nil
}

// CommitPaths returns the repo-relative paths a commit of rawPath covers. For a symlink that is the
// link itself plus the in-repo file it points at, since an edit through the link lands there.
func CommitPaths(repoRoot, rawPath string) ([]string, error) {
	root := cleanReal(repoRoot)
	candidate := strings.TrimSpace(rawPath)
	if candidate != "" && !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	if fi, err := os.Lstat(candidate); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		link := filepath.Join(cleanReal(filepath.Dir(candidate)), filepath.Base(candidate))
		rel, err := filepath.Rel(root, link)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("path %q is outside repository %q", rawPath, root)
		}
		paths := []string{filepath.ToSlash(rel)}
		if target, err := NormalizeRelPath(repoRoot, rawPath); err == nil {
			if fi, err := os.Stat(candidate); err == nil && fi.Mode().IsRegular() {
				paths = append(paths, target)
			}
		}
		return paths, nil
	}
	rel, err := NormalizeRelPath(repoRoot, rawPath)
	if err != nil {
		return nil, err
	}
	return []string{rel}, nil
}

// ClearGitEnv drops Git variables inherited from a hook. Left in place, a daemon started from one
// repository's hook would run every later Git command against that repository's index.
func ClearGitEnv() {
	for _, name := range []string{
		"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_NAMESPACE",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH",
		"GIT_LITERAL_PATHSPECS", "GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE",
	} {
		_ = os.Unsetenv(name)
	}
}

// ReadHead reads the current HEAD commit SHA and branch name directly from .git/HEAD
// without spawning git. Returns ("", "", false) if unavailable (e.g. unborn branch).
func ReadHead(layout *Layout) (sha string, branch string, ok bool) {
	if layout == nil {
		return "", "", false
	}
	raw, err := os.ReadFile(filepath.Join(layout.GitDir, "HEAD"))
	if err != nil {
		return "", "", false
	}
	line := strings.TrimSpace(string(raw))
	if after, ok0 := strings.CutPrefix(line, "ref:"); ok0 {
		ref := strings.TrimSpace(after)
		if after, ok0 := strings.CutPrefix(ref, "refs/heads/"); ok0 {
			branch = after
		}
		if resolved, found := resolveRef(layout.GitDir, layout.CommonGitDir, ref); found {
			return resolved, branch, true
		}
		return "", branch, false
	}
	if len(line) >= 40 && isHex(line) {
		return line, "", true
	}
	return "", "", false
}

const checkIgnoreTimeout = 1500 * time.Millisecond

// IsIgnored checks whether relPath is ignored by Git. Fast-paths obvious internal/build dirs
// (a tracked file is never ignored, whatever .gitignore says) before falling back to a bounded
// `git check-ignore` that disables optional locks and fsmonitor.
func IsIgnored(repoRoot, relPath string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(relPath), "./")
	if p == ".git" || strings.HasPrefix(p, ".git/") || p == ".coord" || strings.HasPrefix(p, ".coord/") {
		return true
	}
	if strings.HasPrefix(p, "node_modules/") || strings.Contains(p, "/node_modules/") {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkIgnoreTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "check-ignore", "-q", "--", p)
	cmd.Dir = repoRoot
	cmd.WaitDelay = 250 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	err := cmd.Run()
	return err == nil
}

func parseGitFile(dotGitFile, checkoutDir string) (string, error) {
	data, err := os.ReadFile(dotGitFile)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", errors.New("invalid .git file")
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(target) {
		target = filepath.Join(checkoutDir, target)
	}
	return cleanReal(target), nil
}

func resolveCommonDir(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	rel := strings.TrimSpace(string(data))
	if rel == "" {
		return gitDir
	}
	if !filepath.IsAbs(rel) {
		rel = filepath.Join(gitDir, rel)
	}
	return cleanReal(rel)
}

func resolveRef(gitDir, commonDir, ref string) (string, bool) {
	for _, dir := range []string{gitDir, commonDir} {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(ref)))
		if err == nil {
			sha := strings.TrimSpace(string(data))
			if len(sha) >= 40 && isHex(sha) {
				return sha, true
			}
		}
	}
	// Check packed-refs in commonGitDir.
	f, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == ref && isHex(fields[0]) {
			return fields[0], true
		}
	}
	return "", false
}

func computeRepoID(commonGitDir, checkoutRoot string) string {
	// Prefer normalized origin remote URL for stable cross-machine repo identity.
	if remote := readOriginURL(filepath.Join(commonGitDir, "config")); remote != "" {
		sum := sha256.Sum256([]byte("remote:" + normalizeRemote(remote)))
		return hex.EncodeToString(sum[:8])
	}
	sum := sha256.Sum256([]byte("path:" + checkoutRoot))
	return hex.EncodeToString(sum[:8])
}

func readOriginURL(configPath string) string {
	f, err := os.Open(configPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	inOrigin := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			inOrigin = strings.EqualFold(line, `[remote "origin"]`)
			continue
		}
		if inOrigin && strings.HasPrefix(line, "url") {
			if _, after, ok := strings.Cut(line, "="); ok {
				return strings.TrimSpace(after)
			}
		}
	}
	return ""
}

func normalizeRemote(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "ssh://")
	s = strings.TrimPrefix(s, "git@")
	s = strings.Replace(s, ":", "/", 1)
	return s
}

func isHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func cleanReal(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	return filepath.Clean(abs)
}

// physicalExisting resolves symlinks on the deepest existing ancestor of p so paths
// inside macOS /var -> /private/var canonicalize consistently even before a file exists.
func physicalExisting(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real)
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}
