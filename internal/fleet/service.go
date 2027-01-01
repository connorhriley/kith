package fleet

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/glob"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/version"
	"github.com/connorhriley/kith/internal/worktree"
)

const (
	defaultMaxConcurrent = 2
	defaultRunTimeout    = 30 * time.Minute
	verifyTimeout        = 10 * time.Minute
	cancelWait           = 6 * time.Second
)

// DispatchRequest enqueues a new isolated worktree task in Kith Fleet.
type DispatchRequest struct {
	RepoDir     string   `json:"repoDir"`
	Title       string   `json:"title,omitempty"`
	Prompt      string   `json:"prompt"`
	Runner      string   `json:"runner,omitempty"` // claude | codex | gemini | cmd
	CustomCmd   string   `json:"customCmd,omitempty"`
	ScopeGlobs  []string `json:"scopeGlobs,omitempty"`
	VerifyCmd   string   `json:"verifyCmd,omitempty"`
	NoVerify    bool     `json:"noVerify,omitempty"`    // run no check, even if the repository has one
	LandingMode string   `json:"landingMode,omitempty"` // hold (default) | auto_merge
	Strategy    string   `json:"strategy,omitempty"`    // squash (default) | merge | rebase
	Parallel    bool     `json:"parallel,omitempty"`    // allow empty-scope task to run alongside others
	Yolo        bool     `json:"yolo,omitempty"`
}

// LandRequest merges a ready_to_merge run cleanly into its target branch.
type LandRequest struct {
	RunID         string `json:"runId"`
	TargetBranch  string `json:"targetBranch,omitempty"`
	Strategy      string `json:"strategy,omitempty"` // squash | merge | rebase
	CommitMessage string `json:"commitMessage,omitempty"`
	Cleanup       *bool  `json:"cleanup,omitempty"` // default true
}

// Service runs the kith-fleet sidecar daemon:
// - Subscribes to kithd.sock for instant state updates
// - Registers as the `fleet` module and publishes calm declarative menu overlays
// - Discovers zero-config OS agents alongside Core sessions
// - Schedules and supervises scope-aware parallel worktree runs
// - Serves a local Unix socket (`kith-fleet.sock`) for the TUI, macOS SwiftUI HUD, CLI, and `module.action`
type Service struct {
	coreSock  string
	fleetSock string
	logsDir   string
	store     *Store
	client    *daemon.Client

	mu            sync.Mutex
	maxConcurrent int
	activeCancels map[string]context.CancelFunc // runID -> cancel
	activeDone    map[string]chan struct{}      // runID -> closed once its worker has fully stopped
	discover      func() []moduleapi.DiscoveredAgent
	signIns       signInChecks
	changes       map[string]lineCounts // by checkout and files
	landing       map[string]bool       // runs being integrated; they can no longer be cancelled
	lockFile      *os.File              // held while this process owns the Fleet database and socket
	listener      net.Listener
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	schedCh       chan struct{}
	refreshCh     chan struct{}
	lastDiscCache []moduleapi.DiscoveredAgent
	lastDiscAt    time.Time
	lastMenuUI    string               // last overlay kithd accepted; reconcileLoop only
	republish     atomic.Bool          // set on (re)connect to force a fresh overlay
	fromUser      func(net.Conn) error // refuses requests that only the user may make
	forecast      forecasts
	prs           pullRequests
}

// Options configures a kith-fleet sidecar service.
type Options struct {
	CoreSocket    string
	FleetSocket   string
	DBPath        string
	LogsDir       string
	MaxConcurrent int
	Discover      func() []moduleapi.DiscoveredAgent // finds live agents; default proc.DiscoverAgents
	FromUser      func(net.Conn) error               // refuses requests that only the user may make
}

// StartService launches the kith-fleet sidecar daemon.
func StartService(ctx context.Context, opts Options) (*Service, error) {
	coreSock := opts.CoreSocket
	if coreSock == "" {
		coreSock = version.SocketPath()
	}
	fleetSock := opts.FleetSocket
	if fleetSock == "" {
		fleetSock = version.FleetSocketPath()
	}
	dbPath := opts.DBPath
	if dbPath == "" {
		dbPath = version.FleetDBPath()
	}
	logsDir := opts.LogsDir
	if logsDir == "" {
		logsDir = version.FleetLogsDir()
	}
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(fleetSock), 0o700); err != nil {
		return nil, err
	}
	if opts.Discover == nil {
		opts.Discover = proc.DiscoverAgents
	}
	// One daemon per database: a second one must not mark live runs as crashed or take over the socket.
	lockFile, err := acquireDaemonLock(dbPath + ".lock")
	if err != nil {
		return nil, err
	}
	st, err := OpenStore(dbPath)
	if err != nil {
		_ = lockFile.Close()
		return nil, err
	}

	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		if raw := st.GetConfig("max_concurrent"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				maxConc = n
			}
		}
	}
	if maxConc <= 0 {
		maxConc = defaultMaxConcurrent
	}

	// Mark any runs left in `running` state from a previous crashed fleet daemon as `needs_review`.
	if prev, err := st.ListRuns(100); err == nil {
		for _, r := range prev {
			if r.Status == RunRunning {
				r.Status = RunNeedsReview
				r.StatusDetail = "Fleet restarted in the middle of this. What it had done is still here"
				r.FinishedAt = time.Now().UnixMilli()
				abandonMerge(&r)
				_ = st.UpsertRun(r)
			}
		}
	}

	_ = os.Remove(fleetSock)
	prevMask := unix.Umask(0o177)
	ln, err := net.Listen("unix", fleetSock)
	unix.Umask(prevMask)
	if err != nil {
		_ = st.Close()
		_ = lockFile.Close()
		return nil, fmt.Errorf("listen %s: %w", fleetSock, err)
	}
	_ = os.Chmod(fleetSock, 0o600)

	runCtx, cancel := context.WithCancel(ctx)
	s := &Service{
		coreSock:      coreSock,
		fleetSock:     fleetSock,
		logsDir:       logsDir,
		store:         st,
		client:        daemon.NewClient(coreSock),
		maxConcurrent: maxConc,
		activeCancels: make(map[string]context.CancelFunc),
		activeDone:    make(map[string]chan struct{}),
		landing:       make(map[string]bool),
		discover:      opts.Discover,
		lockFile:      lockFile,
		listener:      ln,
		cancel:        cancel,
		schedCh:       make(chan struct{}, 1),
		refreshCh:     make(chan struct{}, 1),
	}
	s.fromUser = opts.FromUser
	if s.fromUser == nil {
		s.fromUser = s.peerIsUser
	}

	// Accept loop on kith-fleet.sock.
	s.wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				if runCtx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			s.wg.Go(func() {
				s.handleConn(runCtx, conn)
			})
		}
	})

	// Subscribe to kithd.sock for instant event-driven scheduling & UI overlay refresh.
	s.wg.Go(func() { s.coreSubscriberLoop(runCtx) })

	// Periodic heartbeat, module registration, discovery refresh, and scheduler wakeup.
	s.wg.Go(func() { s.reconcileLoop(runCtx) })

	go func() {
		<-runCtx.Done()
		_ = ln.Close()
	}()

	s.registerWithCore()
	s.triggerRefresh()
	s.triggerSchedule()
	return s, nil
}

// peerIsUser lets kithd through, which has already checked whoever it speaks for.
func (s *Service) peerIsUser(conn net.Conn) error {
	var core daemon.PingResult
	_ = s.client.Call("ping", nil, &core)
	return daemon.PeerIsUser(conn, core.PID)
}

