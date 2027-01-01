package engine

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	Strategy       string `json:"strategy,omitempty"`      // merge | squash | rebase
	CommitMessage  string `json:"commitMessage,omitempty"` // optional message for squash/merge
	DryRun         bool   `json:"dryRun,omitempty"`
	Cleanup        bool   `json:"cleanup,omitempty"` // remove clean source worktree & branch after successful land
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
		_ = e.store.UpsertSession(cloneSessionRecord(s))
	}
	_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, sessionID, "worktree_created", map[string]any{
		"path":      rec.Path,
		"branch":    rec.Branch,
		"copiedEnv": created.CopiedEnv,
	})
	e.mu.Unlock()
	e.invalidateGitCache(layout.CommonGitDir)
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
	canonWT, err := worktree.CanonicalPath(wtPath)
	if err != nil {
		return err
	}

	recs, _ := e.store.LoadWorktrees(layout.CommonGitDir)
	var rec *store.WorktreeRecord
	for i := range recs {
		recCanon, _ := worktree.CanonicalPath(recs[i].Path)
		if recs[i].Path == canonWT || recCanon == canonWT {
			rec = &recs[i]
			break
		}
	}

	e.mu.RLock()
	if !force {
		if rec != nil && rec.Provenance == "adopted" {
			e.mu.RUnlock()
			return fmt.Errorf("refusing to remove adopted worktree %s without --force", canonWT)
		}
		for _, s := range e.sessionsByRepo[layout.CommonGitDir] {
			if s.Status != "active" || s.WorktreePath == "" {
				continue
			}
			sessCanon, _ := worktree.CanonicalPath(s.WorktreePath)
			if s.WorktreePath == canonWT || sessCanon == canonWT {
				e.mu.RUnlock()
				return fmt.Errorf("worktree %s is owned by active session %s", canonWT, s.ID)
			}
		}
	}
	e.mu.RUnlock()

	branch := ""
	if rec != nil {
		branch = rec.Branch
	}
	if rec != nil && rec.Path != "" {
		_, _, _, _ = worktree.RunTrustedHook(layout.CheckoutRoot, canonWT, rec.Branch, "teardown")
	}
	if err := worktree.Remove(layout, canonWT, branch, force); err != nil {
		return err
	}
	_ = e.store.DeleteWorktree(canonWT)
	if rec != nil && rec.Path != canonWT {
		_ = e.store.DeleteWorktree(rec.Path)
	}
	e.invalidateGitCache(layout.CommonGitDir)
	e.broadcast("worktree_removed", layout.CommonGitDir)
	return nil
}

