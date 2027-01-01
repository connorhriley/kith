package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/version"
)

var listenUmaskMu sync.Mutex

// Server runs the single-owner Unix-socket daemon (`kithd`).
type Server struct {
	sockPath  string
	dbPath    string
	engine    *engine.Engine
	store     *store.Store
	listener  net.Listener
	lockFile  *os.File
	startedAt int64
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	connsMu   sync.Mutex
	conns     map[net.Conn]struct{}
	fromUser  func(net.Conn) error // refuses requests that only the user may make
}

// Options customizes daemon paths (defaults to version.StateDir()).
type Options struct {
	SocketPath string
	LockPath   string
	DBPath     string
}

// Start acquires the single-instance lock, opens SQLite, binds the Unix socket, and starts serving.
func Start(ctx context.Context, opts Options) (*Server, error) {
	sockPath := opts.SocketPath
	if sockPath == "" {
		sockPath = version.SocketPath()
	}
	lockPath := opts.LockPath
	if lockPath == "" {
		lockPath = version.DaemonLockPath()
	}
	dbPath := opts.DBPath
	if dbPath == "" {
		dbPath = version.DBPath()
	}

	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}

	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open daemon lock: %w", err)
	}
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lf.Close()
		return nil, fmt.Errorf("another kith daemon is already running: %w", err)
	}

	st, err := store.Open(dbPath)
	if err != nil {
		lf.Close()
		return nil, err
	}
	eng, err := engine.New(st)
	if err != nil {
		st.Close()
		lf.Close()
		return nil, err
	}

	// Remove any stale socket file after acquiring the exclusive flock, and bind with a restrictive
	// umask so there is never a permissive bind-before-chmod window even in shared directories.
	_ = os.Remove(sockPath)
	listenUmaskMu.Lock()
	prevMask := unix.Umask(0o177)
	ln, err := net.Listen("unix", sockPath)
	unix.Umask(prevMask)
	listenUmaskMu.Unlock()
	if err != nil {
		st.Close()
		lf.Close()
		return nil, fmt.Errorf("listen %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		st.Close()
		lf.Close()
		return nil, fmt.Errorf("chmod socket %s: %w", sockPath, err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	s := &Server{
		sockPath:  sockPath,
		dbPath:    dbPath,
		engine:    eng,
		store:     st,
		listener:  ln,
		lockFile:  lf,
		startedAt: time.Now().UnixMilli(),
		cancel:    cancel,
		conns:     make(map[net.Conn]struct{}),
		fromUser:  func(conn net.Conn) error { return PeerIsUser(conn, 0) },
	}

	// Periodic background reaper and passive WAL checkpointer (zero work on hot hook path).
	s.wg.Go(func() {
		reapTicker := time.NewTicker(15 * time.Second)
		walTicker := time.NewTicker(5 * time.Minute)
		defer reapTicker.Stop()
		defer walTicker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-reapTicker.C:
				s.engine.ReapExpired()
			case <-walTicker.C:
				s.engine.CheckpointWAL()
			}
		}
	})

	// Accept loop.
	s.wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-runCtx.Done():
					return
				default:
					if errors.Is(err, net.ErrClosed) {
						return
					}
					continue
				}
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleConn(runCtx, c)
			}(conn)
		}
	})

	go func() {
		<-runCtx.Done()
		_ = ln.Close()
		s.closeAllConns()
	}()

	return s, nil
}

// trackConn remembers c so that stopping closes it. Once that has happened, it closes c itself and reports false.
func (s *Server) trackConn(c net.Conn) bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.conns == nil {
		_ = c.Close()
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *Server) untrackConn(c net.Conn) {
	s.connsMu.Lock()
	delete(s.conns, c)
	s.connsMu.Unlock()
}

func (s *Server) closeAllConns() {
	s.connsMu.Lock()
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.conns = nil // A connection accepted just before this must not be left open.
	s.connsMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Wait blocks until the server stops and cleans up socket, lock, and SQLite.
func (s *Server) Wait() {
	s.wg.Wait()
	s.engine.FlushSessions()
	_ = os.Remove(s.sockPath)
	_ = s.store.Close()
	if s.lockFile != nil {
		_ = unix.Flock(int(s.lockFile.Fd()), unix.LOCK_UN)
		_ = s.lockFile.Close()
	}
}

// Stop triggers graceful shutdown, closing active connections so Wait() never hangs.
func (s *Server) Stop() {
	s.cancel()
	_ = s.listener.Close()
	s.closeAllConns()
}

// Engine exposes the underlying engine (used by in-process tests).
func (s *Server) Engine() *engine.Engine { return s.engine }

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	if !s.trackConn(conn) {
		return
	}
	defer func() {
		s.untrackConn(conn)
		_ = conn.Close()
	}()
	if err := verifyPeerUID(conn); err != nil {
		return
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(conn)

	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(Response{OK: false, Error: "invalid json request"})
			continue
		}
		if req.Method == "subscribe" {
			s.handleSubscribe(ctx, conn, enc)
			return
		}
		switch req.Method {
		case "hook.ask":
			s.holdAsk(ctx, conn, enc, req.Params)
			return
		case "hook.wait":
			s.holdListener(ctx, conn, enc, req.Params)
			return
		case "session.answer", "session.message":
			if err := s.fromUser(conn); err != nil {
				_ = enc.Encode(errResp(err))
				continue
			}
		case "module.action":
			var act moduleapi.ActionRequest
			if json.Unmarshal(req.Params, &act) == nil && act.NeedsUser() {
				if err := s.fromUser(conn); err != nil {
					_ = enc.Encode(errResp(err))
					continue
				}
			}
		}
		resp := s.dispatch(req)
		if err := enc.Encode(resp); err != nil {
			return
		}
		if req.Method == "shutdown" {
			go s.Stop()
			return
		}
	}
}

