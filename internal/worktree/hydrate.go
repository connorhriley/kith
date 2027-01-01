package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/version"
)

const (
	maxWorktreeIncludeEntries = 64
	worktreeHookTimeout       = 5 * time.Minute
)

// RepoHooks holds optional `.kith.toml` worktree setup/teardown hook commands.
type RepoHooks struct {
	Setup    string `json:"setup,omitempty"`
	Teardown string `json:"teardown,omitempty"`
	Verify   string `json:"verify,omitempty"`
}

// ParseRepoHooks reads `.kith.toml` from repoRoot using a minimal safe key/value parser
// supporting `[worktree]` / `[hooks]` sections (`setup = "..."`, `teardown = "..."`, `verify = "..."`).
func ParseRepoHooks(repoRoot string) (RepoHooks, string, error) {
	cfgPath := filepath.Join(repoRoot, ".kith.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RepoHooks{}, "", nil
		}
		return RepoHooks{}, "", err
	}
	var hooks RepoHooks
	section := ""
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		if section != "" && section != "worktree" && section != "hooks" && section != "dispatch" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := unquoteTOMLValue(strings.TrimSpace(v))
		switch key {
		case "setup", "post_create":
			if hooks.Setup == "" {
				hooks.Setup = val
			}
		case "teardown", "pre_remove":
			if hooks.Teardown == "" {
				hooks.Teardown = val
			}
		case "verify", "verify_cmd":
			if hooks.Verify == "" {
				hooks.Verify = val
			}
		}
	}
	sum := sha256.Sum256(raw)
	return hooks, hex.EncodeToString(sum[:]), nil
}

func unquoteTOMLValue(v string) string {
	// Strip trailing inline comment outside quotes.
	if len(v) >= 2 && v[0] == '"' {
		var out strings.Builder
		escaped := false
		for i := 1; i < len(v); i++ {
			c := v[i]
			if escaped {
				switch c {
				case 'n':
					out.WriteByte('\n')
				case 't':
					out.WriteByte('\t')
				case '"', '\\':
					out.WriteByte(c)
				default:
					out.WriteByte(c)
				}
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				return out.String()
			}
			out.WriteByte(c)
		}
	}
	if len(v) >= 2 && v[0] == '\'' {
		if end := strings.IndexByte(v[1:], '\''); end >= 0 {
			return v[1 : 1+end]
		}
	}
	if idx := strings.IndexByte(v, '#'); idx >= 0 {
		v = v[:idx]
	}
	return strings.TrimSpace(v)
}

func trustStorePath() string {
	return filepath.Join(version.StateDir(), "trusted-hooks.json")
}

// TrustRepoHooks explicitly records the current `.kith.toml` SHA-256 digest for repoRoot as trusted.
func TrustRepoHooks(repoRoot string) (RepoHooks, string, error) {
	canon, err := CanonicalPath(repoRoot)
	if err != nil {
		return RepoHooks{}, "", err
	}
	hooks, digest, err := ParseRepoHooks(canon)
	if err != nil {
		return RepoHooks{}, "", err
	}
	if digest == "" {
		return RepoHooks{}, "", fmt.Errorf("no .kith.toml found in %s", canon)
	}
	db := loadTrustMap()
	db[canon] = digest
	if err := saveTrustMap(db); err != nil {
		return RepoHooks{}, "", err
	}
	return hooks, digest, nil
}

// UntrustRepoHooks removes a repository's `.kith.toml` trust entry.
func UntrustRepoHooks(repoRoot string) error {
	canon, err := CanonicalPath(repoRoot)
	if err != nil {
		return err
	}
	db := loadTrustMap()
	delete(db, canon)
	return saveTrustMap(db)
}

// IsRepoHooksTrusted reports whether the current `.kith.toml` digest matches the user's trust store.
func IsRepoHooksTrusted(repoRoot, digest string) bool {
	if digest == "" {
		return false
	}
	canon, err := CanonicalPath(repoRoot)
	if err != nil {
		return false
	}
	db := loadTrustMap()
	return db[canon] == digest
}