// HandleIntegrate serializes verified merge-queue integration per repository and records results.
func (e *Engine) HandleIntegrate(req IntegrateRequest) (merge.Result, error) {
	layout, err := repo.Discover(req.RepoDir)
	if err != nil {
		return merge.Result{}, err
	}
	// Resolve the primary checkout if called from inside a linked worktree. Ask Git: the stored root
	// is the linked worktree itself when that is where Kith first saw the repository, and merging a
	// branch into its own worktree reports success without merging anything.
	primaryRoot := layout.CheckoutRoot
	if layout.IsLinkedWorktree {
		trees, err := worktree.List(layout)
		if err != nil {
			return merge.Result{}, err
		}
		foundPrimary := false
		for _, t := range trees {
			if t.IsPrimary {
				primaryRoot = t.Path
				foundPrimary = true
				break
			}
		}
		if !foundPrimary {
			return merge.Result{}, fmt.Errorf("could not locate primary checkout for linked worktree %s", layout.CheckoutRoot)
		}
	}
	e.mu.Lock()
	e.ensureRepoLocked(layout)
	cLock, ok := e.commitLocks[layout.CommonGitDir]
	if !ok {
		cLock = &sync.Mutex{}
		e.commitLocks[layout.CommonGitDir] = cLock
	}
	iLock, ok := e.integrateLocks[layout.CommonGitDir]
	if !ok {
		iLock = &sync.Mutex{}
		e.integrateLocks[layout.CommonGitDir] = iLock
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

	// Serialize per-repo integration queue without holding commitLocks during verification runs;
	// merge.Integrate acquires commitLocks only for the brief final promotion step.
	iLock.Lock()
	defer iLock.Unlock()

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
	_ = e.store.UpsertIntegration(intRec)
	e.broadcast("integration_started", layout.CommonGitDir)

	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	res := merge.Integrate(merge.Params{
		PrimaryRoot:   primaryRoot,
		SourceBranch:  srcBranch,
		TargetBranch:  req.TargetBranch,
		VerifyCmd:     req.VerifyCmd,
		VerifyTimeout: timeout,
		SessionID:     req.SessionID,
		Strategy:      req.Strategy,
		CommitMessage: req.CommitMessage,
		DryRun:        req.DryRun,
		PromoteLock:   cLock,
	})

	if !req.DryRun {
		intRec.TargetBranch = res.TargetBranch
		intRec.Status = res.Status
		intRec.ResultCommit = res.ResultCommit
		intRec.ChangedFiles = res.ChangedFiles
		intRec.Diagnostics = res.Diagnostics
		intRec.UpdatedAt = time.Now().UnixMilli()

		_ = e.store.UpsertIntegration(intRec)
		evType := "integration_failed"
		if res.OK {
			evType = "integration_succeeded"
		}
		_, _ = e.store.AppendEvent(layout.CommonGitDir, layout.RepoID, req.SessionID, evType, map[string]any{
			"integrationId": intRec.ID,
			"sourceBranch":  res.SourceBranch,
			"targetBranch":  res.TargetBranch,
			"strategy":      res.Strategy,
			"commit":        res.ResultCommit,
			"changedFiles":  res.ChangedFiles,
			"diagnostics":   res.Diagnostics,
		})

		// Optional post-merge cleanup: remove matching clean managed worktree and source branch.
		if res.OK && req.Cleanup && res.SourceBranch != res.TargetBranch {
			var candidatePath string
			if recs, err := e.store.LoadWorktrees(layout.CommonGitDir); err == nil {
				for _, r := range recs {
					if r.Branch == res.SourceBranch && (r.Provenance == "created" || r.Provenance == "kith") {
						candidatePath = r.Path
						break
					}
				}
			}
			// Fallback to Git's live worktree list in case worktree was registered without provenance row.
			if candidatePath == "" {
				if trees, err := worktree.List(layout); err == nil {
					for _, t := range trees {
						if !t.IsPrimary && t.Branch == res.SourceBranch {
							candidatePath = t.Path
							break
						}
					}
				}
			}
			if candidatePath != "" {
				dirty, err := worktree.IsDirty(candidatePath)
				ignored, ignoredErr := worktree.IgnoredWork(primaryRoot, candidatePath)
				if err == nil && !dirty && ignoredErr == nil && len(ignored) == 0 {
					if rmErr := e.RemoveWorktree(primaryRoot, candidatePath, true); rmErr == nil {
						res.CleanedUp = true
					}
				}
			}
		}

		e.invalidateGitCache(layout.CommonGitDir)
		e.broadcast(evType, layout.CommonGitDir)
	}
	return res, nil
}

// HandleAudit computes read-only collision, cross-branch overlap, and churn hotspots.
func (e *Engine) HandleAudit(repoDir string, days int) (audit.Report, error) {
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return audit.Report{}, err
	}
	events, _ := e.store.QueryEvents(layout.CommonGitDir, 0, "lock_conflict", 500)
	return audit.Run(layout.CheckoutRoot, events, days)
}