// Stop shuts down the Fleet daemon cleanly and unregisters from kithd.
func (s *Service) Stop() {
	s.cancel()
	_ = s.listener.Close()
	s.mu.Lock()
	for _, fn := range s.activeCancels {
		fn()
	}
	s.mu.Unlock()
	// Hold, unlike Call, doesn't start Core again just to say goodbye to it.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var ignored map[string]any
	_ = s.client.Hold(ctx, "module.unregister", map[string]string{"name": "fleet"}, &ignored)
}

// Wait blocks until all Fleet goroutines finish and cleans up the socket and SQLite store.
func (s *Service) Wait() {
	s.wg.Wait()
	_ = os.Remove(s.fleetSock)
	_ = s.store.Close()
	_ = s.lockFile.Close()
}

// ErrAlreadyRunning reports that another kith-fleet daemon owns the database.
var ErrAlreadyRunning = errors.New("another kith-fleet daemon is already running")

func acquireDaemonLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return f, nil
}

// EnqueueRun creates a new queued RunRecord, persists it, and wakes the scope-aware scheduler.
func (s *Service) EnqueueRun(req DispatchRequest) (RunRecord, error) {
	repoDir := strings.TrimSpace(req.RepoDir)
	if repoDir == "" {
		repoDir, _ = os.Getwd()
	}
	layout, err := repo.Discover(repoDir)
	if err != nil {
		return RunRecord{}, fmt.Errorf("not a git repository: %w", err)
	}
	// Runs land in the primary checkout, so start them there too. Starting from a linked worktree's branch
	// would carry that branch's unmerged commits along.
	if layout, err = primaryCheckout(layout); err != nil {
		return RunRecord{}, err
	}
	prompt := strings.TrimSpace(req.Prompt)
	customCmd := strings.TrimSpace(req.CustomCmd)
	runner := strings.ToLower(strings.TrimSpace(req.Runner))
	if runner == "" {
		if customCmd != "" {
			runner = "cmd"
		} else if prefs := s.store.GetRepoPrefs(layout.CommonGitDir); prefs.DefaultRunner != "" {
			runner = prefs.DefaultRunner
		} else {
			runner = "claude"
			for _, r := range DetectRunners() {
				if r.Available && r.Name != "cmd" {
					runner = r.Name
					break
				}
			}
		}
	}
	if prompt == "" && customCmd == "" {
		return RunRecord{}, errors.New("prompt or --cmd is required")
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = shortTitle(firstNonEmptyStr(prompt, customCmd), 64)
	}
	verifyCmd := strings.TrimSpace(req.VerifyCmd)
	if verifyCmd == "" && !req.NoVerify {
		if hooks, digest, _ := worktree.ParseRepoHooks(layout.CheckoutRoot); hooks.Verify != "" {
			if !worktree.IsRepoHooksTrusted(layout.CheckoutRoot, digest) {
				return RunRecord{}, errors.New("this repository's .kith.toml sets a verify command you have not trusted yet: review it and run `kith worktree trust`, or pass your own verify command")
			}
			verifyCmd = hooks.Verify
		} else if prefs := s.store.GetRepoPrefs(layout.CommonGitDir); prefs.DefaultVerifyCmd != "" {
			verifyCmd = prefs.DefaultVerifyCmd
		}
	}
	landing := strings.ToLower(strings.TrimSpace(req.LandingMode))
	if landing == "" {
		landing = "hold"
	}
	strategy := strings.ToLower(strings.TrimSpace(req.Strategy))
	if strategy == "" {
		strategy = "squash"
	}
	normGlobs := make([]string, 0, len(req.ScopeGlobs))
	for _, g := range req.ScopeGlobs {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if err := glob.Validate(g); err != nil {
			return RunRecord{}, err
		}
		normGlobs = append(normGlobs, glob.Normalize(g))
	}

	now := time.Now().UnixMilli()
	id := randomRunID()
	rec := RunRecord{
		ID:            id,
		RepoCommonDir: layout.CommonGitDir,
		RepoRoot:      layout.CheckoutRoot,
		Title:         title,
		Prompt:        prompt,
		Runner:        runner,
		CustomCmd:     customCmd,
		ScopeGlobs:    normGlobs,
		VerifyCmd:     verifyCmd,
		LandingMode:   landing,
		Strategy:      strategy,
		Yolo:          req.Yolo,
		Parallel:      req.Parallel,
		Status:        RunQueued,
		StatusDetail:  "Next in line",
		LogPath:       filepath.Join(s.logsDir, id+".log"),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.store.UpsertRun(rec); err != nil {
		return RunRecord{}, err
	}
	// Remember repo's preferred runner (not one-off ad-hoc --verify commands, which should only
	// default from .kith.toml or explicit `kith fleet config`).
	if runner != "cmd" {
		prefs := s.store.GetRepoPrefs(layout.CommonGitDir)
		prefs.DefaultRunner = runner
		_ = s.store.SaveRepoPrefs(prefs)
	}

	s.triggerSchedule()
	s.triggerRefresh()
	return rec, nil
}

// Snapshot builds the complete Attention Queue snapshot merging Core, Dispatch runs, and live OS agents.
func (s *Service) Snapshot(focusDir string) Snapshot {
	var ws engine.WorkspaceStatus
	var wsPtr *engine.WorkspaceStatus
	if err := s.client.Call("status.all", map[string]string{"focusDir": focusDir}, &ws); err == nil {
		wsPtr = &ws
	}
	runs, _ := s.store.ListRuns(50)
	disc := s.cachedDiscoverAgents()
	var live engine.SessionLive
	_ = s.client.Call("session.live", nil, &live)
	return DeriveSnapshot(wsPtr, runs, disc, live)
}

// history retells a session, including messages sent from Fleet, which Claude's transcript doesn't record as
// the user's own.
func (s *Service) history(cwd, key string) []proc.HistoryEntry {
	out := proc.CodexHistory(key, 40)
	if out == nil {
		out = proc.ClaudeHistory(cwd, key, 40)
	}
	var live engine.SessionLive
	_ = s.client.Call("session.live", nil, &live)
	for _, m := range append(live.Sent, live.Messages...) {
		if m.SessionKey == key && m.DeliveredAt > 0 {
			at, _ := slices.BinarySearchFunc(out, m.DeliveredAt, func(e proc.HistoryEntry, t int64) int { return cmp.Compare(e.At, t) })
			out = slices.Insert(out, at, proc.HistoryEntry{Who: "you", Text: m.Text, At: m.DeliveredAt})
		}
	}
	return out
}

type lineCounts struct {
	added, removed int
	at             time.Time
}

// countChanges fills in how many lines each agent has changed. Counts are reused for a few seconds, since
// the window asks for a snapshot every three.
func (s *Service) countChanges(items []Item) {
	var wg sync.WaitGroup
	for i := range items {
		it := &items[i]
		if it.CheckoutPath == "" || (it.RunID == "" && len(it.RecentFiles) == 0) {
			continue
		}
		var paths []string
		if it.RunID == "" {
			paths = it.RecentFiles
		}
		key := it.CheckoutPath + "\x00" + strings.Join(paths, "\x00")
		s.mu.Lock()
		c, ok := s.changes[key]
		s.mu.Unlock()
		if ok && time.Since(c.at) < 8*time.Second {
			it.Added, it.Removed = c.added, c.removed
			continue
		}
		wg.Go(func() {
			diff, _ := ReadGitDiffPreview(it.CheckoutPath, "", paths...)
			c := lineCounts{at: time.Now()}
			c.added, c.removed = countDiffLines(diff)
			it.Added, it.Removed = c.added, c.removed
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.changes == nil || len(s.changes) > 200 {
				s.changes = make(map[string]lineCounts)
			}
			s.changes[key] = c
		})
	}
	wg.Wait()
}

func countDiffLines(diff string) (added, removed int) {
	inHunk := false
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case inHunk && strings.HasPrefix(line, "+"):
			added++
		case inHunk && strings.HasPrefix(line, "-"):
			removed++
		}
	}
	return added, removed
}

