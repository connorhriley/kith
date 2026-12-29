package audit

import (
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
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

	// Cross-branch overlap using distinct branch commits (`HEAD..<branch>`), never shared main ancestors.
	branchOut, _ := runGit(layout.CheckoutRoot, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/heads/")
	_, currentBranch, _ := repo.ReadHead(layout)
	fileBranches := make(map[string][]string)
	checked := 0
	for _, b := range nonEmptyLines(branchOut) {
		if b == currentBranch {
			continue
		}
		if checked >= 20 {
			break
		}
		checked++
		diffOut, err := runGit(layout.CheckoutRoot, "log", "--name-only", "--pretty=format:", "HEAD.."+b)
		if err != nil {
			continue
		}
		seen := make(map[string]bool)
		for _, f := range nonEmptyLines(diffOut) {
			if !seen[f] {
				seen[f] = true
				fileBranches[f] = append(fileBranches[f], b)
			}
		}
	}
	var cross []CrossBranchOverlap
	for f, brs := range fileBranches {
		if len(brs) >= 2 {
			sort.Strings(brs)
			cross = append(cross, CrossBranchOverlap{File: f, Branches: brs})
		}
	}
	sort.Slice(cross, func(i, j int) bool {
		if len(cross[i].Branches) != len(cross[j].Branches) {
			return len(cross[i].Branches) > len(cross[j].Branches)
		}
		return cross[i].File < cross[j].File
	})
	if len(cross) > 15 {
		cross = cross[:15]
	}

	// Commit churn hotspots over the last N days.
	churnOut, _ := runGit(layout.CheckoutRoot, "log", fmt.Sprintf("--since=%d days ago", days), "--name-only", "--pretty=format:")
	churnCounts := make(map[string]int)
	for _, f := range nonEmptyLines(churnOut) {
		churnCounts[f]++
	}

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
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].File < out[j].File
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

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}