func loadTrustMap() map[string]string {
	out := make(map[string]string)
	raw, err := os.ReadFile(trustStorePath())
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func saveTrustMap(db map[string]string) error {
	p := trustStorePath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(db, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", p, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// RunTrustedHook runs a setup or teardown hook from `.kith.toml` ONLY when the repo's exact
// `.kith.toml` digest has been explicitly trusted by the user via `kith worktree trust`.
func RunTrustedHook(primaryRoot, wtPath, branch, kind string) (ran bool, skippedUntrusted bool, out string, err error) {
	hooks, digest, parseErr := ParseRepoHooks(primaryRoot)
	if parseErr != nil || digest == "" {
		return false, false, "", parseErr
	}
	var cmdStr string
	switch kind {
	case "setup":
		cmdStr = strings.TrimSpace(hooks.Setup)
	case "teardown":
		cmdStr = strings.TrimSpace(hooks.Teardown)
	}
	if cmdStr == "" {
		return false, false, "", nil
	}
	if !IsRepoHooksTrusted(primaryRoot, digest) {
		return false, true, "", nil
	}
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = wtPath
	cmd.Env = append(os.Environ(),
		"KITH_PRIMARY_ROOT="+primaryRoot,
		"KITH_WORKTREE_PATH="+wtPath,
		"KITH_BRANCH="+branch,
	)
	done := make(chan struct{})
	var rawOut []byte
	var runErr error
	go func() {
		rawOut, runErr = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
		return true, false, strings.TrimSpace(string(rawOut)), runErr
	case <-time.After(worktreeHookTimeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return true, false, "hook timed out", fmt.Errorf("worktree %s hook timed out", kind)
	}
}

// HydrateWorktreeInclude copies paths listed in `<primaryRoot>/.worktreeinclude` into wtPath
// using instant copy-on-write reflinks on APFS (`cp -cR`) and Btrfs/XFS (`cp --reflink=auto -a`),
// falling back to regular copy safely without ever following symlinks outside primaryRoot.
func HydrateWorktreeInclude(primaryRoot, wtPath string) []string {
	if envOptOut := strings.ToLower(strings.TrimSpace(os.Getenv("KITH_HYDRATE_WORKTREE"))); envOptOut == "0" || envOptOut == "false" {
		return nil
	}
	incPath := filepath.Join(primaryRoot, ".worktreeinclude")
	raw, err := os.ReadFile(incPath)
	if err != nil {
		return nil
	}
	canonRoot, err := CanonicalPath(primaryRoot)
	if err != nil {
		return nil
	}
	var hydrated []string
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(string(raw), "\n") {
		if len(hydrated) >= maxWorktreeIncludeEntries {
			break
		}
		entry := strings.TrimSpace(line)
		if entry == "" || strings.HasPrefix(entry, "#") || strings.HasPrefix(entry, "!") {
			continue
		}
		entry = filepath.Clean(filepath.FromSlash(strings.TrimSuffix(entry, "/")))
		if entry == "." || entry == ".." || filepath.IsAbs(entry) || strings.HasPrefix(entry, ".."+string(os.PathSeparator)) || entry == ".git" || strings.HasPrefix(entry, ".git"+string(os.PathSeparator)) {
			continue
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		src := filepath.Join(canonRoot, entry)
		fi, err := os.Lstat(src)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		// Double-check src stays inside canonRoot.
		relCheck, relErr := filepath.Rel(canonRoot, src)
		if relErr != nil || strings.HasPrefix(relCheck, "..") {
			continue
		}
		dst := filepath.Join(wtPath, entry)
		if _, err := os.Lstat(dst); err == nil {
			continue // Never overwrite tracked or already-existing files in worktree.
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			continue
		}
		if err := reflinkCopy(src, dst, fi.IsDir()); err == nil {
			hydrated = append(hydrated, filepath.ToSlash(entry))
		}
	}
	return hydrated
}

func reflinkCopy(src, dst string, isDir bool) error {
	switch runtime.GOOS {
	case "darwin":
		// APFS instant zero-copy clonefile; falls back cleanly to standard copy on non-APFS volumes.
		args := []string{"-cR", "--", src, dst}
		if !isDir {
			args = []string{"-c", "--", src, dst}
		}
		if err := exec.Command("/bin/cp", args...).Run(); err == nil {
			return nil
		}
	case "linux":
		if err := exec.Command("cp", "--reflink=auto", "-a", "--", src, dst).Run(); err == nil {
			return nil
		}
	}
	if !isDir {
		return copyFileNoFollow(src, dst)
	}
	return copyDirFallback(src, dst)
}

func copyFileNoFollow(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		_ = os.Remove(dst)
		return cpErr
	}
	return closeErr
}

func copyDirFallback(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			return nil // Skip symlinks for safety.
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFileNoFollow(p, target)
	})
}