func (s *Service) cachedDiscoverAgents() []moduleapi.DiscoveredAgent {
	s.mu.Lock()
	if time.Since(s.lastDiscAt) < 4*time.Second {
		cp := append([]moduleapi.DiscoveredAgent(nil), s.lastDiscCache...)
		s.mu.Unlock()
		return cp
	}
	s.mu.Unlock()
	found := s.discover()
	s.mu.Lock()
	s.lastDiscCache = found
	s.lastDiscAt = time.Now()
	s.mu.Unlock()
	return found
}

// LandRun verifies and merges a completed run's branch into its target branch via Core's `integrate`,
// defaulting to squash + clean worktree removal.
func (s *Service) LandRun(req LandRequest) (map[string]any, error) {
	rec, err := s.claimFinished(req.RunID)
	if err != nil {
		return nil, err
	}
	defer s.endLanding(rec.ID)
	if rec.PRURL != "" {
		return nil, fmt.Errorf("it has an open pull request, so merge it there: %s", rec.PRURL)
	}
	return s.integrateRun(rec, req)
}

// letGo waits for the worker of a run that already shows as finished. It saves the outcome a moment before it
// lets go of the run, and someone who acts in that moment shouldn't be told it's still in progress.
func (s *Service) letGo(runID string) {
	s.mu.Lock()
	done := s.activeDone[runID]
	s.mu.Unlock()
	if done == nil {
		return
	}
	if rec, err := s.store.GetRun(runID); err != nil || rec.Status == RunQueued || rec.Status == RunRunning {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// claimFinished marks a finished run as landing, so nothing else can move it until endLanding.
func (s *Service) claimFinished(runID string) (*RunRecord, error) {
	s.letGo(strings.TrimSpace(runID))
	rec, err := s.store.GetRun(strings.TrimSpace(runID))
	if err != nil {
		return nil, fmt.Errorf("run %q not found", runID)
	}
	if rec.Status != RunReadyToMerge && rec.Status != RunNeedsReview {
		return nil, fmt.Errorf("run %s is %s and cannot be landed", rec.ID, rec.Status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, active := s.activeCancels[rec.ID]
	cur, err := s.store.GetRun(rec.ID) // A follow-up may have queued it again since the check above.
	if active || s.landing[rec.ID] || err != nil || cur.Status != rec.Status {
		return nil, fmt.Errorf("run %s is still in progress", rec.ID)
	}
	s.landing[rec.ID] = true
	return rec, nil
}

// FollowUpRun sends a finished run back to work in the same worktree with something more to do.
func (s *Service) FollowUpRun(runID, text string) error { return s.followUp(runID, text, false) }

func (s *Service) followUp(runID, text string, catchUp bool) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("say what it should change")
	}
	s.letGo(strings.TrimSpace(runID))
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.GetRun(strings.TrimSpace(runID))
	if err != nil {
		return fmt.Errorf("run %q not found", runID)
	}
	if s.activeCancels[rec.ID] != nil || s.landing[rec.ID] {
		return fmt.Errorf("run %s is still in progress", rec.ID)
	}
	if !canFollowUp(rec.Runner, rec.Status, rec.Branch) {
		return fmt.Errorf("run %s is %s and can't take a follow-up", rec.ID, rec.Status)
	}
	if _, err := os.Stat(rec.WorktreePath); err != nil {
		return fmt.Errorf("its worktree is gone: %w", err)
	}
	rec.Status, rec.StatusDetail, rec.Diagnostics = RunQueued, "Next in line", ""
	rec.FollowUp, rec.CatchUp = text, catchUp
	rec.Turns++
	rec.PID, rec.ExitCode, rec.FinishedAt = 0, 0, 0
	if err := s.store.UpsertRun(*rec); err != nil {
		return err
	}
	s.triggerSchedule()
	s.triggerRefresh()
	return nil
}

// RetryRun starts a failed run again with the same request, in the worktree it already has.
func (s *Service) RetryRun(runID string) error {
	s.letGo(strings.TrimSpace(runID))
	rec, err := s.store.GetRun(strings.TrimSpace(runID))
	if err != nil {
		return fmt.Errorf("run %q not found", runID)
	}
	// Ask now: signing in may have happened a moment ago.
	if rec.signedOut() && runnerSignedOut(rec.Runner) {
		return fmt.Errorf("%s is still signed out", ClientName(rec.Runner))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec, err = s.store.GetRun(rec.ID); err != nil {
		return err
	}
	if s.activeCancels[rec.ID] != nil || s.landing[rec.ID] {
		return fmt.Errorf("run %s is still in progress", rec.ID)
	}
	if rec.Status != RunFailed {
		return fmt.Errorf("run %s is %s, so there's nothing to try again", rec.ID, rec.Status)
	}
	if rec.WorktreePath != "" {
		if _, err := os.Stat(rec.WorktreePath); err != nil {
			return fmt.Errorf("its worktree is gone: %w", err)
		}
	}
	rec.Status, rec.StatusDetail, rec.Diagnostics = RunQueued, "Next in line", ""
	rec.PID, rec.ExitCode, rec.FinishedAt = 0, 0, 0
	if err := s.store.UpsertRun(*rec); err != nil {
		return err
	}
	s.triggerSchedule()
	s.triggerRefresh()
	return nil
}

func (s *Service) endLanding(id string) {
	s.mu.Lock()
	delete(s.landing, id)
	s.mu.Unlock()
}

// integrateRun merges rec's branch. The caller must have marked the run as landing.
func (s *Service) integrateRun(rec *RunRecord, req LandRequest) (map[string]any, error) {
	if rec.Branch == "" {
		return nil, fmt.Errorf("run %s has no worktree branch", rec.ID)
	}
	if _, statErr := os.Stat(rec.WorktreePath); statErr == nil {
		if dirty, err := worktree.IsDirty(rec.WorktreePath); err != nil || dirty {
			return nil, fmt.Errorf("run %s has uncommitted changes in %s: commit or discard them before landing", rec.ID, rec.WorktreePath)
		}
	}
	strategy := strings.TrimSpace(req.Strategy)
	if strategy == "" {
		strategy = rec.Strategy
	}
	if strategy == "" {
		strategy = "squash"
	}
	cleanup := true
	if req.Cleanup != nil {
		cleanup = *req.Cleanup
	}
	msg := strings.TrimSpace(req.CommitMessage)
	if msg == "" && strategy == "squash" {
		msg = commitMessage(*rec)
	}
	var res struct {
		OK           bool     `json:"ok"`
		Status       string   `json:"status"`
		ResultCommit string   `json:"resultCommit"`
		TargetBranch string   `json:"targetBranch"`
		ChangedFiles []string `json:"changedFiles"`
		CleanedUp    bool     `json:"cleanedUp"`
		Diagnostics  string   `json:"diagnostics"`
	}
	err := s.client.CallTimeout("integrate", 5*time.Minute, engine.IntegrateRequest{
		RepoDir:       rec.RepoRoot,
		SessionID:     rec.SessionID,
		SourceBranch:  rec.Branch,
		TargetBranch:  req.TargetBranch,
		VerifyCmd:     rec.VerifyCmd,
		Strategy:      strategy,
		CommitMessage: msg,
		Cleanup:       cleanup,
	}, &res)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		rec.Status = RunNeedsReview
		rec.StatusDetail = "Couldn't land: " + firstLine(res.Diagnostics, 90)
		rec.Diagnostics = res.Diagnostics
		_ = s.store.UpsertRun(*rec)
		s.triggerRefresh()
		return nil, errors.New(res.Diagnostics)
	}
	rec.Status = RunMerged
	rec.ResultCommit = res.ResultCommit
	rec.StatusDetail = fmt.Sprintf("Landed on %s as %s", res.TargetBranch, shortSHA(res.ResultCommit))
	if cleanup && !res.CleanedUp {
		if kept, err := worktree.IgnoredWork(rec.RepoRoot, rec.WorktreePath); err == nil && len(kept) > 0 {
			rec.StatusDetail += fmt.Sprintf(". Its worktree is still there, because Git ignores %s", nameFiles(kept))
		}
	}
	rec.FinishedAt = time.Now().UnixMilli()
	_ = s.store.UpsertRun(*rec)
	s.triggerSchedule()
	s.triggerRefresh()
	return map[string]any{
		"ok":           true,
		"runId":        rec.ID,
		"commit":       res.ResultCommit,
		"targetBranch": res.TargetBranch,
		"changedFiles": res.ChangedFiles,
		"cleanedUp":    res.CleanedUp,
	}, nil
}

// CancelOrDiscardRun cancels an active run or discards a finished run's worktree.
func (s *Service) CancelOrDiscardRun(runID string, discard bool) error {
	rec, err := s.store.GetRun(strings.TrimSpace(runID))
	if err != nil {
		return fmt.Errorf("run %q not found", runID)
	}
	s.mu.Lock()
	if s.landing[rec.ID] {
		s.mu.Unlock()
		return fmt.Errorf("run %s is already landing", rec.ID)
	}
	cancelFn, done := s.activeCancels[rec.ID], s.activeDone[rec.ID]
	if cancelFn == nil && rec.Status == RunQueued {
		// Settle it under the lock so the scheduler cannot start it in between.
		rec.Status = RunCancelled
		_ = s.store.UpsertRun(*rec)
	}
	s.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
		// The worker records the outcome and releases its session. Wait, so a discard never removes a
		// worktree that a process is still writing to.
		select {
		case <-done:
		case <-time.After(cancelWait):
			return fmt.Errorf("run %s is still stopping; try again in a moment", rec.ID)
		}
		if rec, err = s.store.GetRun(rec.ID); err != nil {
			return err
		}
		if !discard && rec.Status != RunCancelled {
			return fmt.Errorf("run %s had already finished (%s)", rec.ID, rec.Status)
		}
	} else if !discard && rec.Status != RunCancelled {
		return fmt.Errorf("run %s is %s, not running", rec.ID, rec.Status)
	}
	if rec.Status == RunMerged {
		return fmt.Errorf("run %s is already merged", rec.ID)
	}
	if rec.SessionID != "" {
		var ignored map[string]any
		_ = s.client.Call("session.clear", map[string]string{
			"repoDir": rec.RepoRoot,
			"target":  rec.SessionID,
		}, &ignored)
	}
	if discard && rec.WorktreePath != "" {
		var ignored map[string]any
		if err := s.client.Call("worktree.remove", map[string]any{
			"repoDir": rec.RepoRoot,
			"path":    rec.WorktreePath,
			"force":   true,
		}, &ignored); err != nil {
			if _, statErr := os.Stat(rec.WorktreePath); statErr == nil {
				return fmt.Errorf("could not remove worktree: %w", err)
			}
		}
	}
	if discard {
		rec.Status = RunDiscarded
		rec.StatusDetail = "Discarded"
	} else {
		rec.Status = RunCancelled
		rec.StatusDetail = "Cancelled"
		if rec.Turns > 0 {
			rec.Status, rec.StatusDetail = RunNeedsReview, "You stopped it. Its earlier work is still here"
		}
	}
	rec.FinishedAt = time.Now().UnixMilli()
	_ = s.store.UpsertRun(*rec)
	s.triggerSchedule()
	s.triggerRefresh()
	return nil
}

// --- Scheduler & Supervision ---

func (s *Service) triggerSchedule() {
	select {
	case s.schedCh <- struct{}{}:
	default:
	}
}

func (s *Service) triggerRefresh() {
	select {
	case s.refreshCh <- struct{}{}:
	default:
	}
}

func (s *Service) registerWithCore() {
	var ignored moduleapi.ModuleRegistration
	_ = s.client.Call("module.register", moduleapi.ModuleRegistration{
		Name:         "fleet",
		Version:      version.Version,
		SocketPath:   s.fleetSock,
		Capabilities: []string{"attention", "jump", "dispatch", "hud"},
		PID:          os.Getpid(),
		TTLSeconds:   30,
	}, &ignored)
}

func (s *Service) publishMenuOverlay() {
	snap := s.Snapshot("")
	ui := BuildMenuUI(snap)
	raw, _ := json.Marshal(ui)
	if string(raw) == s.lastMenuUI {
		return
	}
	var ignored map[string]any
	if err := s.client.Call("module.ui.set", ui, &ignored); err == nil {
		s.lastMenuUI = string(raw)
	}
}

func (s *Service) reconcileLoop(ctx context.Context) {
	hbTicker := time.NewTicker(12 * time.Second)
	discTicker := time.NewTicker(5 * time.Second)
	defer hbTicker.Stop()
	defer discTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.schedCh:
			s.scheduleEligible(ctx)
		case <-s.refreshCh:
			if s.republish.Swap(false) {
				s.lastMenuUI = ""
			}
			s.publishMenuOverlay()
		case <-hbTicker.C:
			s.registerWithCore()
			s.scheduleEligible(ctx)
			s.checkPullRequests(ctx)
		case <-discTicker.C:
			s.publishMenuOverlay()
		}
	}
}

