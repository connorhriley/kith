package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/connorhriley/kith/internal/audit"
	"github.com/connorhriley/kith/internal/merge"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/version"
	"github.com/connorhriley/kith/internal/worktree"
)

// IntegrateRequest integrates a branch into the primary checkout via staged verification.
type IntegrateRequest struct {
	RepoDir        string `json:"repoDir"`
	SessionID      string `json:"sessionId,omitempty"`
	SourceBranch   string `json:"sourceBranch"`
	TargetBranch   string `json:"targetBranch,omitempty"`
	VerifyCmd      string `json:"verifyCmd,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

// SetWorkflowMode sets the repo's workflow mode ("main" or "worktrees").
func (e *Engine) SetWorkflowMode(repoDir, mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m != "main" && m != "worktrees" {
		return "", fmt.Errorf("workflow mode must be 'main' or 'worktrees' (got %q)", mode)
	}
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	rec := e.ensureRepoLocked(layout)
	rec.WorkflowMode = m
	rec.UpdatedAt = time.Now().UnixMilli()
	err = e.store.UpsertRepo(*rec)
	e.mu.Unlock()
	if err != nil {
		return "", err
	}
	e.broadcast("mode_changed", layout.CommonGitDir)
	return m, nil
}

// CreateWorktree creates an isolated Kith-managed worktree outside the engine mutex
// (never holding the state lock across git subprocesses!) and records it cleanly.
func (e *Engine) CreateWorktree(repoDir, sessionID, baseRef string) (*store.WorktreeRecord, error) {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sessionID) == "" {
		sessionID = shortID("wt")
	}
	created, err := worktree.Create(layout, sessionID, baseRef)
	if err != nil {
		return nil, err
	}
	rec := store.WorktreeRecord{
		Path:          created.Path,
		RepoCommonDir: layout.CommonGitDir,
		SessionID:     sessionID,
		Branch:        created.Branch,
		Provenance:    "created",
		BaseSHA:       created.BaseSHA,
		CreatedAt:     time.Now().UnixMilli(),
	}
	e.mu.Lock()
	e.ensureRepoLocked(layout)
	_ = e.store.UpsertWorktree(rec)
	if s, ok := e.sessions[sessionID]; ok {
		s.WorktreePath = rec.Path
		s.Branch = rec.Branch
		_ = e.store.UpsertSession(*s)
	}
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sessionID, "worktree_created", map[string]any{
		"path":      rec.Path,
		"branch":    rec.Branch,
		"copiedEnv": created.CopiedEnv,
	})
	e.mu.Unlock()
	e.broadcast("worktree_created", layout.CommonGitDir)
	return &rec, nil
}

// ListWorktrees combines live Git worktrees with persisted provenance records.
func (e *Engine) ListWorktrees(repoDir string) ([]worktree.Entry, []store.WorktreeRecord, error) {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return nil, nil, err
	}
	gitEntries, err := worktree.List(layout)
	if err != nil {
		return nil, nil, err
	}
	e.mu.RLock()
	recs, _ := e.store.LoadWorktrees(layout.CommonGitDir)
	e.mu.RUnlock()
	return gitEntries, recs, nil
}

// RemoveWorktree safely removes a Kith-managed worktree (refusing adopted/active/dirty without force).
func (e *Engine) RemoveWorktree(repoDir, wtPath string, force bool) error {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return err
	}
	e.mu.RLock()
	recs, _ := e.store.LoadWorktrees(layout.CommonGitDir)
	var rec *store.WorktreeRecord
	for i := range recs {
		if recs[i].Path == wtPath {
			rec = &recs[i]
			break
		}
	}
	if !force {
		if rec != nil && rec.Provenance == "adopted" {
			e.mu.RUnlock()
			return fmt.Errorf("refusing to remove adopted worktree %s without --force", wtPath)
		}
		for _, s := range e.sessions {
			if s.Status == "active" && s.WorktreePath == wtPath {
				e.mu.RUnlock()
				return fmt.Errorf("worktree %s is owned by active session %s", wtPath, s.ID)
			}
		}
	}
	e.mu.RUnlock()

	branch := ""
	if rec != nil {
		branch = rec.Branch
	}
	if err := worktree.Remove(layout, wtPath, branch, force); err != nil {
		return err
	}
	e.mu.Lock()
	_ = e.store.DeleteWorktree(wtPath)
	e.mu.Unlock()
	e.broadcast("worktree_removed", layout.CommonGitDir)
	return nil
}

// HandleIntegrate serializes verified merge-queue integration per repository and records results.
func (e *Engine) HandleIntegrate(req IntegrateRequest) (merge.Result, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return merge.Result{}, err
	}
	// Resolve primary checkout root if called from inside a linked worktree.
	primaryRoot := layout.CheckoutRoot
	e.mu.Lock()
	rec := e.ensureRepoLocked(layout)
	if !layout.IsLinkedWorktree {
		primaryRoot = layout.CheckoutRoot
	} else if rec.CheckoutRoot != "" {
		primaryRoot = rec.CheckoutRoot
	}
	cLock, ok := e.commitLocks[layout.CommonGitDir]
	if !ok {
		cLock = &sync.Mutex{}
		e.commitLocks[layout.CommonGitDir] = cLock
	}
	srcBranch := strings.TrimSpace(req.SourceBranch)
	if srcBranch == "" && req.SessionID != "" {
		if s, ok := e.sessions[req.SessionID]; ok && s.Branch != "" {
			srcBranch = s.Branch
		}
	}
	e.mu.Unlock()

	if srcBranch == "" {
		_, b, _ := repo.ReadHead(layout)
		srcBranch = b
	}

	// Serialize per-repo integration queue.
	cLock.Lock()
	defer cLock.Unlock()

	now := time.Now().UnixMilli()
	intRec := store.IntegrationRecord{
		ID:            shortID("int"),
		RepoCommonDir: layout.CommonGitDir,
		SessionID:     req.SessionID,
		SourceBranch:  srcBranch,
		TargetBranch:  req.TargetBranch,
		Status:        "verifying",
		VerifyCmd:     req.VerifyCmd,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	e.mu.Lock()
	_ = e.store.UpsertIntegration(intRec)
	e.mu.Unlock()
	e.broadcast("integration_started", layout.CommonGitDir)

	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	res := merge.Integrate(merge.Params{
		PrimaryRoot:   primaryRoot,
		SourceBranch:  srcBranch,
		TargetBranch:  req.TargetBranch,
		VerifyCmd:     req.VerifyCmd,
		VerifyTimeout: timeout,
		SessionID:     req.SessionID,
	})

	intRec.TargetBranch = res.TargetBranch
	intRec.Status = res.Status
	intRec.ResultCommit = res.ResultCommit
	intRec.ChangedFiles = res.ChangedFiles
	intRec.Diagnostics = res.Diagnostics
	intRec.UpdatedAt = time.Now().UnixMilli()

	e.mu.Lock()
	_ = e.store.UpsertIntegration(intRec)
	evType := "integration_failed"
	if res.OK {
		evType = "integration_succeeded"
	}
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, req.SessionID, evType, map[string]any{
		"integrationId": intRec.ID,
		"sourceBranch":  res.SourceBranch,
		"targetBranch":  res.TargetBranch,
		"commit":        res.ResultCommit,
		"changedFiles":  res.ChangedFiles,
		"diagnostics":   res.Diagnostics,
	})
	e.mu.Unlock()
	e.broadcast(evType, layout.CommonGitDir)
	return res, nil
}

// HandleAudit computes read-only collision, cross-branch overlap, and churn hotspots.
func (e *Engine) HandleAudit(repoDir string, days int) (audit.Report, error) {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return audit.Report{}, err
	}
	e.mu.RLock()
	events, _ := e.store.QueryEvents(layout.CommonGitDir, 0, "lock_conflict", 500)
	e.mu.RUnlock()
	return audit.Run(layout.CheckoutRoot, events, days)
}

// GetAllStatus returns live status for EVERY repository known to kithd (plus any active
// sessions and focusDir/children), enriched in parallel with real Git dirty-file status
// and cross-worktree dirty overlaps (off the hook hot path).
func (e *Engine) GetAllStatus(focusDir string) WorkspaceStatus {
	now := time.Now().UnixMilli()
	seen := make(map[string]*repo.Layout)

	if strings.TrimSpace(focusDir) != "" {
		if l, err := repo.Discover(focusDir); err == nil {
			seen[l.CommonGitDir] = l
		} else {
			for _, child := range repo.DiscoverChildren(focusDir) {
				seen[child.CommonGitDir] = child
			}
		}
	}

	e.mu.Lock()
	for _, l := range seen {
		e.ensureRepoLocked(l)
	}
	// Only fall back to all globally known repos when focusDir is empty or contains no Git repos itself,
	// so focusing a workspace like /Users/user/Briefed never leaks unrelated repos (e.g. ~/Vault).
	if len(seen) == 0 {
		for common, rec := range e.repos {
			if _, ok := seen[common]; ok {
				continue
			}
			if fi, err := os.Stat(rec.CheckoutRoot); err == nil && fi.IsDir() {
				if l, err := repo.Discover(rec.CheckoutRoot); err == nil {
					seen[l.CommonGitDir] = l
				}
			}
		}
	}
	layouts := make([]*repo.Layout, 0, len(seen))
	statuses := make([]RepoStatus, 0, len(seen))
	var recentEvents []ActivityEvent
	for _, l := range seen {
		layouts = append(layouts, l)
		statuses = append(statuses, e.repoStatusLocked(l))
		if evs, err := e.store.QueryEvents(l.CommonGitDir, 0, "", 12); err == nil {
			rName := filepath.Base(l.CheckoutRoot)
			for _, ev := range evs {
				recentEvents = append(recentEvents, ActivityEvent{
					ID:        ev.ID,
					RepoName:  rName,
					RepoRoot:  l.CheckoutRoot,
					SessionID: ev.SessionID,
					EventType: ev.EventType,
					Payload:   ev.Payload,
					Timestamp: ev.Timestamp,
				})
			}
		}
	}
	var knownWorkspaces []string
	for _, rec := range e.repos {
		if rec.CheckoutRoot != "" {
			if fi, err := os.Stat(rec.CheckoutRoot); err == nil && fi.IsDir() {
				knownWorkspaces = append(knownWorkspaces, rec.CheckoutRoot)
			}
		}
	}
	sort.Strings(knownWorkspaces)
	enforcement := e.enforcementMode
	if enforcement == "" {
		enforcement = "block"
	}
	startedAt := e.startedAt
	e.mu.Unlock()

	sort.Slice(recentEvents, func(i, j int) bool {
		if recentEvents[i].Timestamp != recentEvents[j].Timestamp {
			return recentEvents[i].Timestamp > recentEvents[j].Timestamp
		}
		return recentEvents[i].ID > recentEvents[j].ID
	})
	if len(recentEvents) > 16 {
		recentEvents = recentEvents[:16]
	}

	var dbBytes int64
	if fi, err := os.Stat(e.store.Path()); err == nil {
		dbBytes = fi.Size()
	}

	// Enrich every repo in parallel with real Git dirty files & worktree overlaps (no lock held).
	var wg sync.WaitGroup
	wg.Add(len(statuses))
	for i := range statuses {
		i := i
		layout := layouts[i]
		go func() {
			defer wg.Done()
			dirtyCount, dirtyFiles := repo.InspectDirtyFiles(layout.CheckoutRoot, 12)
			statuses[i].DirtyCount = dirtyCount
			statuses[i].DirtyFiles = dirtyFiles
			if wtEntries, err := worktree.List(layout); err == nil && len(wtEntries) > 1 {
				roots := make([]string, 0, len(wtEntries))
				for _, w := range wtEntries {
					roots = append(roots, w.Path)
				}
				statuses[i].Overlaps = repo.DetectWorktreeOverlaps(roots)
			}
		}()
	}
	wg.Wait()

	sort.Slice(statuses, func(i, j int) bool {
		a, b := statuses[i], statuses[j]
		aAlert := len(a.Overlaps) * 100
		bAlert := len(b.Overlaps) * 100
		aScore := aAlert + len(a.Sessions)*20 + len(a.Locks)*5 + a.DirtyCount
		bScore := bAlert + len(b.Sessions)*20 + len(b.Locks)*5 + b.DirtyCount
		if aScore != bScore {
			return aScore > bScore
		}
		return a.CheckoutRoot < b.CheckoutRoot
	})

	return WorkspaceStatus{
		TargetDir:       focusDir,
		MultiRepo:       len(statuses) > 1,
		EnforcementMode: enforcement,
		Daemon: &DaemonInfo{
			Version:   version.Version,
			PID:       os.Getpid(),
			StartedAt: startedAt,
			DBBytes:   dbBytes,
		},
		KnownWorkspaces: knownWorkspaces,
		RecentEvents:    recentEvents,
		Repos:           statuses,
		ObservedAt:      now,
	}
}
