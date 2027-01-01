package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/cli"
	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/gitops"
	"github.com/connorhriley/kith/internal/hook"
	"github.com/connorhriley/kith/internal/install"
	"github.com/connorhriley/kith/internal/mcp"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/repo"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// Allow global leading flags like `kith --repo /path session clear ...` or `kith --socket /sock status`.
	var leadingFlags []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-v", "--version", "-h", "--help":
			break
		case "--repo", "--socket":
			if len(args) >= 2 {
				leadingFlags = append(leadingFlags, args[0], args[1])
				args = args[2:]
				continue
			}
		default:
			if strings.HasPrefix(args[0], "--repo=") || strings.HasPrefix(args[0], "--socket=") {
				leadingFlags = append(leadingFlags, args[0])
				args = args[1:]
				continue
			}
		}
		break
	}
	if len(args) == 0 {
		return cmdStatus(leadingFlags)
	}
	subArgs := withGlobalFlags(args[1:], leadingFlags)
	code := runCommand(args, subArgs)
	if code == 2 && asksForHelp(subArgs) {
		return 0 // The usage was what they wanted.
	}
	return code
}

// withGlobalFlags adds flags given before the command to its own, ahead of any "--" so they never become part
// of a command that Kith is asked to run.
func withGlobalFlags(args, global []string) []string {
	at := slices.Index(args, "--")
	if at < 0 {
		at = len(args)
	}
	return slices.Concat(args[:at], global, args[at:])
}

func asksForHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

func runCommand(args, subArgs []string) int {
	switch args[0] {
	case "-v", "--version", "version":
		fmt.Println(version.Version)
		return 0
	case "-h", "--help", "help":
		printHelp()
		return 0
	case "daemon":
		return cmdDaemon(subArgs)
	case "hook":
		return cmdHook(subArgs)
	case "mcp":
		return cmdMCP(subArgs)
	case "status":
		return cmdStatus(subArgs)
	case "top":
		return cmdStatus(append([]string{"--watch"}, subArgs...))
	case "brief":
		return cmdBrief(subArgs)
	case "commit":
		return cmdCommit(subArgs)
	case "claim":
		return cmdClaim(subArgs)
	case "handoff":
		return cmdHandoff(subArgs)
	case "mode":
		return cmdMode(subArgs)
	case "worktree":
		return cmdWorktree(subArgs)
	case "integrate":
		return cmdIntegrate(subArgs)
	case "audit":
		return cmdAudit(subArgs)
	case "watch":
		return cmdWatch(subArgs)
	case "mutex":
		return cmdMutex(subArgs)
	case "run":
		return cmdRun(subArgs)
	case "session":
		return cmdSession(subArgs)
	case "events":
		return cmdEvents(subArgs)
	case "gc":
		return cmdGC(subArgs)
	case "doctor":
		return cmdDoctor(subArgs)
	case "install", "setup":
		return cmdInstall(subArgs)
	case "uninstall":
		return cmdUninstall(subArgs)
	case "module", "modules":
		return cmdModule(subArgs)
	default:
		if fi, err := os.Stat(args[0]); err == nil && fi.IsDir() {
			return cmdStatus(append([]string{args[0]}, subArgs...))
		}
		if code, handled := tryForwardModule(args[0], subArgs); handled {
			return code
		}
		fmt.Fprintf(os.Stderr, "Unknown command: %s\nRun `kith help` for usage.\n", args[0])
		return 1
	}
}

func cmdDaemon(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	sockPath := fs.String("socket", "", "Unix socket path")
	dbPath := fs.String("db", "", "SQLite database path")
	lockPath := fs.String("lock", "", "Daemon lockfile path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	repo.ClearGitEnv()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	srv, err := daemon.Start(ctx, daemon.Options{
		SocketPath: *sockPath,
		LockPath:   *lockPath,
		DBPath:     *dbPath,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith daemon: %v\n", err)
		return 1
	}
	srv.Wait()
	return 0
}