func (s *Service) coreSubscriberLoop(ctx context.Context) {
	for ctx.Err() == nil {
		conn, err := net.DialTimeout("unix", s.coreSock, 2*time.Second)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}
		_, _ = conn.Write([]byte("{\"method\":\"subscribe\"}\n"))
		s.registerWithCore()
		s.republish.Store(true) // A restarted kithd has lost the overlay.
		s.triggerRefresh()
		s.triggerSchedule()

		// Close subscriber socket immediately when Service stops so sc.Scan() unblocks cleanly.
		doneSub := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = conn.Close()
			case <-doneSub:
			}
		}()

		sc := bufio.NewScanner(conn)
		sc.Buffer(make([]byte, 32*1024), 1024*1024)
		for sc.Scan() {
			var ev engine.UpdateEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				switch ev.Type {
				case "module_ui_updated", "module_registered", "module_unregistered", "session_annotated":
					continue // Caused by modules (usually Fleet itself); refreshing on them would loop.
				case "locks_released", "work_finished", "session_cleared", "integration_succeeded", "state_changed":
					s.triggerSchedule()
				}
				s.triggerRefresh()
			}
		}
		close(doneSub)
		_ = conn.Close()
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Second):
		}
	}
}

func (s *Service) scheduleEligible(ctx context.Context) {
	queued, err := s.store.ListQueuedFIFO()
	if err != nil || len(queued) == 0 {
		return
	}
	s.mu.Lock()
	runningCount := len(s.activeCancels)
	maxConc := s.maxConcurrent
	s.mu.Unlock()
	if runningCount >= maxConc {
		return
	}

	allRuns, _ := s.store.ListRuns(100)
	runningByRepo := make(map[string][]RunRecord)
	for _, r := range allRuns {
		if r.Status == RunRunning {
			runningByRepo[r.RepoCommonDir] = append(runningByRepo[r.RepoCommonDir], r)
		}
	}

	// Fetch live Core locks per repo once for overlap checking.
	locksByRepo := make(map[string][]store.LockRecord)
	var ws engine.WorkspaceStatus
	if err := s.client.Call("status.all", map[string]string{}, &ws); err == nil {
		for _, r := range ws.Repos {
			locksByRepo[r.CommonGitDir] = r.Locks
		}
	}

	name := s.sessionNames()
	for _, candidate := range queued {
		if runningCount >= maxConc {
			break
		}
		blocker := findScopeBlocker(candidate, runningByRepo[candidate.RepoCommonDir], locksByRepo[candidate.RepoCommonDir], name)
		if blocker != "" {
			if candidate.StatusDetail != blocker {
				candidate.StatusDetail = blocker
				_ = s.store.UpsertRun(candidate)
			}
			continue
		}
		// Eligible! Claim slot and spawn worker goroutine.
		runCtx, cancelFn := context.WithTimeout(ctx, defaultRunTimeout)
		s.mu.Lock()
		if _, dup := s.activeCancels[candidate.ID]; dup {
			s.mu.Unlock()
			cancelFn()
			continue
		}
		if cur, err := s.store.GetRun(candidate.ID); err != nil || cur.Status != RunQueued {
			s.mu.Unlock() // Cancelled since the queue was read.
			cancelFn()
			continue
		}
		done := make(chan struct{})
		s.activeCancels[candidate.ID] = cancelFn
		s.activeDone[candidate.ID] = done
		runningCount = len(s.activeCancels)
		s.mu.Unlock()

		candidate.Status = RunRunning
		candidate.StatusDetail = "Setting up its worktree"
		candidate.StartedAt = time.Now().UnixMilli()
		_ = s.store.UpsertRun(candidate)
		runningByRepo[candidate.RepoCommonDir] = append(runningByRepo[candidate.RepoCommonDir], candidate)

		recCopy := candidate
		s.wg.Go(func() {
			defer func() {
				cancelFn()
				s.mu.Lock()
				delete(s.activeCancels, recCopy.ID)
				delete(s.activeDone, recCopy.ID)
				s.mu.Unlock()
				close(done)
				s.triggerSchedule()
				s.triggerRefresh()
			}()
			s.executeRun(ctx, runCtx, recCopy)
		})
	}
}

