package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/install"
)

// FormatStatusHuman renders a clean, attention-first terminal summary for a repo or multi-repo workspace.
func FormatStatusHuman(ws engine.WorkspaceStatus) string {
	if len(ws.Repos) == 0 {
		return fmt.Sprintf("Kith  %s  (no Git repository found)\n", ws.TargetDir)
	}
	var b strings.Builder
	if ws.MultiRepo {
		fmt.Fprintf(&b, "Kith workspace  %s  (%d repositories)\n\n", ws.TargetDir, len(ws.Repos))
		var idle []string
		for _, r := range ws.Repos {
			if len(r.Sessions) == 0 && len(r.Locks) == 0 && len(r.Tasks) == 0 {
				idle = append(idle, filepath.Base(r.CheckoutRoot))
				continue
			}
			writeRepoSection(&b, r)
			b.WriteByte('\n')
		}
		if len(idle) > 0 {
			fmt.Fprintf(&b, "Idle repos (%d): %s\n", len(idle), strings.Join(idle, ", "))
		}
		return b.String()
	}
	writeRepoSection(&b, ws.Repos[0])
	return b.String()
}

func writeRepoSection(b *strings.Builder, r engine.RepoStatus) {
	branchPart := ""
	if r.Branch != "" {
		branchPart = ", " + r.Branch
	}
	fmt.Fprintf(b, "Kith  %s  [%s mode%s]\n", r.CheckoutRoot, r.WorkflowMode, branchPart)

	if len(r.Sessions) == 0 {
		fmt.Fprintf(b, "  Active sessions: none (daemon armed)\n")
	} else {
		fmt.Fprintf(b, "  Active sessions (%d):\n", len(r.Sessions))
		for _, s := range r.Sessions {
			age := relativeAge(r.ObservedAt, s.LastSeenAt)
			line := fmt.Sprintf("    %s [%s, pid %d, %s]", s.ID, s.Client, s.PID, age)
			if len(s.RecentFiles) > 0 {
				tail := s.RecentFiles
				if len(tail) > 4 {
					tail = tail[len(tail)-4:]
				}
				line += " | recent: " + strings.Join(tail, ", ")
			}
			fmt.Fprintln(b, line)
		}
	}

	if len(r.Locks) > 0 {
		fmt.Fprintf(b, "  Active claims (%d):\n", len(r.Locks))
		for i, l := range r.Locks {
			if i >= 15 {
				fmt.Fprintf(b, "    ... +%d more claims\n", len(r.Locks)-15)
				break
			}
			fmt.Fprintf(b, "    %s -> %s\n", l.OwnerSessionID, l.Pattern)
		}
	}

	if len(r.Tasks) > 0 {
		fmt.Fprintf(b, "  Open tasks (%d):\n", len(r.Tasks))
		for _, t := range r.Tasks {
			owner := t.OwnerSessionID
			if owner == "" {
				owner = "unclaimed"
			}
			fmt.Fprintf(b, "    [%s] %s (%s)\n", t.Status, t.Title, owner)
		}
	}

	if len(r.Handoffs) > 0 {
		h := r.Handoffs[0]
		fmt.Fprintf(b, "  Recent handoffs (%d): [%s by %s] %s\n", len(r.Handoffs), h.Kind, h.SessionID, singleLine(h.Summary, 100))
	}

	if len(r.Mutexes) > 0 || len(r.Ports) > 0 {
		fmt.Fprintf(b, "  Resources: %d mutex(es), %d port(s)\n", len(r.Mutexes), len(r.Ports))
		for _, m := range r.Mutexes {
			if m.MaxHoldExceeded {
				fmt.Fprintf(b, "    %s: %s has held this past its %ds limit, so the next agent can have it soon\n", m.Name, m.OwnerSessionID, m.MaxHoldSeconds)
			}
		}
	}
}

// FormatReportHuman renders install / uninstall / doctor output concisely.
func FormatReportHuman(title string, rep install.Report) string {
	var b strings.Builder
	passCount, failCount := 0, 0
	for _, c := range rep.Checks {
		if c.OK {
			passCount++
		} else {
			failCount++
		}
	}
	verdict := "passed"
	if !rep.OK {
		verdict = "failed"
	}
	fmt.Fprintf(&b, "%s: %s (%d passed, %d failed)\n", title, verdict, passCount, failCount)
	for _, c := range rep.Checks {
		tag := "pass"
		if !c.OK {
			tag = "fail"
		}
		fmt.Fprintf(&b, "  %-4s  %-18s  %s\n", tag, c.Name, c.Detail)
	}
	return b.String()
}

func relativeAge(nowMs, thenMs int64) string {
	d := time.Duration(nowMs-thenMs) * time.Millisecond
	if d < 15*time.Second {
		return "just now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh ago", int(d.Hours()))
}

func singleLine(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}
