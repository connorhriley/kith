package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/connorhriley/kith/internal/fleet"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "--kith-manifest" {
		m := moduleapi.Manifest{
			Name:        "fleet",
			Version:     version.Version,
			Protocol:    moduleapi.ProtocolVersion,
			Description: "See every coding agent in one place, answer it, and run tasks in their own worktrees",
			Aliases:     []string{"dispatch"},
			Daemon:      true,
		}
		enc := json.NewEncoder(os.Stdout)
		_ = enc.Encode(m)
		return 0
	}
	if len(args) == 0 {
		// The live view on a terminal, a plain list when piped.
		if isTerminal(os.Stdin) && isTerminal(os.Stdout) {
			return runFleetTUI("")
		}
		return cmdLS(nil)
	}
	switch args[0] {
	case "-h", "--help", "help":
		printFleetHelp()
		return 0
	case "-v", "--version", "version":
		fmt.Println(version.Version)
		return 0
	case "tui", "ui", "top":
		focus := ""
		if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			focus = args[1]
		}
		return runFleetTUI(focus)
	case "daemon":
		return cmdFleetDaemon(args[1:])
	case "ls", "list", "status":
		return cmdLS(args[1:])
	case "dispatch", "new", "run":
		return cmdDispatch(args[1:])
	case "land", "merge":
		return cmdLand(args[1:])
	case "pr":
		return cmdRunAction(args[1:], "pr", "run.pr")
	case "update":
		return cmdRunAction(args[1:], "update", "run.update")
	case "retry":
		return cmdRunAction(args[1:], "retry", "run.retry")
	case "jump", "focus":
		return cmdJump(args[1:])
	case "logs", "log":
		return cmdLogs(args[1:])
	case "diff":
		return cmdDiff(args[1:])
	case "cancel", "stop":
		return cmdCancelOrDiscard(args[1:], false)
	case "discard", "rm":
		return cmdCancelOrDiscard(args[1:], true)
	default:
		if fi, err := os.Stat(args[0]); err == nil && fi.IsDir() {
			if isTerminal(os.Stdin) && isTerminal(os.Stdout) {
				return runFleetTUI(args[0])
			}
			return cmdLS(args)
		}
		fmt.Fprintf(os.Stderr, "Unknown kith fleet command: %s\nRun `kith fleet help` for usage.\n", args[0])
		return 1
	}
}

func cmdFleetDaemon(args []string) int {
	fs := flag.NewFlagSet("fleet daemon", flag.ContinueOnError)
	coreSock := fs.String("socket", "", "Core kithd Unix socket path")
	fleetSock := fs.String("fleet-socket", "", "Fleet sidecar Unix socket path")
	dbPath := fs.String("db", "", "Fleet SQLite database path")
	maxConc := fs.Int("max-concurrent", 0, "Max concurrent dispatched runs (default 2)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	svc, err := fleet.StartService(ctx, fleet.Options{
		CoreSocket:    *coreSock,
		FleetSocket:   *fleetSock,
		DBPath:        *dbPath,
		MaxConcurrent: *maxConc,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith-fleet daemon: %v\n", err)
		return 1
	}
	svc.Wait()
	return 0
}