// findScopeBlocker returns "" when candidate can start immediately, or a human-readable
// wait reason if its scopeGlobs overlap an active Core lock or running Dispatch task.
// name turns a Core session ID into what the user calls it.
func findScopeBlocker(candidate RunRecord, runningInRepo []RunRecord, coreLocks []store.LockRecord, name func(string) string) string {
	task := func(r RunRecord) string { return "“" + firstLine(r.Title, 48) + "”" }
	// Unscoped tasks run repo-exclusively against other running dispatch tasks in the same repo.
	if len(candidate.ScopeGlobs) == 0 {
		if len(runningInRepo) > 0 && !candidate.Parallel {
			return fmt.Sprintf("Waiting for %s to finish, since this one gets the whole repo", task(runningInRepo[0]))
		}
		return ""
	}
	for _, r := range runningInRepo {
		if len(r.ScopeGlobs) == 0 && !r.Parallel {
			return fmt.Sprintf("Waiting for %s to finish, since it has the whole repo", task(r))
		}
		for _, a := range candidate.ScopeGlobs {
			for _, b := range r.ScopeGlobs {
				if glob.Overlaps(a, b) {
					return fmt.Sprintf("Waiting for %s, which has %s", task(r), strings.TrimSuffix(b, "/**"))
				}
			}
		}
	}
	for _, l := range coreLocks {
		for _, a := range candidate.ScopeGlobs {
			if glob.Overlaps(a, l.Pattern) {
				return fmt.Sprintf("Waiting for %s, which has %s", name(l.OwnerSessionID), strings.TrimSuffix(l.Pattern, "/**"))
			}
		}
	}
	return ""
}