func (s *Server) handleSubscribe(ctx context.Context, conn net.Conn, enc *json.Encoder) {
	ch := s.engine.Subscribe()
	defer s.engine.Unsubscribe(ch)

	// Send immediate ready event so UI clients can fetch/render on connect.
	_ = enc.Encode(engine.UpdateEvent{Type: "connected", Timestamp: time.Now().UnixMilli()})
	done := make(chan struct{})
	go func() {
		// Detect client disconnect.
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				close(done)
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case ev := <-ch:
			if err := enc.Encode(ev); err != nil {
				return
			}
		}
	}
}

func rpcCall[Req any, Resp any](raw json.RawMessage, fn func(Req) (Resp, error)) Response {
	var p Req
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return errResp(err)
		}
	}
	res, err := fn(p)
	if err != nil {
		return errResp(err)
	}
	return okResp(res)
}

func rpcCallVal[Req any, Resp any](raw json.RawMessage, fn func(Req) Resp) Response {
	var p Req
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &p); err != nil {
			return errResp(err)
		}
	}
	return okResp(fn(p))
}

func (s *Server) dispatch(req Request) Response {
	switch req.Method {
	case "ping":
		return okResp(PingResult{
			Version:        version.Version,
			DaemonProtocol: version.DaemonProtocol,
			Capabilities:   []string{"modules.v1", "attention.v1"},
			PID:            os.Getpid(),
			DBPath:         s.dbPath,
			StartedAt:      s.startedAt,
		})
	case "shutdown":
		return okResp(map[string]bool{"stopping": true})
	case "hook.pre":
		return rpcCallVal(req.Params, func(p engine.PreHookRequest) engine.PreHookResponse {
			s.engine.SessionMoved(p.SessionID, p.Scope, false)
			return s.engine.HandlePreHook(p)
		})
	case "hook.post":
		return rpcCallVal(req.Params, func(p engine.PostHookRequest) engine.PostHookResponse {
			s.engine.SessionMoved(p.SessionID, p.Scope, false)
			resp := s.engine.HandlePostHook(p)
			resp.UserMessage = s.engine.TakeSessionMessage(p.Client, p.SessionID, p.Scope)
			return resp
		})
	case "hook.stop":
		return rpcCallVal(req.Params, func(p engine.StopHookRequest) map[string]any {
			if text := s.engine.TakeSessionMessage(p.Client, p.SessionID, p.Scope); text != "" {
				return map[string]any{"ok": true, "userMessage": text} // It carries on, so it keeps its locks.
			}
			s.engine.SettleAsks(p.SessionID, p.Scope)
			s.engine.HandleStopHook(p)
			return map[string]any{"ok": true}
		})
	case "session.asking":
		return rpcCallVal(req.Params, func(p engine.SessionAsk) map[string]bool {
			s.engine.NoteAsk(p)
			return map[string]bool{"ok": true}
		})
	case "session.defer": // Harmless from anyone: the client then asks the user itself.
		return rpcCallVal(req.Params, func(p engine.SessionAsk) map[string]bool {
			s.engine.DeferAsks(p.SessionKey)
			return map[string]bool{"ok": true}
		})
	case "session.message":
		return rpcCall(req.Params, func(p engine.SessionMessage) (map[string]bool, error) {
			return map[string]bool{"ok": true}, s.engine.SetSessionMessage(p.SessionKey, p.Text)
		})
	case "session.answer":
		return rpcCall(req.Params, func(p engine.AskAnswer) (map[string]bool, error) {
			return map[string]bool{"ok": true}, s.engine.AnswerAsk(p)
		})
	case "session.live":
		return okResp(s.engine.SessionLive())
	case "hook.event":
		return rpcCallVal(req.Params, func(p engine.HookEventRequest) map[string]any {
			if p.EventType == "prompt" {
				s.engine.SessionMoved(p.SessionID, p.Scope, true)
			}
			return s.engine.HandleHookEvent(p)
		})
	case "module.register":
		return rpcCall(req.Params, s.engine.RegisterModule)
	case "module.unregister":
		return rpcCallVal(req.Params, func(p struct {
			Name string `json:"name"`
		}) map[string]bool {
			s.engine.UnregisterModule(p.Name)
			return map[string]bool{"ok": true}
		})
	case "module.ui.set":
		return rpcCall(req.Params, func(p moduleapi.ModuleUI) (map[string]bool, error) {
			return map[string]bool{"ok": true}, s.engine.SetModuleUI(p)
		})
	case "session.annotate":
		return rpcCall(req.Params, func(p moduleapi.SessionAnnotation) (map[string]bool, error) {
			return map[string]bool{"ok": true}, s.engine.AnnotateSession(p)
		})
	case "module.list":
		return okResp(map[string]any{"modules": s.engine.ListModules()})
	case "module.action":
		return rpcCall(req.Params, s.engine.ProxyModuleAction)
	case "claim":
		return rpcCall(req.Params, s.engine.HandleClaim)
	case "work.begin":
		return rpcCall(req.Params, s.engine.HandleBeginWork)
	case "work.finish":
		return rpcCall(req.Params, s.engine.HandleFinishWork)
	case "handoff.write":
		return rpcCall(req.Params, s.engine.HandleWriteHandoff)
	case "commit":
		return rpcCallVal(req.Params, s.engine.HandleCommit)
	case "resource":
		return rpcCall(req.Params, s.engine.HandleResource)
	case "status":
		return rpcCall(req.Params, func(p struct {
			TargetDir string `json:"targetDir"`
		}) (engine.WorkspaceStatus, error) {
			return s.engine.GetStatus(p.TargetDir)
		})
	case "status.all":
		return rpcCallVal(req.Params, func(p struct {
			FocusDir string `json:"focusDir"`
		}) engine.WorkspaceStatus {
			return s.engine.GetAllStatus(p.FocusDir)
		})
	case "mode.set":
		return rpcCall(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
			Mode    string `json:"mode"`
		}) (map[string]string, error) {
			m, err := s.engine.SetWorkflowMode(p.RepoDir, p.Mode)
			return map[string]string{"workflowMode": m}, err
		})
	case "worktree.create":
		return rpcCall(req.Params, func(p struct {
			RepoDir   string `json:"repoDir"`
			SessionID string `json:"sessionId"`
			BaseRef   string `json:"baseRef"`
		}) (*store.WorktreeRecord, error) {
			return s.engine.CreateWorktree(p.RepoDir, p.SessionID, p.BaseRef)
		})
	case "worktree.list":
		return rpcCall(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
		}) (map[string]any, error) {
			entries, recs, err := s.engine.ListWorktrees(p.RepoDir)
			return map[string]any{"worktrees": entries, "managed": recs}, err
		})
	case "worktree.remove":
		return rpcCall(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
			Path    string `json:"path"`
			Force   bool   `json:"force"`
		}) (map[string]bool, error) {
			err := s.engine.RemoveWorktree(p.RepoDir, p.Path, p.Force)
			return map[string]bool{"ok": true}, err
		})
	case "integrate":
		return rpcCall(req.Params, s.engine.HandleIntegrate)
	case "audit":
		return rpcCall(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
			Days    int    `json:"days"`
		}) (any, error) {
			return s.engine.HandleAudit(p.RepoDir, p.Days)
		})
	case "session.clear":
		return rpcCallVal(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
			Target  string `json:"target"`
		}) map[string]int {
			return map[string]int{"cleared": s.engine.ClearSession(p.RepoDir, p.Target)}
		})
	case "lock.release":
		return rpcCallVal(req.Params, func(p struct {
			LockID string `json:"lockId"`
		}) map[string]bool {
			return map[string]bool{"released": s.engine.ForceReleaseLock(p.LockID)}
		})
	case "config.set":
		return rpcCall(req.Params, func(p struct {
			Enforcement string `json:"enforcement"`
		}) (map[string]string, error) {
			m, err := s.engine.SetEnforcementMode(p.Enforcement)
			return map[string]string{"enforcementMode": m}, err
		})
	case "events":
		return rpcCall(req.Params, func(p struct {
			RepoDir string `json:"repoDir"`
			SinceID int64  `json:"sinceId"`
			Prefix  string `json:"prefix"`
			Limit   int    `json:"limit"`
		}) ([]store.EventRecord, error) {
			return s.engine.QueryEvents(p.RepoDir, p.SinceID, p.Prefix, p.Limit)
		})
	case "gc":
		return rpcCall(req.Params, func(p struct {
			RepoDir   string `json:"repoDir"`
			StaleDays int    `json:"staleDays"`
			DryRun    bool   `json:"dryRun"`
		}) (map[string]any, error) {
			stats, reaped, err := s.engine.RunGC(p.RepoDir, p.StaleDays, p.DryRun)
			return map[string]any{"dryRun": p.DryRun, "reaped": reaped, "stats": stats}, err
		})
	default:
		return Response{OK: false, Error: "unknown method: " + req.Method}
	}
}

func okResp(v any) Response {
	raw, err := json.Marshal(v)
	if err != nil {
		return errResp(err)
	}
	return Response{OK: true, Result: raw}
}

func errResp(err error) Response {
	return Response{OK: false, Error: err.Error()}
}