func fetchSnapshot(focusDir string) (fleet.Snapshot, []fleet.RunnerInfo, error) {
	c := fleet.NewClient("")
	resp, err := c.Call("snapshot", map[string]any{"focusDir": focusDir})
	if err != nil {
		return fleet.Snapshot{}, nil, err
	}
	if !resp.OK {
		return fleet.Snapshot{}, nil, fmt.Errorf("%s", resp.Error)
	}
	raw, _ := json.Marshal(resp.Data)
	var envelope struct {
		Snapshot fleet.Snapshot     `json:"snapshot"`
		Runners  []fleet.RunnerInfo `json:"runners"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fleet.Snapshot{}, nil, err
	}
	return envelope.Snapshot, envelope.Runners, nil
}

func cmdLS(args []string) int {
	fs := flag.NewFlagSet("fleet ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	focus := ""
	if fs.NArg() > 0 {
		focus = fs.Arg(0)
	}
	snap, runners, err := fetchSnapshot(focus)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith fleet ls: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"snapshot": snap, "runners": runners})
		return 0
	}
	fmt.Println(snap.Headline)
	if len(snap.Attention) == 0 {
		fmt.Println("\nStart an agent in any terminal or editor, or run: kith dispatch \"<prompt>\"")
		return 0
	}
	repo := "\x00"
	for _, it := range groupByRepo(snap.Attention) {
		if it.RepoRoot != repo {
			repo = it.RepoRoot
			name := it.RepoName
			if name == "" {
				name = "Elsewhere"
			}
			fmt.Printf("\n%s\n", clean(name))
		}
		fmt.Printf("  %-15s  %-11s  %s  (%s)\n", it.Label(), fleet.ClientName(it.Client), fit(it.Title, 60), it.ID)
		if it.Subtitle != "" {
			fmt.Printf("  %-15s  %-11s  %s\n", "", "", fit(it.Subtitle, 78))
		}
		if it.Landing != nil && !it.Landing.Clean {
			fmt.Printf("  %-15s  %-11s  ! %s\n", "", "", it.Landing.Summary)
		}
	}
	return 0
}

func cmdDispatch(args []string) int {
	fs := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	repoDir := fs.String("repo", "", "Repository path (defaults to cwd)")
	title := fs.String("title", "", "Short task title")
	runner := fs.String("runner", "", "Runner: claude, codex, gemini, or cmd")
	customCmd := fs.String("cmd", "", "Custom shell command to run inside the isolated worktree")
	scopeRaw := fs.String("scope", "", "Comma-separated scope globs (e.g. src/auth/**,src/api.ts)")
	verifyCmd := fs.String("verify", "", "Command that must pass before the task can land")
	strategy := fs.String("strategy", "squash", "Landing strategy: squash, merge, or rebase")
	autoMerge := fs.Bool("auto-merge", false, "Land as soon as verification passes (by default it waits for you)")
	parallel := fs.Bool("parallel", false, "Allow unscoped run to execute in parallel with other runs")
	yolo := fs.Bool("yolo", false, "Allow runner to skip interactive permission prompts inside the isolated worktree")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "help" || (prompt == "" && *customCmd == "") {
		printFleetHelp()
		return 0
	}
	targetRepo := *repoDir
	if targetRepo == "" {
		targetRepo, _ = os.Getwd()
	}
	var scopes []string
	if strings.TrimSpace(*scopeRaw) != "" {
		for s := range strings.SplitSeq(*scopeRaw, ",") {
			if t := strings.TrimSpace(s); t != "" {
				scopes = append(scopes, t)
			}
		}
	}
	landing := "hold"
	if *autoMerge {
		landing = "auto_merge"
	}
	c := fleet.NewClient("")
	resp, err := c.Call("dispatch", map[string]any{
		"repoDir":     targetRepo,
		"title":       *title,
		"prompt":      prompt,
		"runner":      *runner,
		"customCmd":   *customCmd,
		"scopeGlobs":  scopes,
		"verifyCmd":   *verifyCmd,
		"landingMode": landing,
		"strategy":    *strategy,
		"parallel":    *parallel,
		"yolo":        *yolo,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith dispatch: %v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "kith dispatch: %s\n", resp.Error)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp.Data)
		return 0
	}
	runMap, _ := resp.Data["run"].(map[string]any)
	taskTitle, _ := runMap["title"].(string)
	who, _ := runMap["runner"].(string)
	then := "It waits for you to review before it lands."
	if landing == "auto_merge" {
		then = "It lands by itself once the check passes."
	}
	fmt.Printf("Handed “%s” to %s in %s. %s\n", clean(taskTitle), fleet.ClientName(who), filepath.Base(targetRepo), then)
	if left, _ := resp.Data["leftOut"].(string); left != "" {
		fmt.Println("  " + left)
	}
	fmt.Printf("  Watch it:  kith fleet\n  Its log:   kith fleet logs %s -f\n", runMap["id"])
	return 0
}

func cmdLand(args []string) int {
	fs := flag.NewFlagSet("fleet land", flag.ContinueOnError)
	strategy := fs.String("strategy", "", "Override strategy: squash, merge, or rebase")
	target := fs.String("into", "", "Target branch (defaults to repo HEAD)")
	msg := fs.String("m", "", "Optional commit message")
	keepWT := fs.Bool("keep-worktree", false, "Keep the worktree after landing")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "Usage: kith fleet land <run-id> [--strategy squash|merge|rebase] [--into branch]")
		return 2
	}
	runID := strings.TrimPrefix(fs.Arg(0), "run:")
	cleanup := !*keepWT
	c := fleet.NewClient("")
	resp, err := c.CallTimeout("run.land", map[string]any{
		"runId":         runID,
		"targetBranch":  *target,
		"strategy":      *strategy,
		"commitMessage": *msg,
		"cleanup":       cleanup,
	}, 5*time.Minute)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith fleet land: %v\n", err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "kith fleet land: %s\n", resp.Error)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp.Data)
		return 0
	}
	commit, _ := resp.Data["commit"].(string)
	if len(commit) > 7 {
		commit = commit[:7]
	}
	fmt.Printf("Landed %s into %v (%s).\n", runID, resp.Data["targetBranch"], commit)
	return 0
}

func cmdJump(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: kith fleet jump <id|session|pid>")
		return 2
	}
	query := strings.TrimSpace(args[0])
	snap, _, err := fetchSnapshot("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith fleet jump: %v\n", err)
		return 1
	}
	for _, it := range snap.Attention {
		if it.ID == query || it.SessionID == query || it.RunID == query || fmt.Sprintf("%d", it.PID) == query || strings.Contains(strings.ToLower(it.Title), strings.ToLower(query)) {
			msg, err := fleet.Open(it)
			if err != nil {
				fmt.Fprintf(os.Stderr, "kith fleet jump: %v\n", err)
				return 1
			}
			fmt.Println(msg)
			return 0
		}
	}
	fmt.Fprintf(os.Stderr, "kith fleet jump: no matching agent %q\n", query)
	return 1
}

func cmdLogs(args []string) int {
	fs := flag.NewFlagSet("fleet logs", flag.ContinueOnError)
	follow := fs.Bool("f", false, "Follow log output")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "Usage: kith fleet logs <run-id> [-f]")
		return 2
	}
	runID := strings.TrimPrefix(fs.Arg(0), "run:")
	c := fleet.NewClient("")
	resp, err := c.Call("log.tail", map[string]any{"runId": runID})
	if err != nil || !resp.OK {
		fmt.Fprintf(os.Stderr, "kith fleet logs: %s\n", callError(err, resp))
		return 1
	}
	if logText, _ := resp.Data["log"].(string); logText != "" {
		fmt.Println(logText)
	}
	if !*follow {
		return 0
	}
	logPath := filepath.Join(version.FleetLogsDir(), runID+".log")
	f, err := os.Open(logPath)
	if err != nil {
		return 0
	}
	defer f.Close()
	_, _ = f.Seek(0, 2)
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadString('\n')
		if err == nil {
			if formatted := fleet.FormatReadableLog(line, 0); formatted != "" {
				fmt.Println(formatted)
			}
			continue
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func cmdDiff(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: kith fleet diff <id>")
		return 2
	}
	query := strings.TrimSpace(args[0])
	snap, _, err := fetchSnapshot("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "kith fleet diff: %v\n", err)
		return 1
	}
	for _, it := range snap.Attention {
		if it.ID == query || it.RunID == query || it.SessionID == query {
			var paths []string
			if it.RunID == "" {
				// A session shares its checkout with others, so show only the files it touched.
				for _, f := range it.RecentFiles {
					if filepath.IsLocal(f) {
						paths = append(paths, f)
					}
				}
				if len(paths) == 0 {
					fmt.Println("It hasn't changed any files that Kith knows of.")
					return 0
				}
			}
			diff, stat := fleet.ReadGitDiffPreview(it.CheckoutPath, "", paths...)
			if stat != "" {
				fmt.Println(stat)
				fmt.Println()
			}
			fmt.Print(diff)
			return 0
		}
	}
	fmt.Fprintf(os.Stderr, "kith fleet diff: no matching item %q\n", query)
	return 1
}

// cmdRunAction runs `kith fleet pr <id>`, `kith fleet update <id>` or `kith fleet retry <id>`.
func cmdRunAction(args []string, name, action string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(os.Stderr, "Usage: kith fleet %s <run-id>\n", name)
		return 2
	}
	resp, err := fleet.NewClient("").CallTimeout(action, map[string]any{"runId": strings.TrimPrefix(args[0], "run:")}, 4*time.Minute)
	if msg := failure(resp, err); msg != "" {
		fmt.Fprintf(os.Stderr, "kith fleet %s: %s\n", name, msg)
		return 1
	}
	if url, _ := resp.Data["url"].(string); url != "" {
		fmt.Println(url)
	} else if name == "retry" {
		fmt.Println("Trying again. Watch it with: kith fleet")
	} else {
		fmt.Println("Its agent is sorting out the conflict. Watch it with: kith fleet")
	}
	return 0
}

// callError is why a call to Fleet failed, whether it never got through or was refused.
func callError(err error, resp moduleapi.ActionResponse) string {
	if err != nil {
		return err.Error()
	}
	return resp.Error
}

func cmdCancelOrDiscard(args []string, discard bool) int {
	if len(args) == 0 {
		name := "cancel"
		if discard {
			name = "discard"
		}
		fmt.Fprintf(os.Stderr, "Usage: kith fleet %s <run-id>\n", name)
		return 2
	}
	runID := strings.TrimPrefix(strings.TrimSpace(args[0]), "run:")
	action := "run.cancel"
	if discard {
		action = "run.discard"
	}
	c := fleet.NewClient("")
	resp, err := c.Call(action, map[string]any{"runId": runID})
	if err != nil || !resp.OK {
		fmt.Fprintf(os.Stderr, "kith fleet %s: %s\n", strings.TrimPrefix(action, "run."), callError(err, resp))
		return 1
	}
	fmt.Println(resp.Message)
	return 0
}

func parseInterspersed(fs *flag.FlagSet, args []string) error {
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

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func printFleetHelp() {
	fmt.Printf(`Kith Fleet %s: every coding agent in one place

Usage:
  kith fleet [dir]                         Open the live view
  kith fleet ls [--json]                   List agents by repository
  kith dispatch "<prompt>" [flags]         Hand a task to an agent in its own worktree
    --repo <dir>                           Repository (default: this one)
    --runner <claude|codex|gemini|cmd>     Who does it (default: last used here, then first installed)
    --cmd "<shell>"                        Run a shell command instead of an agent
    --scope "src/auth/**,src/api.ts"       Keep it to these files. Tasks that don't overlap run side by side
    --verify "<cmd>"                       Check its work with this before you see it
    --strategy <squash|merge|rebase>       How it lands (default: squash)
    --auto-merge                           Land by itself once the check passes
    --yolo                                 Let it do anything without asking
  kith fleet land <run-id>                 Check it, land it on your branch and clean up
  kith fleet update <run-id>               Merge the latest in and have its agent settle the conflicts
  kith fleet retry <run-id>                Start a task that failed again, in the same worktree
  kith fleet pr <run-id>                   Push it and open a pull request (needs the GitHub CLI)
  kith fleet jump <id|pid>                 Go to its terminal tab, editor or app
  kith fleet diff <id>                     See what it changed
  kith fleet logs <run-id> [-f]            Read its log
  kith fleet cancel|discard <run-id>       Stop it, or throw it away
  kith fleet daemon                        Run Fleet in the background (kith install does this)
`, version.Version)
}