// executeRun supervises one run. ctx ends when the run is cancelled or times out; svcCtx only when the
// whole service stops.
func (s *Service) executeRun(svcCtx, ctx context.Context, rec RunRecord) {
	// settle records a final status and releases the run's Core session and locks. The worktree stays.
	settle := func(status, detail, diag string) {
		rec.Status, rec.StatusDetail, rec.Diagnostics = status, detail, diag
		rec.FinishedAt = time.Now().UnixMilli()
		abandonMerge(&rec)
		if rec.SessionID != "" {
			var ignored map[string]any
			_ = s.client.Call("work.finish", engine.FinishWorkRequest{RepoDir: rec.RepoRoot, SessionID: rec.SessionID}, &ignored)
		}
		_ = s.store.UpsertRun(rec)
	}
	// interrupted settles a run whose ctx has ended and reports whether it had.
	interrupted := func() bool {
		switch {
		case ctx.Err() == nil:
			return false
		case svcCtx.Err() != nil:
			settle(RunNeedsReview, "Fleet stopped in the middle of this. What it had done is still here", "")
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			settle(RunFailed, "Ran out of time after 30 minutes", "exceeded 30m limit")
		default:
			settle(RunCancelled, "Cancelled", "")
		}
		return true
	}
	fail := func(detail, diag string) {
		rec.Status = RunFailed
		rec.StatusDetail = detail
		rec.Diagnostics = diag
		rec.FinishedAt = time.Now().UnixMilli()
		abandonMerge(&rec)
		_ = s.store.UpsertRun(rec)
		if rec.SessionID != "" {
			var ignored map[string]any
			_ = s.client.Call("work.finish", engine.FinishWorkRequest{
				RepoDir:   rec.RepoRoot,
				SessionID: rec.SessionID,
				Summary:   fmt.Sprintf("Fleet run %s failed: %s", rec.ID, detail), // Not abandoned: the run stays in Fleet, so no other agent should pick it up.
			}, &ignored)
		}
	}

	// 1. Register task + scope locks + isolated worktree via Core.
	// A follow-up or another try goes back into the worktree the run already has.
	var begin engine.BeginWorkResponse
	again := rec.WorktreePath != ""
	ask := engine.BeginWorkRequest{
		RepoDir:         rec.RepoRoot,
		Client:          rec.Runner,
		PID:             os.Getpid(),
		Title:           rec.Title,
		IntentSummary:   firstLine(rec.Prompt, 160),
		ScopeGlobs:      rec.ScopeGlobs,
		IsolateWorktree: true,
	}
	if again {
		ask.RepoDir, ask.SessionID, ask.IsolateWorktree = rec.WorktreePath, rec.SessionID, false
		ask.IntentSummary = firstLine(rec.asked(), 160)
	}
	err := s.client.Call("work.begin", ask, &begin)
	if err != nil {
		fail("Couldn't set up its worktree", err.Error())
		return
	}
	rec.SessionID = begin.SessionID
	if !begin.OK || (!again && (begin.Worktree == nil || begin.Worktree.Path == "")) {
		fail("Another agent took those files first. Try again when it's done", fmt.Sprintf("%+v", begin.Conflicts))
		return
	}
	if !again {
		rec.WorktreePath = begin.Worktree.Path
		rec.Branch = begin.Worktree.Branch
		rec.BaseSHA = begin.Worktree.BaseSHA
	}
	rec.StatusDetail = "Working on it"
	if rec.Runner == "cmd" {
		rec.StatusDetail = "Running " + firstLine(rec.CustomCmd, 64)
	}
	_ = s.store.UpsertRun(rec)

	if interrupted() {
		return
	}

	// Kith starts the merge itself: a sandboxed agent can edit its worktree but not the repository behind it.
	var conflicts []string
	if rec.CatchUp {
		// A turn that failed can have left edits uncommitted. Keep them, or giving up on the merge would lose them.
		if err := commitAll(rec.WorktreePath, rec.Title); err != nil {
			fail("Couldn't save its earlier work first", err.Error())
			return
		}
		if conflicts, err = startMerge(rec); err != nil {
			fail("Couldn't bring in the latest changes", err.Error())
			return
		}
	}

	// 2. Build concise brief-enriched prompt (capped to keep context lean).
	fullPrompt, resume := buildDispatchedPrompt(rec, begin.Brief), ""
	// A turn that failed before the agent did anything leaves a session that never saw the task.
	switch started := again && agentStarted(rec); {
	case started && rec.AgentSession != "":
		fullPrompt, resume = firstNonEmptyStr(rec.FollowUp, "You were stopped partway through. Carry on with the task."), rec.AgentSession
	case rec.FollowUp == "":
	case !started:
		fullPrompt += "\n\n---\nThe user adds:\n\n" + rec.FollowUp
	default:
		fullPrompt += "\n\n---\nYou have already worked on this, and that work is committed on this branch. The user now asks:\n\n" + rec.FollowUp
	}

	if again {
		fullPrompt += failedCheck(rec)
	}

	argv, env, err := BuildRunnerCommand(rec.Runner, RunSpec{
		RunID:        rec.ID,
		Prompt:       rec.Prompt,
		FullPrompt:   fullPrompt,
		CustomCmd:    rec.CustomCmd,
		VerifyCmd:    rec.VerifyCmd,
		WorktreePath: rec.WorktreePath,
		Branch:       rec.Branch,
		SessionID:    rec.SessionID,
		SocketPath:   s.coreSock,
		Yolo:         rec.Yolo,
		Resume:       resume,
	})
	if err != nil {
		fail("Couldn't find that agent on this machine", err.Error())
		return
	}

	mode := os.O_TRUNC
	if again {
		mode = os.O_APPEND
	}
	logFile, err := os.OpenFile(rec.LogPath, os.O_CREATE|os.O_WRONLY|mode, 0o600)
	if err != nil {
		fail("Couldn't write its log", err.Error())
		return
	}
	defer logFile.Close()

	switch {
	case again && rec.FollowUp != "":
		fmt.Fprintf(logFile, "\n[you] %s\n\n", rec.asked())
	case again:
		fmt.Fprint(logFile, "\n[kith-fleet] trying again\n\n")
	default:
		fmt.Fprintf(logFile, "[kith-fleet] run=%s runner=%s branch=%s worktree=%s\n", rec.ID, rec.Runner, rec.Branch, rec.WorktreePath)
		fmt.Fprintf(logFile, "[kith-fleet] title=%s\n\n", rec.Title)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = rec.WorktreePath
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		fail("The agent wouldn't start", err.Error())
		return
	}
	rec.PID = cmd.Process.Pid
	_ = s.store.UpsertRun(rec)

	var ignored map[string]any
	_ = s.client.Call("session.annotate", moduleapi.SessionAnnotation{
		Module:      "fleet",
		SessionID:   rec.SessionID,
		State:       moduleapi.StateWorking,
		StateDetail: rec.StatusDetail,
		RunID:       rec.ID,
		LogPath:     rec.LogPath,
	}, &ignored)

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var runErr error
	select {
	case runErr = <-waitCh:
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			time.Sleep(250 * time.Millisecond)
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-waitCh
		interrupted()
		return
	}

	session, failure := runOutcome(rec.LogPath)
	if session != "" && (rec.Runner == "claude" || rec.Runner == "codex") {
		rec.AgentSession = session
	}
	if runErr != nil {
		if ee, ok := errors.AsType[*exec.ExitError](runErr); ok {
			rec.ExitCode = ee.ExitCode()
		} else {
			rec.ExitCode = 1
		}
		fail(explainFailure(rec.Runner, failure, rec.ExitCode), tailLog(rec.LogPath, 20))
		return
	}

	// 3. Auto-commit any uncommitted edits left inside the isolated worktree branch so `integrate` can land cleanly.
	message := rec.Title
	if rec.FollowUp != "" {
		message = firstLine(rec.asked(), 72)
	}
	if rec.CatchUp {
		if left := unresolved(rec.WorktreePath, conflicts); len(left) > 0 {
			settle(RunNeedsReview, "Couldn't sort out "+nameFiles(left)+", so it's back to how it was", "")
			return
		}
		if err := finishMerge(rec.WorktreePath); err != nil {
			settle(RunNeedsReview, "Sorted it out, but the merge wouldn't commit", err.Error())
			return
		}
		rec.FollowUp, rec.CatchUp = rec.asked(), false
	}
	if err := commitAll(rec.WorktreePath, message); err != nil {
		settle(RunNeedsReview, "Finished, but its changes wouldn't commit", err.Error())
		return
	}
	if head, err := gitHead(rec.WorktreePath); err == nil && head == rec.BaseSHA {
		settle(RunNeedsReview, NothingChanged, tailLog(rec.LogPath, 20))
		return
	}

	// 4. Optional verification command inside the worktree before marking ready_to_merge.
	if strings.TrimSpace(rec.VerifyCmd) != "" {
		rec.StatusDetail = "Checking with " + firstLine(rec.VerifyCmd, 48)
		_ = s.store.UpsertRun(rec)
		s.triggerRefresh()
		fmt.Fprintf(logFile, "\n[kith-fleet] verify (%s):\n", rec.VerifyCmd)
		vOut, vErr := runVerify(ctx, rec.WorktreePath, rec.VerifyCmd, logFile)
		if interrupted() {
			return
		}
		if vErr != nil {
			fmt.Fprintf(logFile, "\n%s\n", checkFailed)
			settle(RunBlocked, "Didn't pass "+firstLine(rec.VerifyCmd, 48), strings.TrimSpace(trimTail(vOut, 1200)+"\n"+vErr.Error()))
			return
		}
		fmt.Fprintf(logFile, "\n%s\n", checkPassed)
	}

	// From here an auto-merge can no longer be cancelled. Deciding under the same lock that
	// CancelOrDiscardRun takes means a run is either cancelled or landed, never both.
	if rec.LandingMode == "auto_merge" {
		s.mu.Lock()
		if ctx.Err() == nil {
			s.landing[rec.ID] = true
		}
		s.mu.Unlock()
		defer s.endLanding(rec.ID)
	}
	if interrupted() {
		return
	}

	// Release Core scope locks & write a handoff note while preserving the isolated worktree for review/landing.
	_ = s.client.Call("work.finish", engine.FinishWorkRequest{
		RepoDir:   rec.RepoRoot,
		SessionID: rec.SessionID,
		Summary:   fmt.Sprintf("Fleet run %s finished on %s (%s)", rec.ID, rec.Branch, rec.Title),
	}, &ignored)

	if rec.LandingMode == "auto_merge" {
		if _, landErr := s.integrateRun(&rec, LandRequest{Strategy: rec.Strategy}); landErr != nil {
			rec.Status = RunNeedsReview
			rec.StatusDetail = "Held back from landing: " + firstLine(landErr.Error(), 72)
			rec.Diagnostics = landErr.Error()
			rec.FinishedAt = time.Now().UnixMilli()
			_ = s.store.UpsertRun(rec)
		}
		return
	}

	// Default: hold cleanly in worktree as Ready to merge for 1-click land in TUI/HUD/NSMenu.
	rec.Status = RunReadyToMerge
	rec.StatusDetail = "Passed " + firstLine(rec.VerifyCmd, 48)
	if strings.TrimSpace(rec.VerifyCmd) == "" {
		rec.StatusDetail = "Finished. Nothing was run to check it"
	}
	rec.FinishedAt = time.Now().UnixMilli()
	_ = s.store.UpsertRun(rec)
}