// GetAllStatus returns live status for EVERY repository known to kithd (plus any active
// sessions and focusDir/children), enriched in parallel with real Git dirty-file status
// and cross-worktree dirty overlaps without holding the engine mutex during disk or SQLite I/O.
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

	// Only fall back to all globally known repos when focusDir is empty or contains no Git repos itself,
	// so focusing a workspace like ~/work never leaks unrelated repos (e.g. ~/Vault).
	if len(seen) == 0 {
		e.mu.RLock()
		candidateRoots := make([]string, 0, len(e.repos))
		for _, rec := range e.repos {
			if rec.CheckoutRoot != "" {
				candidateRoots = append(candidateRoots, rec.CheckoutRoot)
			}
		}
		e.mu.RUnlock()
		for _, root := range candidateRoots {
			if fi, err := os.Stat(root); err == nil && fi.IsDir() {
				if l, err := repo.Discover(root); err == nil {
					seen[l.CommonGitDir] = l
				}
			}
		}
	}

	// Ensure newly seen repos exist in e.repos without taking e.mu.Lock() on steady-state polls.
	e.mu.RLock()
	needEnsure := false
	for common, l := range seen {
		rec, ok := e.repos[common]
		if !ok || (!l.IsLinkedWorktree && rec.CheckoutRoot != l.CheckoutRoot) || !e.legacyChecked[common] {
			needEnsure = true
			break
		}
	}
	e.mu.RUnlock()
	if needEnsure {
		e.mu.Lock()
		for _, l := range seen {
			e.ensureRepoLocked(l)
		}
		e.mu.Unlock()
	}

	// Snapshot pure in-memory state under RLock (zero disk or SQLite work while locked).
	e.mu.RLock()
	layouts := make([]*repo.Layout, 0, len(seen))
	statuses := make([]RepoStatus, 0, len(seen))
	repoNameByCommon := make(map[string]string, len(seen))
	repoRootByCommon := make(map[string]string, len(seen))
	for _, l := range seen {
		layouts = append(layouts, l)
		statuses = append(statuses, e.repoStatusMemoryLocked(l, now))
		repoNameByCommon[l.CommonGitDir] = filepath.Base(l.CheckoutRoot)
		repoRootByCommon[l.CommonGitDir] = l.CheckoutRoot
	}
	candidateWorkspaces := make([]string, 0, len(e.repos))
	for _, rec := range e.repos {
		if rec.CheckoutRoot != "" {
			candidateWorkspaces = append(candidateWorkspaces, rec.CheckoutRoot)
		}
	}
	enforcement := e.enforcementMode
	if enforcement == "" {
		enforcement = "block"
	}
	startedAt := e.startedAt
	moduleUIs, activeModules := e.snapshotModulesLocked(now)
	e.mu.RUnlock()

	// Batched SQLite reads + HEAD reads outside e.mu.
	e.hydrateRepoStatuses(layouts, statuses)

	commonDirs := make([]string, len(layouts))
	for i, l := range layouts {
		commonDirs[i] = l.CommonGitDir
	}
	var recentEvents []ActivityEvent
	if evs, err := e.store.QueryRecentEventsBatch(commonDirs, 16); err == nil {
		recentEvents = make([]ActivityEvent, 0, len(evs))
		for _, ev := range evs {
			recentEvents = append(recentEvents, ActivityEvent{
				ID:        ev.ID,
				RepoName:  repoNameByCommon[ev.RepoCommonDir],
				RepoRoot:  repoRootByCommon[ev.RepoCommonDir],
				SessionID: ev.SessionID,
				EventType: ev.EventType,
				Payload:   ev.Payload,
				Timestamp: ev.Timestamp,
			})
		}
	}

	var knownWorkspaces []string
	for _, root := range candidateWorkspaces {
		if fi, err := os.Stat(root); err == nil && fi.IsDir() {
			knownWorkspaces = append(knownWorkspaces, root)
		}
	}
	slices.Sort(knownWorkspaces)

	var dbBytes int64
	if fi, err := os.Stat(e.store.Path()); err == nil {
		dbBytes = fi.Size()
	}

	// Enrich every repo in parallel using the stale-while-revalidate Git inspection cache
	// so rapid hook bursts never trigger a git-status fork storm or stall UI callers.
	var wg sync.WaitGroup
	wg.Add(len(statuses))
	for i := range statuses {
		layout := layouts[i]
		go func() {
			defer wg.Done()
			dirtyCount, dirtyFiles, overlaps := e.getGitInspection(layout)
			statuses[i].DirtyCount = dirtyCount
			statuses[i].DirtyFiles = dirtyFiles
			statuses[i].Overlaps = overlaps
		}()
	}
	wg.Wait()

	slices.SortFunc(statuses, func(a, b RepoStatus) int {
		aAlert := len(a.Overlaps) * 100
		bAlert := len(b.Overlaps) * 100
		aScore := aAlert + len(a.Sessions)*20 + len(a.Locks)*5 + a.DirtyCount
		bScore := bAlert + len(b.Sessions)*20 + len(b.Locks)*5 + b.DirtyCount
		if c := cmp.Compare(bScore, aScore); c != 0 {
			return c
		}
		return cmp.Compare(a.CheckoutRoot, b.CheckoutRoot)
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
		Modules:         moduleUIs,
		ActiveModules:   activeModules,
		Repos:           statuses,
		ObservedAt:      now,
	}
}

const (
	gitInspectColdWait = 1500 * time.Millisecond
	gitInspectTimeout  = 2500 * time.Millisecond
	gitDirtyPreviewCap = 12
)

func (e *Engine) invalidateGitCache(commonGitDir string) {
	e.gitCacheMu.Lock()
	if ent, ok := e.gitCache[commonGitDir]; ok {
		ent.updatedAt = time.Time{}
	}
	e.gitCacheMu.Unlock()
}

