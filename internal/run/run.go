package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/worktree"
)

// MutexOptions configures `kith mutex <name> -- <cmd...>`.
type MutexOptions struct {
	RepoDir       string
	SessionID     string
	MutexName     string
	Command       []string
	WaitTimeout   time.Duration
	LeaseTTL      time.Duration
	MaxHold       time.Duration
	SocketPath    string
	Stdin         io.Reader
	Stdout        io.Writer
	Stderr        io.Writer
	renewInterval time.Duration
}

// RunMutex acquires a renewable daemon mutex lease, executes the command in an isolated
// process group with automatic lease renewal, and tears down the group cleanly on signal.
func RunMutex(opts MutexOptions) int {
	stderr := &lockedWriter{w: stderrOrDefault(opts.Stderr)}
	if len(opts.Command) == 0 {
		fmt.Fprintln(stderr, "kith mutex: command is required after --")
		return 2
	}
	if opts.MutexName == "" {
		fmt.Fprintln(stderr, "kith mutex: mutex name is required")
		return 2
	}
	ttl := opts.LeaseTTL
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	waitTimeout := opts.WaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = 10 * time.Minute
	}
	sessID := opts.SessionID
	if sessID == "" {
		sessID = fmt.Sprintf("mutex-%d", os.Getpid())
	}

	dc := daemon.NewClient(opts.SocketPath)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Wait for exclusive mutex lease.
	deadline := time.Now().Add(waitTimeout)
	announcedWait := false
	maxHoldSec := 0
	if opts.MaxHold > 0 {
		maxHoldSec = int(math.Ceil(opts.MaxHold.Seconds()))
	}
	var token string
	for {
		var res engine.ResourceResponse
		err := dc.Call("resource", engine.ResourceRequest{
			RepoDir:        opts.RepoDir,
			SessionID:      sessID,
			Action:         "acquire_mutex",
			Name:           opts.MutexName,
			Exclusive:      true,
			TTLSeconds:     int(ttl.Seconds()),
			MaxHoldSeconds: maxHoldSec,
		}, &res)
		if err != nil {
			fmt.Fprintf(stderr, "kith mutex: daemon error: %v\n", err)
			return 1
		}
		if res.OK && res.Acquired {
			token = res.Token
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "kith mutex: timed out waiting for %q (held by %s)\n", opts.MutexName, res.Holder)
			return 1
		}
		if !announcedWait {
			announcedWait = true
			fmt.Fprintf(stderr, "[kith] waiting for mutex %q (held by %s)...\n", opts.MutexName, res.Holder)
		}
		select {
		case <-ctx.Done():
			return 130
		case <-time.After(150 * time.Millisecond):
		}
	}

	// Renew lease periodically while the supervised command runs.
	// Wait for the renewal goroutine to exit BEFORE releasing the mutex so an in-flight
	// renewal can never re-acquire the lease after release.
	cmdCtx, cancelCmd := context.WithCancel(ctx)
	defer cancelCmd()

	renewStop := make(chan struct{})
	renewExited := make(chan struct{})
	go func() {
		defer close(renewExited)
		interval := opts.renewInterval
		if interval <= 0 {
			interval = max(ttl/3, 2*time.Second)
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var maxHoldTimer *time.Timer
		var maxHoldC <-chan time.Time
		if opts.MaxHold > 0 {
			maxHoldTimer = time.NewTimer(opts.MaxHold)
			defer maxHoldTimer.Stop()
			maxHoldC = maxHoldTimer.C
		}
		for {
			select {
			case <-renewStop:
				return
			case <-maxHoldC:
				fmt.Fprintf(stderr, "kith mutex: max hold limit (%s) reached for %q; stopping lease renewal (lease expires after %s TTL)\n", opts.MaxHold, opts.MutexName, ttl)
				return
			case <-ticker.C:
				var res engine.ResourceResponse
				err := dc.Call("resource", engine.ResourceRequest{
					RepoDir:    opts.RepoDir,
					SessionID:  sessID,
					Action:     "acquire_mutex",
					Name:       opts.MutexName,
					Token:      token,
					Exclusive:  true,
					TTLSeconds: int(ttl.Seconds()),
				}, &res)
				if err == nil && res.OK && !res.Acquired {
					if res.Error != "" {
						fmt.Fprintf(stderr, "kith mutex: %s; stopping lease renewal\n", res.Error)
						return
					}
					fmt.Fprintf(stderr, "kith mutex: lost lease on %q (now held by %s); stopping command\n", opts.MutexName, res.Holder)
					cancelCmd()
					return
				}
			}
		}
	}()

	defer func() {
		close(renewStop)
		<-renewExited
		var ignored engine.ResourceResponse
		_ = dc.Call("resource", engine.ResourceRequest{
			RepoDir:   opts.RepoDir,
			SessionID: sessID,
			Action:    "release_mutex",
			Name:      opts.MutexName,
			Token:     token,
		}, &ignored)
	}()

	// Give the command a real file as it is. Through a wrapper it would get a pipe, so it would lose
	// the terminal, and a background process holding the pipe open would keep the mutex held.
	childStderr := io.Writer(stderr)
	if f, ok := stderr.w.(*os.File); ok {
		childStderr = f
	}
	return execSupervised(cmdCtx, opts.RepoDir, opts.Command, os.Environ(), opts.Stdin, opts.Stdout, childStderr)
}