func cmdHook(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Expected: kith hook pre|post|stop|event|session-start|pre-commit|ask|wait")
		return 2
	}
	phase := args[0]
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	client := fs.String("client", "claude", "Client name (claude, codex, cursor, antigravity)")
	repoDir := fs.String("repo", "", "Repository path")
	agent := fs.String("agent", "", "Explicit agent or session ID")
	tool := fs.String("tool", "", "Tool name")
	file := fs.String("file", "", "File path")
	cmd := fs.String("cmd", "", "Shell command")
	eventType := fs.String("type", "", "Hook event type (prompt, notification, activity)")
	enforcement := fs.String("enforcement", "", "Enforcement mode override (block, warn, off; default: daemon setting)")
	sock := fs.String("socket", "", "Daemon socket path")
	_ = fs.Bool("auto", true, "Auto-session mode (always enabled in Go daemon)")
	if err := parseFlags(fs, args[1:]); err != nil {
		return 2
	}
	var stdinReader *os.File
	if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
		stdinReader = os.Stdin
	}
	return hook.Run(hook.Options{
		Phase:       phase,
		Client:      *client,
		RepoDir:     *repoDir,
		SessionID:   *agent,
		ToolName:    *tool,
		FilePath:    *file,
		Command:     *cmd,
		EventType:   *eventType,
		Enforcement: *enforcement,
		SocketPath:  *sock,
		Stdin:       stdinReader,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
	})
}

func cmdMCP(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Default repository path")
	sock := fs.String("socket", "", "Daemon socket path")
	_ = fs.Bool("compact", true, "Compact 6-tool surface (default)")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	srv := mcp.NewServer(*repoDir, *sock)
	if err := srv.ServeStdio(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "kith mcp: %v\n", err)
		return 1
	}
	return 0
}

func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	watch := fs.Bool("watch", false, "Stream live push updates from daemon")
	watchShort := fs.Bool("w", false, "Alias for --watch")
	repoFlag := fs.String("repo", "", "Repository path")
	sock := fs.String("socket", "", "Daemon socket path")
	_ = fs.Bool("human", false, "Human-readable output (default)")
	_ = fs.Bool("offline", false, "Accepted for compatibility (daemon reads are non-mutating)")
	_ = fs.Bool("coordination-only", false, "Accepted for compatibility")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := *repoFlag
	if target == "" {
		target = firstPositionalOrCWD(fs.Args())
	}
	dc := daemon.NewClient(*sock)

	render := func() error {
		var ws engine.WorkspaceStatus
		if err := dc.Call("status", map[string]string{"targetDir": target}, &ws); err != nil {
			return err
		}
		if *asJSON {
			printJSON(ws)
		} else {
			if *watch || *watchShort {
				fmt.Print("\033[H\033[2J")
			}
			fmt.Print(cli.FormatStatusHuman(ws))
		}
		return nil
	}

	if err := render(); err != nil {
		fmt.Fprintf(os.Stderr, "kith status: %v\n", err)
		return 1
	}
	if !*watch && !*watchShort {
		return 0
	}

	// Push-driven live view over Unix socket (zero polling CPU).
	sockPath := *sock
	if sockPath == "" {
		sockPath = version.SocketPath()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	for ctx.Err() == nil {
		conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
		if err != nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		go func() {
			<-ctx.Done()
			_ = conn.Close()
		}()
		_, _ = conn.Write([]byte(`{"method":"subscribe"}` + "\n"))
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			_ = render()
		}
		_ = conn.Close()
		if ctx.Err() == nil {
			time.Sleep(300 * time.Millisecond)
		}
	}
	return 0
}