// getGitInspection returns cached dirty-file & worktree-overlap metadata in <1 ms when fresh,
// serves last-known data immediately while refreshing asynchronously (singleflight) when stale,
// and bounds initial cold scans to gitInspectColdWait so status.all can never stall UI clients.
func (e *Engine) getGitInspection(layout *repo.Layout) (int, []repo.DirtyFile, []repo.WorktreeOverlap) {
	key := layout.CommonGitDir
	ttl := e.gitCacheTTL
	if ttl <= 0 {
		ttl = 15 * time.Second
	}

	e.gitCacheMu.Lock()
	ent, exists := e.gitCache[key]
	if !exists {
		ent = &gitInspectEntry{ready: make(chan struct{}), refreshing: true}
		e.gitCache[key] = ent
		e.gitCacheMu.Unlock()
		go e.refreshGitInspection(layout, ent, false)
		select {
		case <-ent.ready:
		case <-time.After(gitInspectColdWait):
		}
		e.gitCacheMu.Lock()
		dc, df, ov := copyGitInspection(ent)
		e.gitCacheMu.Unlock()
		return dc, df, ov
	}

	if !ent.updatedAt.IsZero() && time.Since(ent.updatedAt) < ttl {
		dc, df, ov := copyGitInspection(ent)
		e.gitCacheMu.Unlock()
		return dc, df, ov
	}

	// Stale (or invalidated): return cached snapshot immediately once seeded,
	// and coalesce at most one background refresh goroutine per repository.
	hasSnapshot := ent.seeded
	if !ent.refreshing {
		ent.refreshing = true
		if !hasSnapshot {
			ent.ready = make(chan struct{})
		}
		go e.refreshGitInspection(layout, ent, hasSnapshot)
	}
	readyCh := ent.ready
	if hasSnapshot {
		dc, df, ov := copyGitInspection(ent)
		e.gitCacheMu.Unlock()
		return dc, df, ov
	}
	e.gitCacheMu.Unlock()

	if readyCh != nil {
		select {
		case <-readyCh:
		case <-time.After(gitInspectColdWait):
		}
	}
	e.gitCacheMu.Lock()
	dc, df, ov := copyGitInspection(ent)
	e.gitCacheMu.Unlock()
	return dc, df, ov
}

func (e *Engine) refreshGitInspection(layout *repo.Layout, ent *gitInspectEntry, notifyOnChange bool) {
	ctx, cancel := context.WithTimeout(context.Background(), gitInspectTimeout)
	defer cancel()

	// Scan primary checkout once with no limit so DetectWorktreeOverlaps reuses it instead of forking twice.
	dirtyCount, allDirty, ok := repo.InspectDirtyFilesContext(ctx, layout.CheckoutRoot, 0)
	var preview []repo.DirtyFile
	if ok {
		if len(allDirty) > gitDirtyPreviewCap {
			preview = append([]repo.DirtyFile(nil), allDirty[:gitDirtyPreviewCap]...)
		} else {
			preview = append([]repo.DirtyFile(nil), allDirty...)
		}
	}

	var overlaps []repo.WorktreeOverlap
	if ok && hasLinkedWorktreesDir(layout.CommonGitDir) {
		if wtEntries, err := worktree.ListContext(ctx, layout); err == nil && len(wtEntries) > 1 {
			roots := make([]string, 0, len(wtEntries))
			for _, w := range wtEntries {
				roots = append(roots, w.Path)
			}
			precomputed := map[string][]repo.DirtyFile{
				layout.CheckoutRoot: allDirty,
			}
			overlaps = repo.DetectWorktreeOverlapsContext(ctx, roots, precomputed)
		}
	}

	e.gitCacheMu.Lock()
	changed := false
	if ok {
		changed = ent.dirtyCount != dirtyCount ||
			!dirtyFilesEqual(ent.dirtyFiles, preview) ||
			!overlapsEqual(ent.overlaps, overlaps)
		ent.dirtyCount = dirtyCount
		ent.dirtyFiles = preview
		ent.overlaps = overlaps
	}
	// Advance updatedAt even after a transient timeout so stalled repos back off for one TTL window.
	ent.updatedAt = time.Now()
	ent.seeded = true
	ent.refreshing = false
	if ent.ready != nil {
		select {
		case <-ent.ready:
		default:
			close(ent.ready)
		}
	}
	e.gitCacheMu.Unlock()

	if notifyOnChange && changed {
		e.broadcast("git_status_changed", layout.CommonGitDir)
	}
}

func hasLinkedWorktreesDir(commonGitDir string) bool {
	entries, err := os.ReadDir(filepath.Join(commonGitDir, "worktrees"))
	return err == nil && len(entries) > 0
}

func copyGitInspection(ent *gitInspectEntry) (int, []repo.DirtyFile, []repo.WorktreeOverlap) {
	var df []repo.DirtyFile
	if len(ent.dirtyFiles) > 0 {
		df = append([]repo.DirtyFile(nil), ent.dirtyFiles...)
	}
	var ov []repo.WorktreeOverlap
	if len(ent.overlaps) > 0 {
		ov = append([]repo.WorktreeOverlap(nil), ent.overlaps...)
	}
	return ent.dirtyCount, df, ov
}

func dirtyFilesEqual(a, b []repo.DirtyFile) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Status != b[i].Status {
			return false
		}
	}
	return true
}

func overlapsEqual(a, b []repo.WorktreeOverlap) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].FilePath != b[i].FilePath || len(a[i].Repos) != len(b[i].Repos) {
			return false
		}
		for j := range a[i].Repos {
			if a[i].Repos[j] != b[i].Repos[j] {
				return false
			}
		}
	}
	return true
}
