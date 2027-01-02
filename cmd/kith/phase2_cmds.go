package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/audit"
	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/merge"
	krun "github.com/connorhriley/kith/internal/run"
	"github.com/connorhriley/kith/internal/store"
	"github.com/connorhriley/kith/internal/worktree"
)

func cmdMode(args []string) int {
	fs := flag.NewFlagSet("mode", flag.ContinueOnError)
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
	if fs.NArg() == 0 {
		var ws engine.WorkspaceStatus
		if err := dc.Call("status", map[string]string{"targetDir": target}, &ws); err != nil {
			fmt.Fprintf(os.Stderr, "kith mode: %v\n", err)
			return 1
		}
		if len(ws.Repos) == 0 {
			fmt.Fprintln(os.Stderr, "kith mode: not a git repository")
			return 1
		}
		if *asJSON {
			printJSON(map[string]string{"workflowMode": ws.Repos[0].WorkflowMode})
		} else {
			fmt.Println(ws.Repos[0].WorkflowMode)
		}
		return 0
	}
	var out map[string]string
	if err := dc.Call("mode.set", map[string]string{"repoDir": target, "mode": fs.Arg(0)}, &out); err != nil {
		fmt.Fprintf(os.Stderr, "kith mode: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(out)
	} else {
		fmt.Printf("Workflow mode set to %s.\n", out["workflowMode"])
	}
	return 0
}

func cmdWorktree(args []string) int {
	sub := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	fs := flag.NewFlagSet("worktree", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path")
	session := fs.String("session", "", "Session ID")
	baseRef := fs.String("base", "", "Base commit or branch")
	force := fs.Bool("force", false, "Force removal even if dirty or adopted")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, rest); err != nil {
		return 2
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	dc := daemon.NewClient(*sock)

	switch sub {
	case "list":
		var out struct {
			Worktrees []worktree.Entry       `json:"worktrees"`
			Managed   []store.WorktreeRecord `json:"managed"`
		}
		if err := dc.Call("worktree.list", map[string]string{"repoDir": target}, &out); err != nil {
			fmt.Fprintf(os.Stderr, "kith worktree list: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(out)
			return 0
		}
		for _, w := range out.Worktrees {
			tag := ""
			if w.IsPrimary {
				tag = " (primary)"
			}
			fmt.Printf("%s  [%s]%s\n", w.Path, w.Branch, tag)
		}
		return 0

	case "create", "add":
		sessID := strings.TrimSpace(*session)
		if sessID == "" && fs.NArg() > 0 {
			sessID = strings.TrimSpace(fs.Arg(0))
		}
		var rec store.WorktreeRecord
		if err := dc.Call("worktree.create", map[string]string{
			"repoDir":   target,
			"sessionId": sessID,
			"baseRef":   *baseRef,
		}, &rec); err != nil {
			fmt.Fprintf(os.Stderr, "kith worktree create: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(rec)
		} else {
			fmt.Printf("Created worktree %s on branch %s.\n", rec.Path, rec.Branch)
		}
		return 0

	case "remove", "rm":
		if fs.NArg() == 0 {
			fmt.Fprintln(os.Stderr, "Expected: kith worktree remove <path>")
			return 2
		}
		var out map[string]bool
		if err := dc.Call("worktree.remove", map[string]any{
			"repoDir": target,
			"path":    fs.Arg(0),
			"force":   *force,
		}, &out); err != nil {
			fmt.Fprintf(os.Stderr, "kith worktree remove: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(out)
		} else {
			fmt.Printf("Removed worktree %s.\n", fs.Arg(0))
		}
		return 0

	case "trust":
		hooks, digest, err := worktree.TrustRepoHooks(target)
		if err != nil {
			fmt.Fprintf(os.Stderr, "kith worktree trust: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(map[string]any{"repo": target, "digest": digest, "hooks": hooks})
		} else {
			fmt.Printf("Trusted .kith.toml hooks for %s (sha256 %s).\n", target, digest[:12])
			if hooks.Setup != "" {
				fmt.Printf("  setup:    %s\n", hooks.Setup)
			}
			if hooks.Teardown != "" {
				fmt.Printf("  teardown: %s\n", hooks.Teardown)
			}
		}
		return 0

	case "untrust":
		if err := worktree.UntrustRepoHooks(target); err != nil {
			fmt.Fprintf(os.Stderr, "kith worktree untrust: %v\n", err)
			return 1
		}
		fmt.Printf("Removed .kith.toml trust for %s.\n", target)
		return 0

	default:
		fmt.Fprintln(os.Stderr, "Expected: kith worktree list|create|remove|trust|untrust")
		return 2
	}
}

func cmdIntegrate(args []string) int {
	fs := flag.NewFlagSet("integrate", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path")
	session := fs.String("session", "", "Session ID")
	branch := fs.String("branch", "", "Source branch to integrate")
	targetBranch := fs.String("into", "", "Target branch (defaults to primary HEAD branch)")
	verifyCmd := fs.String("verify", "", "Optional verification command run in staged merge tree")
	timeoutSec := fs.Int("timeout", 180, "Verification timeout in seconds")
	squash := fs.Bool("squash", false, "Squash branch changes into a single linear commit")
	rebase := fs.Bool("rebase", false, "Rebase branch commits linearly onto target branch")
	message := fs.String("m", "", "Optional commit message for --squash or merge")
	cleanup := fs.Bool("cleanup", false, "Remove clean Kith worktree and branch after successful integration")
	dryRun := fs.Bool("dry-run", false, "Run merge, overlap, and verify checks without moving the target branch")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	strategy := "merge"
	if *squash && *rebase {
		fmt.Fprintln(os.Stderr, "kith integrate: --squash and --rebase are mutually exclusive")
		return 2
	}
	if *squash {
		strategy = "squash"
	} else if *rebase {
		strategy = "rebase"
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	srcBranch := *branch
	if srcBranch == "" && fs.NArg() > 0 {
		srcBranch = fs.Arg(0)
	}
	dc := daemon.NewClient(*sock)
	var res merge.Result
	// Integrations queue behind each other, so leave room for one ahead of this one.
	wait := 2*time.Duration(*timeoutSec)*time.Second + time.Minute
	if err := dc.CallTimeout("integrate", wait, engine.IntegrateRequest{
		RepoDir:        target,
		SessionID:      *session,
		SourceBranch:   srcBranch,
		TargetBranch:   *targetBranch,
		VerifyCmd:      *verifyCmd,
		TimeoutSeconds: *timeoutSec,
		Strategy:       strategy,
		CommitMessage:  *message,
		DryRun:         *dryRun,
		Cleanup:        *cleanup,
	}, &res); err != nil {
		fmt.Fprintf(os.Stderr, "kith integrate: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(res)
	} else if !res.OK {
		fmt.Fprintf(os.Stderr, "Integration failed (%s -> %s): %s\n", res.SourceBranch, res.TargetBranch, res.Diagnostics)
		return 1
	} else {
		short := res.ResultCommit
		if len(short) > 7 {
			short = short[:7]
		}
		if *dryRun {
			fmt.Printf("Dry-run OK: %s -> %s (%s, %d file(s), staged %s).\n", res.SourceBranch, res.TargetBranch, res.Strategy, len(res.ChangedFiles), short)
			return 0
		}
		cleanNote := ""
		if res.CleanedUp {
			cleanNote = ", cleaned up worktree"
		}
		fmt.Printf("Integrated %s into %s (%s %s, %d file(s)%s).\n", res.SourceBranch, res.TargetBranch, res.Strategy, short, len(res.ChangedFiles), cleanNote)
	}
	if !res.OK {
		return 1
	}
	return 0
}

func cmdAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	days := fs.Int("days", 14, "History window in days")
	repoFlag := fs.String("repo", "", "Repository path")
	asJSON := fs.Bool("json", false, "Output JSON")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := *repoFlag
	if target == "" {
		target = firstPositionalOrCWD(fs.Args())
	}
	dc := daemon.NewClient(*sock)
	var rep audit.Report
	if err := dc.Call("audit", map[string]any{"repoDir": target, "days": *days}, &rep); err != nil {
		fmt.Fprintf(os.Stderr, "kith audit: %v\n", err)
		return 1
	}
	if *asJSON {
		printJSON(rep)
		return 0
	}
	fmt.Printf("Kith audit  %s  (last %d days)\n", rep.Repository, rep.Days)
	fmt.Printf("  Lock conflicts recorded: %d\n", rep.ConflictEvents)
	for _, f := range rep.TopConflictFiles {
		fmt.Printf("    %3dx  %s\n", f.Count, f.File)
	}
	if len(rep.CrossBranchFiles) > 0 {
		fmt.Printf("  Cross-branch overlaps (%d):\n", len(rep.CrossBranchFiles))
		for _, c := range rep.CrossBranchFiles {
			fmt.Printf("    %s  (%s)\n", c.File, strings.Join(c.Branches, ", "))
		}
	}
	if len(rep.HotspotFiles) > 0 {
		fmt.Printf("  Top churn hotspots:\n")
		for i, h := range rep.HotspotFiles {
			if i >= 5 {
				break
			}
			fmt.Printf("    %3dx  %s\n", h.Count, h.File)
		}
	}
	return 0
}

func cmdWatch(args []string) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	_ = fs.Bool("once", true, "Run one snapshot")
	_ = fs.Bool("raw", false, "Output raw JSON")
	_ = fs.Bool("json", false, "Output JSON")
	_ = fs.Bool("include-presence", false, "Include daemon-known repos")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, args); err != nil {
		return 2
	}
	target := firstPositionalOrCWD(fs.Args())
	dc := daemon.NewClient(*sock)
	var ws engine.WorkspaceStatus
	if err := dc.Call("status", map[string]string{"targetDir": target}, &ws); err != nil {
		printJSON(map[string]any{
			"complete":          false,
			"ownershipComplete": false,
			"errors":            []map[string]string{{"repository": target, "message": err.Error()}},
			"repos":             []string{},
			"worktrees":         []any{},
			"collisions":        []any{},
			"recentEdits":       []any{},
			"coordination":      map[string]any{"available": false, "sessions": 0, "working": []any{}, "queued": []any{}, "waiting": []any{}, "using": []any{}, "attention": []any{}},
		})
		return 1
	}

	repos := make([]string, 0, len(ws.Repos))
	worktrees := make([]map[string]any, 0, len(ws.Repos))
	working := make([]map[string]any, 0)
	queued := make([]map[string]any, 0)
	sessionKeys := make([]string, 0)
	attention := make([]map[string]any, 0)
	using := make([]map[string]any, 0)

	for _, r := range ws.Repos {
		repos = append(repos, r.CheckoutRoot)
		agentIDs := make([]string, 0, len(r.Sessions))
		locksBySess := make(map[string][]string)
		for _, l := range r.Locks {
			locksBySess[l.OwnerSessionID] = append(locksBySess[l.OwnerSessionID], l.Pattern)
		}
		taskBySess := make(map[string]store.TaskRecord)
		for _, t := range r.Tasks {
			if t.Status == "active" && t.OwnerSessionID != "" {
				taskBySess[t.OwnerSessionID] = t
			} else if t.Status == "queued" {
				queued = append(queued, map[string]any{"id": t.ID, "title": t.Title, "scopes": t.ScopeGlobs})
			}
		}
		for _, s := range r.Sessions {
			agentIDs = append(agentIDs, s.ID)
			sessionKeys = append(sessionKeys, s.ID)
			t, hasTask := taskBySess[s.ID]
			title := "Active session"
			taskID := s.ID
			if hasTask {
				title = t.Title
				taskID = t.ID
			}
			checkout := s.WorktreePath
			if checkout == "" {
				checkout = r.CheckoutRoot
			}
			working = append(working, map[string]any{
				"agentId":  s.ID,
				"client":   s.Client,
				"taskId":   taskID,
				"title":    title,
				"checkout": checkout,
				"scopes":   locksBySess[s.ID],
			})
		}
		for _, integ := range r.Integrations {
			if integ.Status == "failed" {
				attention = append(attention, map[string]any{
					"message":  fmt.Sprintf("Integration did not pass: %s", integ.SourceBranch),
					"nextStep": integ.Diagnostics,
				})
			}
		}
		for _, m := range r.Mutexes {
			detail := "Held"
			if m.MaxHoldExceeded {
				detail = fmt.Sprintf("Held (max-hold %ds exceeded; expiring)", m.MaxHoldSeconds)
			}
			using = append(using, map[string]any{"agentId": m.OwnerSessionID, "resource": "mutex:" + m.Name, "detail": detail})
		}
		for _, p := range r.Ports {
			using = append(using, map[string]any{"agentId": p.OwnerSessionID, "resource": fmt.Sprintf("port:%d", p.Port), "detail": p.ServiceName})
		}
		activity := "unregistered"
		if len(r.Sessions) > 0 {
			activity = "active"
		}
		worktrees = append(worktrees, map[string]any{
			"path":             r.CheckoutRoot,
			"label":            r.CheckoutRoot,
			"activity":         activity,
			"agentIds":         agentIDs,
			"detail":           fmt.Sprintf("%d active session(s)", len(r.Sessions)),
			"dirtyFiles":       len(r.Locks),
			"sharedDirtyPaths": 0,
		})
	}

	printJSON(map[string]any{
		"complete":          true,
		"ownershipComplete": true,
		"errors":            []any{},
		"repos":             repos,
		"worktrees":         worktrees,
		"collisions":        []any{},
		"recentEdits":       []any{},
		"linkedContracts":   []any{},
		"contractWarnings":  []string{},
		"coordination": map[string]any{
			"available":   true,
			"sessions":    len(sessionKeys),
			"sessionKeys": sessionKeys,
			"working":     working,
			"queued":      queued,
			"waiting":     []any{},
			"using":       using,
			"attention":   attention,
		},
	})
	return 0
}

func cmdMutex(args []string) int {
	flagPart, cmdPart := splitAtDoubleDash(args)
	fs := flag.NewFlagSet("mutex", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path")
	session := fs.String("session", "", "Session ID")
	ttlSec := fs.Int("ttl", 60, "Lease TTL in seconds (auto-renewed)")
	waitSec := fs.Int("wait", 600, "Max wait time in seconds")
	maxHoldSec := fs.Int("max-hold", 0, "Max hold time in seconds before stopping lease renewal (0 = unlimited)")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, flagPart); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "Expected: kith mutex <name> -- <command...>")
		return 2
	}
	name := fs.Arg(0)
	if len(cmdPart) == 0 && fs.NArg() > 1 {
		cmdPart = fs.Args()[1:]
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	return krun.RunMutex(krun.MutexOptions{
		RepoDir:     target,
		SessionID:   *session,
		MutexName:   name,
		Command:     cmdPart,
		LeaseTTL:    time.Duration(*ttlSec) * time.Second,
		WaitTimeout: time.Duration(*waitSec) * time.Second,
		MaxHold:     time.Duration(*maxHoldSec) * time.Second,
		SocketPath:  *sock,
	})
}

func cmdRun(args []string) int {
	flagPart, cmdPart := splitAtDoubleDash(args)
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path")
	title := fs.String("title", "", "Task title")
	wt := fs.Bool("worktree", false, "Isolate in a Kith-managed Git worktree")
	sock := fs.String("socket", "", "Daemon socket path")
	if err := parseFlags(fs, flagPart); err != nil {
		return 2
	}
	if len(cmdPart) == 0 {
		cmdPart = fs.Args()
	}
	target := *repoDir
	if target == "" {
		target, _ = os.Getwd()
	}
	return krun.RunWrapped(krun.WrapOptions{
		RepoDir:         target,
		Title:           *title,
		IsolateWorktree: *wt,
		Command:         cmdPart,
		SocketPath:      *sock,
	})
}

func splitAtDoubleDash(args []string) (before, after []string) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}
