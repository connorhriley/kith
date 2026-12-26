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
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/version"
)

// Server runs the single-owner Unix-socket daemon (`kithd`).
type Server struct {
	sockPath  string
	lockPath  string
	dbPath    string
	engine    *engine.Engine
	store     *store.Store
	listener  net.Listener
	lockFile  *os.File
	startedAt int64
	cancel    context.CancelFunc
	wg        sync.WaitGroup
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

	// Remove any stale socket file after acquiring the exclusive flock.
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		st.Close()
		lf.Close()
		return nil, fmt.Errorf("listen %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)

	runCtx, cancel := context.WithCancel(ctx)
	s := &Server{
		sockPath:  sockPath,
		lockPath:  lockPath,
		dbPath:    dbPath,
		engine:    eng,
		store:     st,
		listener:  ln,
		lockFile:  lf,
		startedAt: time.Now().UnixMilli(),
		cancel:    cancel,
	}

	// Periodic background reaper and passive WAL checkpointer (zero work on hot hook path).
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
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
	}()

	// Accept loop.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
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
	}()

	go func() {
		<-runCtx.Done()
		_ = ln.Close()
	}()

	return s, nil
}

// Wait blocks until the server stops and cleans up socket, lock, and SQLite.
func (s *Server) Wait() {
	s.wg.Wait()
	_ = os.Remove(s.sockPath)
	_ = s.store.Close()
	if s.lockFile != nil {
		_ = unix.Flock(int(s.lockFile.Fd()), unix.LOCK_UN)
		_ = s.lockFile.Close()
	}
}

// Stop triggers graceful shutdown.
func (s *Server) Stop() {
	s.cancel()
	_ = s.listener.Close()
}

// Engine exposes the underlying engine (used by in-process tests).
func (s *Server) Engine() *engine.Engine { return s.engine }

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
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

func (s *Server) dispatch(req Request) Response {
	switch req.Method {
	case "ping":
		return okResp(PingResult{
			Version:        version.Version,
			DaemonProtocol: version.DaemonProtocol,
			PID:            os.Getpid(),
			DBPath:         s.dbPath,
			StartedAt:      s.startedAt,
		})

	case "shutdown":
		return okResp(map[string]bool{"stopping": true})

	case "hook.pre":
		var p engine.PreHookRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		return okResp(s.engine.HandlePreHook(p))

	case "hook.post":
		var p engine.PostHookRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		return okResp(s.engine.HandlePostHook(p))

	case "hook.stop":
		var p engine.StopHookRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		s.engine.HandleStopHook(p)
		return okResp(map[string]bool{"ok": true})

	case "claim":
		var p engine.ClaimRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleClaim(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "work.begin":
		var p engine.BeginWorkRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleBeginWork(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "work.finish":
		var p engine.FinishWorkRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleFinishWork(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "handoff.write":
		var p engine.HandoffRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleWriteHandoff(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "commit":
		var p engine.CommitRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		return okResp(s.engine.HandleCommit(p))

	case "resource":
		var p engine.ResourceRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleResource(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "status":
		var p struct {
			TargetDir string `json:"targetDir"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.GetStatus(p.TargetDir)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "status.all":
		var p struct {
			FocusDir string `json:"focusDir"`
		}
		_ = json.Unmarshal(req.Params, &p)
		return okResp(s.engine.GetAllStatus(p.FocusDir))

	case "mode.set":
		var p struct {
			RepoDir string `json:"repoDir"`
			Mode    string `json:"mode"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		m, err := s.engine.SetWorkflowMode(p.RepoDir, p.Mode)
		if err != nil {
			return errResp(err)
		}
		return okResp(map[string]string{"workflowMode": m})

	case "worktree.create":
		var p struct {
			RepoDir   string `json:"repoDir"`
			SessionID string `json:"sessionId"`
			BaseRef   string `json:"baseRef"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		rec, err := s.engine.CreateWorktree(p.RepoDir, p.SessionID, p.BaseRef)
		if err != nil {
			return errResp(err)
		}
		return okResp(rec)

	case "worktree.list":
		var p struct {
			RepoDir string `json:"repoDir"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		entries, recs, err := s.engine.ListWorktrees(p.RepoDir)
		if err != nil {
			return errResp(err)
		}
		return okResp(map[string]any{"worktrees": entries, "managed": recs})

	case "worktree.remove":
		var p struct {
			RepoDir string `json:"repoDir"`
			Path    string `json:"path"`
			Force   bool   `json:"force"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		if err := s.engine.RemoveWorktree(p.RepoDir, p.Path, p.Force); err != nil {
			return errResp(err)
		}
		return okResp(map[string]bool{"ok": true})

	case "integrate":
		var p engine.IntegrateRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		res, err := s.engine.HandleIntegrate(p)
		if err != nil {
			return errResp(err)
		}
		return okResp(res)

	case "audit":
		var p struct {
			RepoDir string `json:"repoDir"`
			Days    int    `json:"days"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		rep, err := s.engine.HandleAudit(p.RepoDir, p.Days)
		if err != nil {
			return errResp(err)
		}
		return okResp(rep)

	case "session.clear":
		var p struct {
			RepoDir string `json:"repoDir"`
			Target  string `json:"target"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		n := s.engine.ClearSession(p.RepoDir, p.Target)
		return okResp(map[string]int{"cleared": n})

	case "lock.release":
		var p struct {
			RepoDir string `json:"repoDir"`
			LockID  string `json:"lockId"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		ok := s.engine.ForceReleaseLock(p.RepoDir, p.LockID)
		return okResp(map[string]bool{"released": ok})

	case "config.set":
		var p struct {
			Enforcement string `json:"enforcement"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		m, err := s.engine.SetEnforcementMode(p.Enforcement)
		if err != nil {
			return errResp(err)
		}
		return okResp(map[string]string{"enforcementMode": m})

	case "events":
		var p struct {
			RepoDir string `json:"repoDir"`
			SinceID int64  `json:"sinceId"`
			Prefix  string `json:"prefix"`
			Limit   int    `json:"limit"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		ev, err := s.engine.QueryEvents(p.RepoDir, p.SinceID, p.Prefix, p.Limit)
		if err != nil {
			return errResp(err)
		}
		return okResp(ev)

	case "gc":
		var p struct {
			RepoDir   string `json:"repoDir"`
			StaleDays int    `json:"staleDays"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(err)
		}
		stats, reaped, err := s.engine.RunGC(p.RepoDir, p.StaleDays)
		if err != nil {
			return errResp(err)
		}
		return okResp(map[string]any{"reaped": reaped, "stats": stats})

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