// WrapOptions configures `kith run [--worktree] -- <cmd...>`.
type WrapOptions struct {
	RepoDir         string
	Title           string
	IsolateWorktree bool
	Command         []string
	SocketPath      string
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
}

// RunWrapped registers a Kith session (and optional isolated worktree), runs a headless
// command with KITH_AGENT_ID injected, and cleanly finishes + prunes untouched worktrees on exit.
func RunWrapped(opts WrapOptions) int {
	if len(opts.Command) == 0 {
		fmt.Fprintln(stderrOrDefault(opts.Stderr), "kith run: command is required after --")
		return 2
	}
	title := opts.Title
	if title == "" {
		title = "kith run: " + opts.Command[0]
	}
	dc := daemon.NewClient(opts.SocketPath)
	var begin engine.BeginWorkResponse
	if err := dc.Call("work.begin", engine.BeginWorkRequest{
		RepoDir:         opts.RepoDir,
		Client:          "run",
		PID:             proc.ResolveOwnerPID(),
		Title:           title,
		IsolateWorktree: opts.IsolateWorktree,
	}, &begin); err != nil {
		fmt.Fprintf(stderrOrDefault(opts.Stderr), "kith run: %v\n", err)
		return 1
	}

	runDir := opts.RepoDir
	createdWT := ""
	if begin.Worktree != nil && begin.Worktree.Path != "" {
		runDir = begin.Worktree.Path
		createdWT = begin.Worktree.Path
	}
	env := append(os.Environ(), "KITH_AGENT_ID="+begin.SessionID)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	code := execSupervised(ctx, runDir, opts.Command, env, opts.Stdin, opts.Stdout, opts.Stderr)

	var fin engine.FinishWorkResponse
	_ = dc.Call("work.finish", engine.FinishWorkRequest{
		RepoDir:   opts.RepoDir,
		SessionID: begin.SessionID,
		Abandon:   code != 0,
	}, &fin)

	// Automatically prune untouched clean worktrees created solely for this run.
	if createdWT != "" {
		if dirty, err := worktree.IsDirty(createdWT); err == nil && !dirty {
			var ignored map[string]bool
			err := dc.Call("worktree.remove", map[string]any{
				"repoDir": opts.RepoDir,
				"path":    createdWT,
				"force":   false,
			}, &ignored)
			if err != nil && opts.Stderr != nil {
				fmt.Fprintf(opts.Stderr, "kith run: kept its worktree. %v\n", err)
			}
		}
	}
	return code
}

func execSupervised(ctx context.Context, dir string, argv []string, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = stdin
	} else {
		cmd.Stdin = os.Stdin
	}
	if stdout != nil {
		cmd.Stdout = stdout
	} else {
		cmd.Stdout = os.Stdout
	}
	cmd.Stderr = stderrOrDefault(stderr)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderrOrDefault(stderr), "kith exec %s: %v\n", argv[0], err)
		return 127
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return exitCode(err)
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case err := <-done:
				return exitCode(err)
			case <-time.After(500 * time.Millisecond):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-done
				return 130
			}
		}
		return 130
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	return 1
}

func stderrOrDefault(w io.Writer) io.Writer {
	if w != nil {
		return w
	}
	return os.Stderr
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