// commitAll commits everything the runner left uncommitted.
func commitAll(dir, message string) error {
	dirty, err := worktree.IsDirty(dir)
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	if !dirty {
		return nil
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "--no-verify", "-m", message}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, trimTail(string(out), 600))
		}
	}
	return nil
}

func gitHead(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// runVerify runs command in dir, streaming to log, and stops its whole process group when ctx ends or
// verifyTimeout passes. It returns the end of the output.
func runVerify(ctx context.Context, dir, command string, log *os.File) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	start, _ := log.Seek(0, io.SeekCurrent)
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) // stray background children
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		time.Sleep(250 * time.Millisecond)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		err = errors.New("verification stopped or timed out")
	}
	raw, _ := os.ReadFile(log.Name())
	if start >= 0 && start < int64(len(raw)) {
		return string(raw[start:]), err
	}
	return "", err
}

// asked is the latest thing the user wanted. Settling a conflict is one button to them, not the page of
// instructions the agent gets.
func (rec *RunRecord) asked() string {
	if rec.CatchUp {
		target, _, _ := strings.Cut(rec.FollowUp, " has moved on")
		return "Sort out the conflict with " + target
	}
	return firstNonEmptyStr(rec.FollowUp, rec.Prompt)
}

// shortTitle is the start of a request, without words left hanging at the end: "Add a field, and a…".
func shortTitle(s string, max int) string {
	title := firstLine(s, max)
	words, cut := strings.CutSuffix(title, "…")
	if !cut {
		return title
	}
	for {
		at := strings.LastIndexByte(words, ' ')
		if at < max/3 || !slices.Contains([]string{"a", "an", "the", "and", "or", "but", "to", "of", "in", "on", "for", "with", "that", "which", "so", "from", "by"}, words[at+1:]) {
			return words + "…"
		}
		words = strings.TrimRight(words[:at], " ,.;:")
	}
}

// commitMessage is what a landed task says in your history: its title, and the whole request under it when
// the title had to be shortened.
func commitMessage(rec RunRecord) string {
	subject, cut := strings.CutSuffix(rec.Title, "…")
	request, _, _ := strings.Cut(strings.TrimSpace(rec.Prompt), "\n\n")
	if !cut || !strings.HasPrefix(request, subject) {
		return rec.Title
	}
	var b strings.Builder
	b.WriteString(subject + "\n")
	room := 0
	for _, word := range strings.Fields(request) {
		if room -= len(word) + 1; room < 0 {
			b.WriteString("\n")
			room = 72 - len(word)
		} else {
			b.WriteString(" ")
		}
		b.WriteString(word)
	}
	return b.String()
}

// NothingChanged is the status of a task that ended without any work to land.
const NothingChanged = "Finished without changing any files"

// failedCheck tells an agent how its last turn failed the check, which ran after it had stopped.
func failedCheck(rec RunRecord) string {
	history := runHistory(rec)
	if len(history) == 0 || history[len(history)-1].Who != "failed" {
		return ""
	}
	last := history[len(history)-1]
	return "\n\n---\nKith checked your last turn with `" + last.Text + "`, and it failed:\n\n" + trimTail(strings.Join(last.Steps, "\n"), 4000)
}

func buildDispatchedPrompt(rec RunRecord, brief engine.RepoStatus) string {
	var b strings.Builder
	b.WriteString(rec.Prompt)
	var peers []string
	for _, l := range brief.Locks {
		if l.OwnerSessionID != rec.SessionID { // Its own lock is what lets it edit.
			peers = append(peers, l.Pattern)
		}
	}
	check := strings.TrimSpace(rec.VerifyCmd)
	if len(brief.Handoffs) > 0 || len(peers) > 0 || len(rec.ScopeGlobs) > 0 || check != "" {
		b.WriteString("\n\n---\nKith workspace context:\n")
		if check != "" {
			b.WriteString("When you finish, Kith checks your work with: " + check + "\n")
		}
		if len(rec.ScopeGlobs) > 0 {
			b.WriteString("Reserved for you, so edit these freely and nothing outside them: " + strings.Join(rec.ScopeGlobs, ", ") + "\n")
		}
		if len(peers) > 0 {
			b.WriteString("Locked by other agents (do not edit): " + strings.Join(peers[:min(len(peers), 8)], ", "))
			if more := len(peers) - 8; more > 0 {
				fmt.Fprintf(&b, ", and %d more", more)
			}
			b.WriteByte('\n')
		}
		if len(brief.Handoffs) > 0 {
			b.WriteString("Latest handoff: ")
			b.WriteString(firstLine(brief.Handoffs[0].Summary, 240))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// --- Unix-socket RPC server for TUI, SwiftUI HUD, CLI, and kithd module.action ---

func (s *Service) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })() // An idle client must not hold up shutdown.
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req moduleapi.ActionRequest
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(moduleapi.ActionResponse{OK: false, Error: "invalid request json"})
			continue
		}
		if req.NeedsUser() {
			if err := s.fromUser(conn); err != nil {
				_ = enc.Encode(moduleapi.ActionResponse{OK: false, Error: err.Error()})
				continue
			}
		}
		resp := s.handleAction(req)
		if err := enc.Encode(resp); err != nil {
			return
		}
		if req.Action == "shutdown" {
			go s.Stop()
			return
		}
	}
}

