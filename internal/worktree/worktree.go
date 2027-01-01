package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/version"
)

const maxEnvCarryBytes = 256 * 1024

var envCarryNames = []string{
	".env",
	".env.local",
	".env.development",
	".env.development.local",
}

// Entry describes one live Git worktree discovered from `git worktree list --porcelain -z`.
type Entry struct {
	Path      string `json:"path"`
	HeadSHA   string `json:"headSha,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Detached  bool   `json:"detached,omitempty"`
	IsPrimary bool   `json:"isPrimary,omitempty"`
}

// Created describes a newly created Kith-managed isolated worktree.
type Created struct {
	Path           string   `json:"path"`
	Branch         string   `json:"branch"`
	BaseSHA        string   `json:"baseSha"`
	CopiedEnv      []string `json:"copiedEnv,omitempty"`
	HydratedPaths  []string `json:"hydratedPaths,omitempty"`
	SetupHookRan   bool     `json:"setupHookRan,omitempty"`
	SetupUntrusted bool     `json:"setupUntrusted,omitempty"`
}

var unsafeNameRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// List returns all existing, non-prunable Git worktrees for layout.
func List(layout *repo.Layout) ([]Entry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return ListContext(ctx, layout)
}

// ListContext returns all existing, non-prunable Git worktrees for layout within ctx.
func ListContext(ctx context.Context, layout *repo.Layout) ([]Entry, error) {
	if layout == nil {
		return nil, errors.New("nil repository layout")
	}
	cmd := exec.CommandContext(ctx, "git", "worktree", "list", "--porcelain", "-z")
	cmd.Dir = layout.CheckoutRoot
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	parts := bytes.Split(out, []byte{0})
	var entries []Entry
	var cur *Entry
	prunable := false
	flush := func() {
		if cur == nil {
			return
		}
		if !prunable && cur.Path != "" {
			if fi, err := os.Stat(cur.Path); err == nil && fi.IsDir() {
				if real, err := filepath.EvalSymlinks(cur.Path); err == nil {
					cur.Path = filepath.Clean(real)
				}
				entries = append(entries, *cur)
			}
		}
		cur = nil
		prunable = false
	}

	for _, raw := range parts {
		line := string(raw)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &Entry{Path: strings.TrimPrefix(line, "worktree "), IsPrimary: len(entries) == 0}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.HeadSHA = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			b := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(b, "refs/heads/")
		case line == "detached":
			cur.Detached = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			prunable = true
		}
	}
	flush()
	return entries, nil
}

// Create creates an isolated Git worktree for sessionID under <StateDir>/worktrees/<repo>-<id>/<session>.
// Copies regular non-symlink .env* files (<=256 KB) unless KITH_COPY_ENV=0.
func Create(layout *repo.Layout, sessionID, baseRef string) (*Created, error) {
	if layout == nil {
		return nil, errors.New("nil repository layout")
	}
	headSHA, _, ok := repo.ReadHead(layout)
	if !ok || headSHA == "" {
		return nil, errors.New("cannot create worktree before initial commit")
	}
	safeSess := sanitizeToken(sessionID)
	if safeSess == "" {
		return nil, errors.New("invalid session id for worktree")
	}
	repoSlug := sanitizeToken(filepath.Base(layout.CheckoutRoot))
	if repoSlug == "" {
		repoSlug = "repo"
	}
	wtParent := filepath.Join(version.StateDir(), "worktrees", repoSlug+"-"+layout.RepoID)
	if err := os.MkdirAll(wtParent, 0o700); err != nil {
		return nil, fmt.Errorf("create worktrees parent: %w", err)
	}

	wtPath := filepath.Join(wtParent, safeSess)
	branch := "kith/" + safeSess
	if _, err := os.Stat(wtPath); err == nil {
		return nil, fmt.Errorf("worktree path already exists: %s", wtPath)
	}
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		baseRef = headSHA
	} else {
		resolvedBase, err := resolveCommitRef(layout.CheckoutRoot, baseRef)
		if err != nil {
			return nil, err
		}
		baseRef = resolvedBase
	}

	// Ensure branch name is unique if an old branch with the same name still exists.
	if branchExists(layout.CheckoutRoot, branch) {
		for i := 2; i <= 50; i++ {
			cand := fmt.Sprintf("kith/%s-%d", safeSess, i)
			if !branchExists(layout.CheckoutRoot, cand) {
				branch = cand
				break
			}
		}
	}

	cmd := exec.Command("git", "worktree", "add", "-b", branch, "--", wtPath, baseRef)
	cmd.Dir = layout.CheckoutRoot
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git worktree add failed: %s", strings.TrimSpace(string(out)))
	}
	if real, err := filepath.EvalSymlinks(wtPath); err == nil {
		wtPath = filepath.Clean(real)
	}

	copied := carryEnvFiles(layout.CheckoutRoot, wtPath)
	hydrated := HydrateWorktreeInclude(layout.CheckoutRoot, wtPath)
	setupRan, setupUntrusted, setupOut, setupErr := RunTrustedHook(layout.CheckoutRoot, wtPath, branch, "setup")
	if setupErr != nil {
		// Clean up failed setup worktree? Keep it so the user can inspect, but surface the error clearly.
		return &Created{
			Path:          wtPath,
			Branch:        branch,
			BaseSHA:       headSHA,
			CopiedEnv:     copied,
			HydratedPaths: hydrated,
			SetupHookRan:  setupRan,
		}, fmt.Errorf("worktree created at %s, but setup hook failed: %v (%s)", wtPath, setupErr, setupOut)
	}
	return &Created{
		Path:           wtPath,
		Branch:         branch,
		BaseSHA:        headSHA,
		CopiedEnv:      copied,
		HydratedPaths:  hydrated,
		SetupHookRan:   setupRan,
		SetupUntrusted: setupUntrusted,
	}, nil
}

// IsDirty reports whether wtPath has any modified, staged, or untracked files.
func IsDirty(wtPath string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "status", "--porcelain")
	cmd.Dir = wtPath
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return true, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// rebuilt names ignored directories and files that tools make again by themselves.
var rebuilt = map[string]bool{
	"node_modules": true, "dist": true, "build": true, "out": true, "target": true, "bin": true, "obj": true, "coverage": true,
	".next": true, ".nuxt": true, ".svelte-kit": true, ".turbo": true, ".parcel-cache": true, ".cache": true, ".vite": true,
	".venv": true, "venv": true, "__pycache__": true, ".pytest_cache": true, ".mypy_cache": true, ".ruff_cache": true, ".tox": true,
	".gradle": true, "DerivedData": true, ".build": true, "vendor": true, ".DS_Store": true, ".eslintcache": true, ".coverage": true,
}

// IgnoredWork lists files Git ignores in a worktree that would be lost with it: everything except what Kith
// brought along from the primary checkout and has not changed since, and what tools can rebuild.
func IgnoredWork(primaryRoot, wtPath string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "status", "--porcelain", "-z", "--ignored")
	cmd.Dir = wtPath
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	hydrated := make(map[string]bool)
	if raw, err := os.ReadFile(filepath.Join(primaryRoot, ".worktreeinclude")); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			hydrated[filepath.Clean(strings.TrimSpace(line))] = true
		}
	}
	var work []string
	for entry := range strings.SplitSeq(string(out), "\x00") {
		rel, ok := strings.CutPrefix(entry, "!! ")
		if !ok {
			continue
		}
		name := filepath.Base(rel)
		switch filepath.Ext(name) {
		case ".log", ".pyc", ".tsbuildinfo", ".swp":
			continue
		}
		if rebuilt[name] || (strings.HasSuffix(rel, "/") && hydrated[filepath.Clean(rel)]) || sameFile(filepath.Join(primaryRoot, rel), filepath.Join(wtPath, rel)) {
			continue
		}
		work = append(work, rel)
	}
	return work, nil
}

// sameFile reports whether two regular files, or two links, hold the same thing.
func sameFile(a, b string) bool {
	fa, errA := os.Lstat(a)
	fb, errB := os.Lstat(b)
	if errA != nil || errB != nil || fa.Mode().Type() != fb.Mode().Type() {
		return false
	}
	if fa.Mode().Type() == os.ModeSymlink {
		la, errA := os.Readlink(a)
		lb, errB := os.Readlink(b)
		return errA == nil && errB == nil && la == lb
	}
	if !fa.Mode().IsRegular() || fa.Size() != fb.Size() || fa.Size() > 64<<20 {
		return false
	}
	ra, errA := os.ReadFile(a)
	rb, errB := os.ReadFile(b)
	return errA == nil && errB == nil && bytes.Equal(ra, rb)
}

// IsMerged reports whether commitOrBranch is an ancestor of targetRef (typically HEAD of primary checkout).
func IsMerged(repoRoot, commitOrBranch, targetRef string) bool {
	if strings.HasPrefix(strings.TrimSpace(commitOrBranch), "-") {
		return false
	}
	if targetRef == "" {
		targetRef = "HEAD"
	}
	if strings.HasPrefix(strings.TrimSpace(targetRef), "-") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", commitOrBranch, targetRef)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	return cmd.Run() == nil
}

// CanonicalPath resolves a worktree path consistently with worktree.List/Create (absolute + symlinks).
func CanonicalPath(wtPath string) (string, error) {
	trimmed := strings.TrimSpace(wtPath)
	if trimmed == "" {
		return "", errors.New("worktree path is required")
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("invalid worktree path %q: must not start with '-'", wtPath)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(r), nil
	}
	return filepath.Clean(abs), nil
}

// Remove safely removes a Kith-managed worktree and optionally deletes its kith/* branch.
// Refuses dirty worktrees unless force is true.
func Remove(layout *repo.Layout, wtPath, branch string, force bool) error {
	if layout == nil {
		return errors.New("nil repository layout")
	}
	realWT, err := CanonicalPath(wtPath)
	if err != nil {
		return err
	}
	if realWT == layout.CheckoutRoot {
		return errors.New("refusing to remove primary repository checkout")
	}
	if !force {
		dirty, err := IsDirty(realWT)
		if err != nil {
			return fmt.Errorf("cannot verify worktree cleanliness: %w", err)
		}
		if dirty {
			return fmt.Errorf("refusing to remove dirty worktree %s (commit or pass --force)", realWT)
		}
		work, err := IgnoredWork(layout.CheckoutRoot, realWT)
		if err != nil {
			return fmt.Errorf("cannot check %s for ignored files: %w", realWT, err)
		}
		if len(work) > 0 {
			more := ""
			if len(work) > 3 {
				more = fmt.Sprintf(" and %d more", len(work)-3)
				work = work[:3]
			}
			return fmt.Errorf("refusing to remove worktree %s: Git ignores %s%s there, and it would be lost (copy it out or pass --force)", realWT, strings.Join(work, ", "), more)
		}
	}

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", realWT)
	cmd := exec.Command("git", args...)
	cmd.Dir = layout.CheckoutRoot
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove failed: %s", strings.TrimSpace(string(out)))
	}

	if strings.HasPrefix(branch, "kith/") && !strings.HasPrefix(branch, "-") && (force || IsMerged(layout.CheckoutRoot, branch, "HEAD")) {
		del := exec.Command("git", "branch", "-D", "--", branch)
		del.Dir = layout.CheckoutRoot
		del.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		_ = del.Run()
	}
	return nil
}

func resolveCommitRef(repoRoot, ref string) (string, error) {
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\r\n") {
		return "", fmt.Errorf("invalid base ref %q", ref)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("invalid base ref %q: %s", ref, strings.TrimSpace(string(out)))
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" || strings.HasPrefix(sha, "-") {
		return "", fmt.Errorf("invalid resolved commit for base ref %q", ref)
	}
	return sha, nil
}

func branchExists(repoRoot, branch string) bool {
	if strings.HasPrefix(branch, "-") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "show-ref", "--verify", "--quiet", "--", "refs/heads/"+branch)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	return cmd.Run() == nil
}

// carryEnvFiles safely copies small regular .env* files into a newly created Kith worktree
// without following symlinks or overwriting existing files.
func carryEnvFiles(srcRoot, dstRoot string) []string {
	if strings.TrimSpace(os.Getenv("KITH_COPY_ENV")) == "0" {
		return nil
	}
	var copied []string
	for _, name := range envCarryNames {
		src := filepath.Join(srcRoot, name)
		fi, err := os.Lstat(src)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxEnvCarryBytes {
			continue
		}
		dst := filepath.Join(dstRoot, name)
		if copyFileNoFollowExcl(src, dst) == nil {
			copied = append(copied, name)
		}
	}
	return copied
}

func copyFileNoFollowExcl(src, dst string) error {
	srcFile, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer srcFile.Close()
	fi, err := srcFile.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxEnvCarryBytes {
		return errors.New("not a small regular file")
	}
	dstFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dstFile, io.LimitReader(srcFile, maxEnvCarryBytes+1))
	closeErr := dstFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dst)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	return nil
}

func sanitizeToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = unsafeNameRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}
