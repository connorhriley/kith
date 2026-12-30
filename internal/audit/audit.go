package audit

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
)

const (
	auditTotalTimeout  = 15 * time.Second
	auditGitTimeout    = 3 * time.Second
	auditMaxBranches   = 20
	auditParallelScans = 4
)

// FileCount ranks a file by occurrence count.
type FileCount struct {
	File  string `json:"file"`
	Count int    `json:"count"`
}

// CrossBranchOverlap identifies a file modified on multiple unmerged branches relative to HEAD.
type CrossBranchOverlap struct {
	File     string   `json:"file"`
	Branches []string `json:"branches"`
}

// Report summarizes collision history, cross-branch overlap, and churn hotspots.
type Report struct {
	Repository       string               `json:"repository"`
	Days             int                  `json:"days"`
	ConflictEvents   int                  `json:"conflictEvents"`
	TopConflictFiles []FileCount          `json:"topConflictFiles"`
	CrossBranchFiles []CrossBranchOverlap `json:"crossBranchFiles"`
	HotspotFiles     []FileCount          `json:"hotspotFiles"`
}

// Run computes a read-only audit report from Git history and durable coordination events.
func Run(repoDir string, events []store.EventRecord, days int) (Report, error) {
	if days <= 0 {
		days = 14
	}
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return Report{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), auditTotalTimeout)
	defer cancel()

	conflictCounts := make(map[string]int)
	totalConflicts := 0
	for _, ev := range events {
		if ev.EventType != "lock_conflict" {
			continue
		}
		totalConflicts++
		if fp, ok := ev.Payload["filePath"].(string); ok && fp != "" {
			conflictCounts[fp]++
		} else if pat, ok := ev.Payload["pattern"].(string); ok && pat != "" {
			conflictCounts[pat]++
		}
	}

	// Run churn scan concurrently with branch listing + per-branch overlap scans.
	var churnCounts map[string]int
	var churnWG sync.WaitGroup
	churnWG.Go(func() {
		churnOut, _ := runGitContext(ctx, layout.CheckoutRoot, "log", fmt.Sprintf("--since=%d days ago", days), "--name-only", "--pretty=format:")
		counts := make(map[string]int)
		for _, f := range nonEmptyLines(churnOut) {
			counts[f]++
		}
		churnCounts = counts
	})

	// Cross-branch overlap using distinct branch commits (`HEAD..<branch>`), never shared main ancestors.
	branchOut, _ := runGitContext(ctx, layout.CheckoutRoot, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/heads/")
	_, currentBranch, _ := repo.ReadHead(layout)
	var branches []string
	for _, b := range nonEmptyLines(branchOut) {
		if b == currentBranch {
			continue
		}
		branches = append(branches, b)
		if len(branches) >= auditMaxBranches {
			break
		}
	}

	perBranchFiles := make([][]string, len(branches))
	if len(branches) > 0 {
		sem := make(chan struct{}, auditParallelScans)
		var wg sync.WaitGroup
		for i, b := range branches {
			wg.Add(1)
			go func(idx int, branch string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				diffOut, err := runGitContext(ctx, layout.CheckoutRoot, "log", "--name-only", "--pretty=format:", "HEAD.."+branch)
				if err != nil {
					return
				}
				seen := make(map[string]bool)
				var files []string
				for _, f := range nonEmptyLines(diffOut) {
					if !seen[f] {
						seen[f] = true
						files = append(files, f)
					}
				}
				perBranchFiles[idx] = files
			}(i, b)
		}
		wg.Wait()
	}

	fileBranches := make(map[string][]string)
	for i, files := range perBranchFiles {
		b := branches[i]
		for _, f := range files {
			fileBranches[f] = append(fileBranches[f], b)
		}
	}
	var cross []CrossBranchOverlap
	for f, brs := range fileBranches {
		if len(brs) >= 2 {
			slices.Sort(brs)
			cross = append(cross, CrossBranchOverlap{File: f, Branches: brs})
		}
	}
	slices.SortFunc(cross, func(a, b CrossBranchOverlap) int {
		if c := cmp.Compare(len(b.Branches), len(a.Branches)); c != 0 {
			return c
		}
		return cmp.Compare(a.File, b.File)
	})
	if len(cross) > 15 {
		cross = cross[:15]
	}

	churnWG.Wait()

	return Report{
		Repository:       layout.CheckoutRoot,
		Days:             days,
		ConflictEvents:   totalConflicts,
		TopConflictFiles: topN(conflictCounts, 10),
		CrossBranchFiles: nonNilCross(cross),
		HotspotFiles:     topN(churnCounts, 10),
	}, nil
}

func topN(counts map[string]int, limit int) []FileCount {
	out := make([]FileCount, 0, len(counts))
	for f, c := range counts {
		out = append(out, FileCount{File: f, Count: c})
	}
	slices.SortFunc(out, func(a, b FileCount) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.File, b.File)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func nonNilCross(in []CrossBranchOverlap) []CrossBranchOverlap {
	if in == nil {
		return []CrossBranchOverlap{}
	}
	return in
}

func runGitContext(parent context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, auditGitTimeout)
	defer cancel()
	fullArgs := append([]string{"-c", "core.quotePath=false", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = dir
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return string(out), err
}

func nonEmptyLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}