func (s *Service) handleAction(req moduleapi.ActionRequest) moduleapi.ActionResponse {
	p := req.Payload
	if p == nil {
		p = map[string]any{}
	}
	switch req.Action {
	case "ping":
		return moduleapi.ActionResponse{OK: true, Message: "pong", Data: map[string]any{"version": version.Version, "pid": os.Getpid()}}

	case "snapshot":
		focus, _ := p["focusDir"].(string)
		snap := s.Snapshot(focus)
		if brief, _ := p["brief"].(bool); !brief {
			s.countChanges(snap.Attention)
			s.attachLanding(snap.Attention)
		}
		s.attachPullRequests(&snap)
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{
			"snapshot": snap,
			"runners":  DetectRunners(),
		}}

	case "jump":
		raw, _ := json.Marshal(p["target"])
		var target moduleapi.HostContext
		if err := json.Unmarshal(raw, &target); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: "invalid jump target"}
		}
		client, _ := p["client"].(string)
		key, _ := p["sessionKey"].(string)
		yieldAsk(s.client, client, key)
		msg, err := Jump(target)
		if err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Message: msg}

	case "dispatch":
		raw, _ := json.Marshal(p)
		var dr DispatchRequest
		if err := json.Unmarshal(raw, &dr); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		rec, err := s.EnqueueRun(dr)
		if err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Message: "Queued " + rec.ID, Data: map[string]any{"run": rec, "leftOut": leftOut(rec.RepoRoot)}}

	case "run.land":
		raw, _ := json.Marshal(p)
		var lr LandRequest
		if err := json.Unmarshal(raw, &lr); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		data, err := s.LandRun(lr)
		if err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Message: "Merged " + lr.RunID, Data: data}

	case "run.pr":
		id, _ := p["runId"].(string)
		url, err := s.OpenPullRequest(id)
		if err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{"url": url}}

	case "run.update":
		id, _ := p["runId"].(string)
		if err := s.CatchUpRun(id); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true}

	case "dispatch.plan":
		dir, _ := p["repoDir"].(string)
		plan, err := s.PlanDispatch(dir, stringList(p["scopeGlobs"]))
		if err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{"plan": plan}}

	case "history":
		if id, _ := p["runId"].(string); id != "" {
			rec, err := s.store.GetRun(id)
			if err != nil {
				return moduleapi.ActionResponse{OK: false, Error: err.Error()}
			}
			return moduleapi.ActionResponse{OK: true, Data: map[string]any{"history": runHistory(*rec)}}
		}
		key, _ := p["sessionKey"].(string)
		cwd, _ := p["cwd"].(string)
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{"history": s.history(cwd, key)}}

	case "run.followup":
		id, _ := p["runId"].(string)
		text, _ := p["text"].(string)
		if err := s.FollowUpRun(id, text); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true}

	case "run.retry":
		id, _ := p["runId"].(string)
		if err := s.RetryRun(id); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true}

	case "run.cancel":
		id, _ := p["runId"].(string)
		if err := s.CancelOrDiscardRun(id, false); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Message: "Cancelled " + id}

	case "run.discard":
		id, _ := p["runId"].(string)
		if err := s.CancelOrDiscardRun(id, true); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		return moduleapi.ActionResponse{OK: true, Message: "Discarded " + id}

	case "session.clear":
		repoDir, _ := p["repoDir"].(string)
		target, _ := p["target"].(string)
		if target == "" {
			return moduleapi.ActionResponse{OK: false, Error: "session target is required"}
		}
		var ignored map[string]any
		if err := s.client.Call("session.clear", map[string]string{
			"repoDir": repoDir,
			"target":  target,
		}, &ignored); err != nil {
			return moduleapi.ActionResponse{OK: false, Error: err.Error()}
		}
		s.triggerSchedule()
		s.triggerRefresh()
		return moduleapi.ActionResponse{OK: true, Message: "Cleared session " + target}

	case "diff":
		checkout, _ := p["checkoutPath"].(string)
		baseBranch, _ := p["baseBranch"].(string)
		var paths []string
		if raw, ok := p["paths"].([]any); ok {
			for _, v := range raw {
				if f, _ := v.(string); filepath.IsLocal(f) {
					paths = append(paths, f)
				}
			}
			if len(paths) == 0 {
				return moduleapi.ActionResponse{OK: true, Data: map[string]any{"diff": "", "stat": ""}}
			}
		}
		diff, stat := ReadGitDiffPreview(checkout, baseBranch, paths...)
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{"diff": diff, "stat": stat}}

	case "log.tail":
		logPath, _ := p["logPath"].(string)
		if runID, _ := p["runId"].(string); logPath == "" && runID != "" {
			if rec, err := s.store.GetRun(runID); err == nil {
				logPath = rec.LogPath
			}
		}
		return moduleapi.ActionResponse{OK: true, Data: map[string]any{"log": tailLog(logPath, 100)}}

	case "shutdown":
		return moduleapi.ActionResponse{OK: true, Message: "stopping"}

	default:
		return moduleapi.ActionResponse{OK: false, Error: "unknown fleet action: " + req.Action}
	}
}

// ReadGitDiffPreview returns a bounded diff + diffstat for a worktree or checkout.
// With paths, only those files are included: in a shared checkout the rest may be someone else's work.
// Detects the repository's actual default base branch (origin/HEAD, main, master, develop) instead of hardcoding main.
func ReadGitDiffPreview(checkoutPath, baseBranch string, paths ...string) (diff string, stat string) {
	if strings.TrimSpace(checkoutPath) == "" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	runGit := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = checkoutPath
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		return string(out), err
	}

	var only []string
	if len(paths) > 0 {
		only = []string{"--"}
		for _, f := range paths {
			only = append(only, ":(literal)"+f)
		}
	}

	// 1. Show uncommitted tracked changes first (+ untracked summary if present).
	against := "HEAD"
	if len(paths) == 0 {
		// While a task's conflict is being settled, its own work is what differs from the branch being merged in.
		if _, err := runGit("rev-parse", "--quiet", "--verify", "MERGE_HEAD"); err == nil {
			against = "MERGE_HEAD"
		}
	}
	statRaw, _ := runGit(append([]string{"diff", "--stat", against}, only...)...)
	diffRaw, _ := runGit(append([]string{"diff", "--no-color", against}, only...)...)
	stat = strings.TrimSpace(statRaw)
	diff = diffRaw

	untrackedRaw, _ := runGit(append([]string{"ls-files", "--others", "--exclude-standard"}, only...)...)
	untracked := strings.TrimSpace(untrackedRaw)
	if untracked != "" {
		var uLines []string
		for f := range strings.SplitSeq(untracked, "\n") {
			if f = strings.TrimSpace(f); f != "" {
				if len(paths) > 0 && len(diff) < 256*1024 {
					body, _ := runGit("diff", "--no-color", "--no-index", "--", "/dev/null", f) // exits 1 when they differ
					diff += body
				}
				uLines = append(uLines, "+ [new] "+f)
			}
		}
		if len(uLines) > 0 {
			if stat != "" {
				stat += "\n"
			}
			stat += fmt.Sprintf("%d untracked file(s)", len(uLines))
			if strings.TrimSpace(diff) == "" {
				diff = strings.Join(uLines, "\n")
			}
		}
	}

	// 2. If working tree is clean, show branch commits ahead of detected base branch.
	if strings.TrimSpace(diff) == "" {
		base := resolveBaseBranch(runGit, baseBranch)
		if base != "" {
			s2, err1 := runGit(append([]string{"diff", "--stat", base + "...HEAD"}, only...)...)
			d2, err2 := runGit(append([]string{"diff", "--no-color", base + "...HEAD"}, only...)...)
			if err1 == nil && err2 == nil {
				stat = strings.TrimSpace(s2)
				diff = d2
			}
		}
	}
	if limit := 256 * 1024; len(diff) > limit {
		diff = diff[:limit] + "\n... (diff cut at 256 KB) ..."
	}
	return diff, stat
}

func resolveBaseBranch(runGit func(args ...string) (string, error), preferred string) string {
	refExists := func(ref string) bool {
		if strings.TrimSpace(ref) == "" {
			return false
		}
		_, err := runGit("rev-parse", "--verify", "--quiet", ref)
		return err == nil
	}
	if refExists(preferred) {
		return preferred
	}
	if sym, err := runGit("symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		sym = strings.TrimSpace(sym)
		short := strings.TrimPrefix(sym, "origin/")
		if refExists(short) {
			return short
		}
		if refExists(sym) {
			return sym
		}
	}
	for _, cand := range []string{"main", "master", "develop", "trunk"} {
		if refExists(cand) {
			return cand
		}
	}
	return ""
}

func tailLog(logPath string, maxLines int) string {
	if logPath == "" {
		return ""
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	return FormatReadableLog(string(raw), maxLines)
}

func trimTail(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	return "..." + s[len(s)-maxBytes:]
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func randomRunID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return "run-" + hex.EncodeToString(b[:])
}