func cmdBrief(args []string) int {
	fs := flag.NewFlagSet("brief", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	quiet := fs.Bool("quiet", false, "Stay silent when nothing is active")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := firstPositionalOrCWD(fs.Args())
	dc := daemon.NewClient(*sock)
	var ws engine.WorkspaceStatus
	if err := dc.Call("status", map[string]string{"targetDir": target}, &ws); err != nil {
		fmt.Fprintf(os.Stderr, "kith brief: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(ws)
		return 0
	}
	text := hook.FormatBriefQuiet(ws)
	if text == "" {
		if !*quiet {
			fmt.Printf("No active sessions, claims, or handoffs in %s.\n", target)
		}
		return 0
	}
	fmt.Println(text)
	return 0
}

func cmdCommit(args []string) int {
	fs := flag.NewFlagSet("commit", flag.ContinueOnError)
	msg := fs.String("m", "", "Commit message")
	msgLong := fs.String("message", "", "Commit message")
	session := fs.String("session", "", "Explicit session ID")
	agent := fs.String("agent", "", "Alias for --session")
	repoDir := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	commitMsg := strings.TrimSpace(*msg)
	if commitMsg == "" {
		commitMsg = strings.TrimSpace(*msgLong)
	}
	sessID := strings.TrimSpace(*session)
	if sessID == "" {
		sessID = strings.TrimSpace(*agent)
	}
	if sessID == "" {
		sessID = strings.TrimSpace(os.Getenv("KITH_AGENT_ID"))
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	dc := daemon.NewClient(*sock)
	var res gitops.CommitResult
	if err := dc.Call("commit", engine.CommitRequest{
		RepoDir:   target,
		SessionID: sessID,
		PID:       proc.ResolveOwnerPID(),
		Message:   commitMsg,
		Files:     fs.Args(),
	}, &res); err != nil {
		fmt.Fprintf(os.Stderr, "kith commit: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(res)
	} else if !res.OK {
		fmt.Fprintf(os.Stderr, "kith commit failed: %s\n", res.Error)
		return 1
	} else {
		short := res.CommitSHA
		if len(short) > 7 {
			short = short[:7]
		}
		fmt.Printf("Committed %s on %s (%d file(s)): %s\n", short, res.Branch, len(res.CommittedFiles), strings.Join(res.CommittedFiles, ", "))
		if res.Warning != "" {
			fmt.Fprintf(os.Stderr, "kith commit: %s\n", res.Warning)
		}
	}
	if !res.OK {
		return 1
	}
	return 0
}

func cmdClaim(args []string) int {
	fs := flag.NewFlagSet("claim", flag.ContinueOnError)
	session := fs.String("session", "", "Session ID")
	fs.StringVar(session, "agent", "", "Alias for --session")
	reason := fs.String("reason", "", "Claim reason")
	release := fs.Bool("release", false, "Release specified claims (or all if omitted)")
	repoDir := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	dc := daemon.NewClient(*sock)
	var res engine.ClaimResponse
	if err := dc.Call("claim", engine.ClaimRequest{
		RepoDir:   target,
		SessionID: *session,
		Client:    "cli",
		PID:       proc.ResolveOwnerPID(),
		Patterns:  fs.Args(),
		Reason:    *reason,
		Release:   *release,
	}, &res); err != nil {
		fmt.Fprintf(os.Stderr, "kith claim: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(res)
	} else if !res.OK {
		for _, c := range res.Conflicts {
			fmt.Fprintf(os.Stderr, "Conflict: %q overlaps %s (%s)\n", c.Requested, c.HeldBy, c.Pattern)
		}
		return 2
	} else if *release {
		fmt.Printf("Released %d claim(s) for %s.\n", res.Released, res.SessionID)
	} else {
		fmt.Printf("Claimed %d pattern(s) for %s: %s\n", len(res.Acquired), res.SessionID, strings.Join(res.Acquired, ", "))
	}
	return 0
}

func cmdHandoff(args []string) int {
	if len(args) == 0 || args[0] == "list" {
		subArgs := args
		if len(args) > 0 && args[0] == "list" {
			subArgs = args[1:]
		}
		fs := flag.NewFlagSet("handoff list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Output JSON")
		sock := fs.String("socket", "", "Daemon socket path")
		if err := parseFlags(fs, subArgs); err != nil {
			return 2
		}
		target := firstPositionalOrCWD(fs.Args())
		dc := daemon.NewClient(*sock)
		var ws engine.WorkspaceStatus
		if err := dc.Call("status", map[string]string{"targetDir": target}, &ws); err != nil {
			fmt.Fprintf(os.Stderr, "kith handoff: %v\n", err)
			return 1
		}
		var all []store.HandoffRecord
		for _, r := range ws.Repos {
			all = append(all, r.Handoffs...)
		}
		if *asJSON {
			printJSON(all)
			return 0
		}
		if len(all) == 0 {
			fmt.Println("No recent handoffs.")
			return 0
		}
		for _, h := range all {
			fmt.Printf("[%s] %s (%s): %s\n", h.Kind, h.SessionID, h.Branch, h.Summary)
		}
		return 0
	}
	if args[0] == "write" {
		fs := flag.NewFlagSet("handoff write", flag.ContinueOnError)
		summary := fs.String("summary", "", "Handoff summary")
		kind := fs.String("kind", "progress", "Handoff kind (progress, blocked, done)")
		session := fs.String("session", "", "Session ID")
		taskID := fs.String("task", "", "Task ID")
		releaseTask := fs.Bool("release-task", false, "Return task to queue")
		repoDir := fs.String("repo", "", "Repository path")
		asJSON := fs.Bool("json", false, "Output JSON")
		sock := fs.String("socket", "", "Daemon socket path")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 2
		}
		target := *repoDir
		if target == "" {
			target, _ = os.Getwd()
		}
		dc := daemon.NewClient(*sock)
		var rec store.HandoffRecord
		if err := dc.Call("handoff.write", engine.HandoffRequest{
			RepoDir:     target,
			SessionID:   *session,
			TaskID:      *taskID,
			Kind:        *kind,
			Summary:     *summary,
			Files:       fs.Args(),
			ReleaseTask: *releaseTask,
		}, &rec); err != nil {
			fmt.Fprintf(os.Stderr, "kith handoff write: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(rec)
		} else {
			fmt.Printf("Recorded handoff %s (%s).\n", rec.ID, rec.Kind)
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "Expected: kith handoff list|write")
	return 2
}

func cmdSession(args []string) int {
	if len(args) == 0 || args[0] != "clear" {
		fmt.Fprintln(os.Stderr, "Expected: kith session clear [session-id|session-key]")
		return 2
	}
	fs := flag.NewFlagSet("session clear", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args[1:]); err != nil {
		return 2
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	who := ""
	if fs.NArg() > 0 {
		who = fs.Arg(0)
	}
	dc := daemon.NewClient(*sock)
	var out map[string]int
	if err := dc.Call("session.clear", map[string]string{
		"repoDir": target,
		"target":  who,
	}, &out); err != nil {
		fmt.Fprintf(os.Stderr, "kith session clear: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(out)
	} else {
		fmt.Printf("Cleared %d session(s).\n", out["cleared"])
	}
	return 0
}

func cmdEvents(args []string) int {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	since := fs.Int64("since", 0, "Return events with ID > since")
	prefix := fs.String("type", "", "Filter by event type prefix")
	limit := fs.Int("limit", 50, "Maximum events to return")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := firstPositionalOrCWD(fs.Args())
	dc := daemon.NewClient(*sock)
	var ev []store.EventRecord
	if err := dc.Call("events", map[string]any{
		"repoDir": target,
		"sinceId": *since,
		"prefix":  *prefix,
		"limit":   *limit,
	}, &ev); err != nil {
		fmt.Fprintf(os.Stderr, "kith events: %v\n", err)
		return 1
	}
	if *asJSON {
		var nextSince int64
		if len(ev) > 0 {
			nextSince = ev[len(ev)-1].ID
		}
		printJSON(map[string]any{"events": ev, "nextSince": nextSince})
		return 0
	}
	for _, e := range ev {
		ts := time.UnixMilli(e.Timestamp).Format("15:04:05")
		fmt.Printf("#%-6d %s  %-18s  %s\n", e.ID, ts, e.EventType, e.SessionID)
	}
	return 0
}

func cmdGC(args []string) int {
	fs := flag.NewFlagSet("gc", flag.ContinueOnError)
	days := fs.Int("days", 14, "Retention window in days")
	repoFlag := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	dryRun := fs.Bool("dry-run", false, "Preview records that would be pruned without modifying state")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := *repoFlag
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	dc := daemon.NewClient(*sock)
	var out struct {
		DryRun bool          `json:"dryRun,omitempty"`
		Reaped int           `json:"reaped"`
		Stats  store.GCStats `json:"stats"`
	}
	if err := dc.Call("gc", map[string]any{
		"repoDir":   target,
		"staleDays": *days,
		"dryRun":    *dryRun,
	}, &out); err != nil {
		fmt.Fprintf(os.Stderr, "kith gc: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(out)
	} else if *dryRun {
		fmt.Printf("Kith GC (dry-run): would reap %d dead session(s); would prune %d locks, %d sessions, %d tasks, %d handoffs, %d events.\n",
			out.Reaped, out.Stats.PrunedLocks, out.Stats.PrunedSessions, out.Stats.PrunedTasks, out.Stats.PrunedHandoffs, out.Stats.PrunedEvents)
	} else {
		fmt.Printf("Kith GC: reaped %d dead session(s); pruned %d locks, %d sessions, %d tasks, %d handoffs, %d events.\n",
			out.Reaped, out.Stats.PrunedLocks, out.Stats.PrunedSessions, out.Stats.PrunedTasks, out.Stats.PrunedHandoffs, out.Stats.PrunedEvents)
	}
	return 0
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	_ = fs.Bool("human", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := *repoFlag
	if target == "" {
		target = firstPositionalOrCWD(fs.Args())
	}
	rep := install.Doctor(target, *sock)
	if *asJSON {
		printJSON(rep)
	} else {
		fmt.Print(cli.FormatReportHuman("Kith doctor", rep))
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func cmdInstall(args []string) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Preview without modifying configs")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Bool("human", false, "Human-readable output")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := firstPositionalOrCWD(fs.Args())
	rep := install.Install(target, *dryRun)
	if *asJSON {
		printJSON(rep)
	} else {
		fmt.Print(cli.FormatReportHuman("Kith install", rep))
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func cmdUninstall(args []string) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Preview without modifying configs")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	rep := install.Uninstall(*dryRun)
	if *asJSON {
		printJSON(rep)
	} else {
		fmt.Print(cli.FormatReportHuman("Kith uninstall", rep))
	}
	if !rep.OK {
		return 1
	}
	return 0
}

// parseFlags parses Go flags even when interspersed after positional arguments
// (e.g. `kith doctor /path/to/repo --json` or `kith status /path --watch`).
func parseFlags(fs *flag.FlagSet, args []string) error {
	boolFlags := make(map[string]bool)
	fs.VisitAll(func(f *flag.Flag) {
		type boolFlagger interface{ IsBoolFlag() bool }
		if bf, ok := f.Value.(boolFlagger); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagArgs = append(flagArgs, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if !boolFlags[name] && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	return fs.Parse(append(flagArgs, posArgs...))
}

func firstPositionalOrCWD(args []string) string {
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		return args[0]
	}
	cwd, _ := os.Getwd()
	return cwd
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func printHelp() {
	fmt.Printf(`Kith %s - Local coordination for coding agents

Usage:
  kith fleet [dir]                Every agent, live: reply, open, read the diff, land
  kith dispatch "<prompt>"        Queue a scope-aware isolated worktree agent run via Fleet
  kith module list|install|remove Manage sidecar Kith modules (e.g. fleet)
  kith [dir]                      Show active sessions, claims, tasks, and handoffs
  kith status [dir] [-w] [--json] Show or live-stream coordination status
  kith top [dir]                  Live push-driven status view (0%% idle CPU)
  kith brief [dir] [--quiet]      Concise summary for agents
  kith commit -m <msg> [files...] Safe scoped Git commit in a shared checkout
  kith claim [--release] <pats>   Acquire or release file/glob/symbol claims
  kith worktree list|create|rm|trust  Manage isolated Git worktrees and trusted setup hooks
  kith integrate <branch>         Verified merge (--squash|--rebase|--cleanup|--dry-run)
  kith mode [main|worktrees]      Get or set repository workflow mode
  kith mutex <name> -- <cmd>      Run a command under a renewable exclusive mutex
  kith run [--worktree] -- <cmd>  Wrap a headless agent/command with Kith session
  kith audit [dir] [--days N]     Scan lock conflicts, cross-branch overlap, churn
  kith handoff list|write         Read or record structured handoff notes
  kith events [dir] [--since N]   Tail durable coordination events
  kith session clear [target]     Release a session and its locks
  kith install / uninstall        Wire MCP servers, global hooks, and daemon autostart
  kith doctor [dir]               Verify daemon health, latency, and repository state
  kith gc [dir]                   Reap expired sessions and compact SQLite
  kith mcp                        Run compact 6-tool stdio MCP server
  kith daemon                     Run the single-owner background daemon
`, version.Version)
}
