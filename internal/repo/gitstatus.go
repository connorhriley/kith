package repo

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxParallelWorktreeScans = 4
)

// DirtyFile describes one uncommitted file in a repository checkout.
type DirtyFile struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	ModTimeMs int64  `json:"modTimeMs,omitempty"`
}

// WorktreeOverlap identifies a file modified with differing contents across 2+ linked worktrees.
type WorktreeOverlap struct {
	FilePath string   `json:"filePath"`
	Repos    []string `json:"repos"`
}

// InspectDirtyFilesContext runs a context-bounded git status scan and reports whether it succeeded.
func InspectDirtyFilesContext(ctx context.Context, repoRoot string, limit int) (total int, files []DirtyFile, ok bool) {
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	cmd.Dir = repoRoot
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return 0, nil, false
	}
	parts := strings.Split(string(out), "\x00")
	seen := make(map[string]bool)
	var all []DirtyFile
	for i := 0; i < len(parts); i++ {
		rec := parts[i]
		if len(rec) < 4 {
			continue
		}
		status := strings.TrimSpace(rec[:2])
		rel := filepath.ToSlash(rec[3:])
		if strings.ContainsAny(rec[:2], "RC") && i+1 < len(parts) {
			i++
		}
		if rel == "" || rel == ".coord" || strings.HasPrefix(rel, ".coord/") || seen[rel] {
			continue
		}
		seen[rel] = true
		var mtime int64
		if fi, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(rel))); err == nil {
			mtime = fi.ModTime().UnixMilli()
		}
		all = append(all, DirtyFile{Path: rel, Status: status, ModTimeMs: mtime})
	}
	total = len(all)
	slices.SortFunc(all, func(a, b DirtyFile) int {
		if c := cmp.Compare(b.ModTimeMs, a.ModTimeMs); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return total, all, true
}

// DetectWorktreeOverlapsContext scans linked worktrees in parallel (reusing any precomputed checkout scans).
func DetectWorktreeOverlapsContext(ctx context.Context, worktreeRoots []string, precomputed map[string][]DirtyFile) []WorktreeOverlap {
	if len(worktreeRoots) < 2 {
		return nil
	}
	results := make([][]DirtyFile, len(worktreeRoots))
	sem := make(chan struct{}, maxParallelWorktreeScans)
	var wg sync.WaitGroup
	for i, root := range worktreeRoots {
		if pre, ok := precomputed[root]; ok {
			results[i] = pre
			continue
		}
		wg.Add(1)
		go func(idx int, r string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			_, files, _ := InspectDirtyFilesContext(ctx, r, 0)
			results[idx] = files
		}(i, root)
	}
	wg.Wait()

	byFile := make(map[string][]string)
	for i, root := range worktreeRoots {
		for _, f := range results[i] {
			byFile[f.Path] = append(byFile[f.Path], root)
		}
	}
	var overlaps []WorktreeOverlap
	for rel, roots := range byFile {
		if len(roots) < 2 {
			continue
		}
		if !allContentsIdentical(roots, rel) {
			slices.Sort(roots)
			overlaps = append(overlaps, WorktreeOverlap{FilePath: rel, Repos: roots})
		}
	}
	slices.SortFunc(overlaps, func(a, b WorktreeOverlap) int {
		return cmp.Compare(a.FilePath, b.FilePath)
	})
	return overlaps
}

func allContentsIdentical(roots []string, rel string) bool {
	var first string
	for i, root := range roots {
		h, ok := hashFileSmall(filepath.Join(root, filepath.FromSlash(rel)))
		if !ok {
			return false
		}
		if i == 0 {
			first = h
		} else if h != first {
			return false
		}
	}
	return true
}

func hashFileSmall(abs string) (string, bool) {
	fi, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "absent", true
		}
		return "", false
	}
	if !fi.Mode().IsRegular() || fi.Size() > 8*1024*1024 {
		return "", false
	}
	f, err := os.Open(abs)
	if err != nil {
		return "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
