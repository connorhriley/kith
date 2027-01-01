package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/fleet"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/proc"
)

// Only the terminal's own colors are used, so the view follows its theme. As in the app, yellow means an
// agent is waiting on you and green means work is ready to land.
const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiRed    = "\033[31m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiCyan   = "\033[36m"
	ansiAltOn  = "\033[?1049h\033[?2004h\033[?25l\033[?1000h\033[?1006h"
	ansiAltOff = "\033[?2004l\033[?1006l\033[?1000l\033[?25h\033[?1049l"
	ansiHome   = "\033[H"
	ansiClrEOL = "\033[K"
	ansiClrBot = "\033[J"
)

// fleetView is everything on screen. frame draws it; runFleetTUI feeds it keys and data.
type fleetView struct {
	offline  bool // the last refresh could not reach Fleet
	snap     fleet.Snapshot
	selected int
	loaded   string // ID of the agent the diff and log belong to
	diff     string
	log      string
	scroll   int
	zoomed   bool
	help     bool
	form     taskForm
	runners  []fleet.RunnerInfo
	started  string          // the run to select once it shows up
	pages    map[string]page // what was last loaded for each agent, so going back to one is instant

	banner   string
	tone     string
	bannerAt time.Time
	about    string // the agent and status a warning was about. It goes away when that changes.
	armed    string // the key and run that a second press confirms. It never outlives its message.

	rows  []int // the agent on each line of the list, or -1
	listW int

	typing  bool
	replyTo string
	draft   []rune

	picks    map[string]string // answers chosen so far, by question
	picksFor string            // ID of the prompt they belong to
	history  []proc.HistoryEntry
}

// page is what the detail side shows for one agent.
type page struct {
	diff, log string
	history   []proc.HistoryEntry
}

// messageFor is how long a message stays if no key is pressed.
const messageFor = 10 * time.Second

func (v *fleetView) say(tone, msg string) {
	v.tone, v.banner, v.bannerAt, v.about = tone, msg, time.Now(), ""
	if tone == ansiYellow {
		v.about = statusKey(v.item())
	}
}

// confirm asks for the same key again. Only a second press while the message shows goes ahead.
func (v *fleetView) confirm(key, runID, msg string) {
	v.say(ansiYellow, msg)
	v.armed = key + runID
}

func (v *fleetView) hush() { v.banner, v.about, v.armed = "", "", "" }

func statusKey(it *fleet.Item) string {
	if it == nil {
		return ""
	}
	return it.ID + " " + it.RunStatus + " " + it.State
}

func (v *fleetView) item() *fleet.Item {
	if v.selected < 0 || v.selected >= len(v.snap.Attention) {
		return nil
	}
	return &v.snap.Attention[v.selected]
}

// show replaces the snapshot and keeps the same agent selected.
func (v *fleetView) show(snap fleet.Snapshot) {
	id := ""
	if it := v.item(); it != nil {
		id = it.ID
	}
	snap.Attention = groupByRepo(snap.Attention)
	v.snap = snap
	at := slices.IndexFunc(snap.Attention, func(it fleet.Item) bool { return it.ID == id })
	if at < 0 {
		at = max(0, min(v.selected, len(snap.Attention)-1))
	}
	if v.started != "" {
		if i := slices.IndexFunc(snap.Attention, func(it fleet.Item) bool { return it.RunID == v.started }); i >= 0 {
			at, v.started = i, ""
		}
	}
	v.selected = at
	if v.banner != "" && (time.Since(v.bannerAt) > messageFor || v.about != "" && v.about != statusKey(v.item())) {
		v.hush()
	}
	for id := range v.pages {
		if !slices.ContainsFunc(snap.Attention, func(it fleet.Item) bool { return it.ID == id }) {
			delete(v.pages, id)
		}
	}
}

// groupByRepo puts agents of one repository together. The repository with the most urgent agent comes first.
func groupByRepo(items []fleet.Item) []fleet.Item {
	var order []string
	groups := map[string][]fleet.Item{}
	for _, it := range items {
		if _, seen := groups[it.RepoRoot]; !seen {
			order = append(order, it.RepoRoot)
		}
		groups[it.RepoRoot] = append(groups[it.RepoRoot], it)
	}
	out := make([]fleet.Item, 0, len(items))
	for _, root := range order {
		out = append(out, groups[root]...)
	}
	return out
}

// turn shows what is already known about the selected agent. load then brings it up to date.
func (v *fleetView) turn() {
	it := v.item()
	if it == nil {
		v.loaded, v.diff, v.log, v.history = "", "", "", nil
		return
	}
	if it.ID != v.loaded {
		v.loaded, v.scroll = it.ID, 0
	}
	p := v.pages[it.ID]
	v.diff, v.log, v.history = p.diff, p.log, p.history
}

func (v *fleetView) load() {
	it := v.item()
	if it == nil {
		v.turn()
		return
	}
	var p page
	c := fleet.NewClient("")
	ask := map[string]any{"sessionKey": it.SessionKey, "cwd": it.Host.CWD}
	if it.RunID != "" {
		ask = map[string]any{"runId": it.RunID}
	}
	if it.RunID != "" || it.SessionKey != "" {
		if resp, err := c.Call("history", ask); err == nil && resp.OK {
			raw, _ := json.Marshal(resp.Data["history"])
			_ = json.Unmarshal(raw, &p.history)
		}
	}
	if it.CheckoutPath != "" {
		ask := map[string]any{"checkoutPath": it.CheckoutPath, "baseBranch": ""}
		if it.RunID == "" {
			// A session shares its checkout with others, so show only the files it touched.
			ask["paths"] = append([]string{}, it.RecentFiles...)
		}
		if resp, err := c.Call("diff", ask); err == nil && resp.OK {
			p.diff, _ = resp.Data["diff"].(string)
		}
	}
	if it.RunID != "" && len(p.history) == 0 {
		if resp, err := c.Call("log.tail", map[string]any{"runId": it.RunID, "logPath": it.LogPath}); err == nil && resp.OK {
			p.log, _ = resp.Data["log"].(string)
		}
	}
	if v.pages == nil {
		v.pages = map[string]page{}
	}
	v.pages[it.ID] = p
	v.turn()
}

// input is one key, turn of the wheel or click.
type input struct {
	key   byte
	seq   string // the name of a key that isn't a character
	wheel int
	click bool
	x, y  int // from 1, as the terminal counts
}

// nextInput takes one input off what was read. Text that was pasted by accident counts as its first key only,
// so it can't run a string of commands.
func nextInput(in []byte) (input, []byte) {
	if len(in) < 2 || in[0] != 27 || (in[1] != '[' && in[1] != 'O') {
		return input{key: in[0]}, nil
	}
	end := 2
	for end < len(in) && (in[end] < 0x40 || in[end] > 0x7E) {
		end++
	}
	if end == len(in) {
		return input{}, nil
	}
	args, rest := string(in[2:end]), in[end+1:]
	switch final := in[end]; {
	case strings.HasPrefix(args, "<"):
		var button, x, y int
		if n, _ := fmt.Sscanf(args, "<%d;%d;%d", &button, &x, &y); n != 3 || final != 'M' {
			return input{}, rest
		}
		switch button {
		case 0:
			return input{click: true, x: x, y: y}, rest
		case 64:
			return input{wheel: -3}, rest
		case 65:
			return input{wheel: 3}, rest
		}
	case final == 'A':
		return input{key: 'k', seq: "up"}, rest
	case final == 'B':
		return input{key: 'j', seq: "down"}, rest
	case final == 'C':
		return input{seq: "right"}, rest
	case final == 'D':
		return input{seq: "left"}, rest
	case final == 'Z':
		return input{seq: "backtab"}, rest
	case final == 'H' || final == '~' && (args == "1" || args == "7"):
		return input{seq: "home"}, rest
	case final == 'F' || final == '~' && (args == "4" || args == "8"):
		return input{seq: "end"}, rest
	case final == '~' && args == "3":
		return input{seq: "delete"}, rest
	case final == '~' && args == "5":
		return input{key: 'K'}, rest
	case final == '~' && args == "6":
		return input{key: 'J'}, rest
	}
	return input{}, rest
}

func runFleetTUI(focusDir string) int {
	fd := int(os.Stdin.Fd())
	origTermios, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return cmdLS(nil)
	}
	enterRaw := func() {
		raw := *origTermios
		raw.Lflag &^= unix.ECHO | unix.ICANON | unix.ISIG | unix.IEXTEN
		raw.Iflag &^= unix.IXON | unix.ICRNL
		raw.Cc[unix.VMIN] = 0
		raw.Cc[unix.VTIME] = 1 // 100ms poll tick
		_ = unix.IoctlSetTermios(fd, ioctlWriteTermios, &raw)
	}
	restoreTerm := func() { _ = unix.IoctlSetTermios(fd, ioctlWriteTermios, origTermios) }

	enterRaw()
	fmt.Print(ansiAltOn + "\033[2J" + ansiHome)
	defer func() {
		fmt.Print(ansiAltOff)
		restoreTerm()
	}()

	v := &fleetView{}
	stale := false // the selection moved and its details haven't been fetched yet
	var lastRefresh time.Time
	refresh := func() {
		lastRefresh = time.Now()
		snap, runners, err := fetchSnapshot(focusDir)
		if err != nil {
			v.offline = true
			return
		}
		v.offline, v.runners = false, runners
		v.show(snap)
		if v.form.open { // Its details are out of sight, and fetching them would hold up your typing.
			stale = true
			return
		}
		v.load()
		stale = false
	}
	render := func() {
		width, height := termSize(int(os.Stdout.Fd()))
		fmt.Print(v.frame(width, height))
	}
	move := func(to int) {
		if to >= 0 && to < len(v.snap.Attention) && to != v.selected {
			v.selected = to
			v.turn()
			stale = true
		}
	}
	// clash deals with the selected agent's conflict, one way or the other.
	clash := func(it *fleet.Item) {
		switch {
		case it.Landing == nil || it.Landing.Fix == "":
			v.say(ansiDim, "There's no conflict for "+fleet.ClientName(it.Client)+" to sort out.")
		case it.Landing.Fix == "tell":
			v.startReply()
			if v.typing && len(v.draft) == 0 {
				v.draft = []rune(it.Landing.Tell)
			}
		default:
			resp, err := fleet.NewClient("").CallTimeout("run.update", map[string]any{"runId": it.RunID}, 4*time.Minute)
			if msg := failure(resp, err); msg != "" {
				v.say(ansiRed, msg)
				return
			}
			v.say(ansiGreen, fleet.ClientName(it.Client)+" is sorting out the conflict")
			refresh()
		}
	}

	refresh()
	render()
	buf := make([]byte, 4096)
	for {
		if time.Since(lastRefresh) >= 2*time.Second {
			refresh()
			render()
		}
		n, _ := os.Stdin.Read(buf)
		if n == 0 {
			if v.form.open && v.form.stale {
				v.form.load()
				render()
			}
			if stale && !v.form.open { // The arrows have stopped, so now it's worth fetching.
				v.load()
				stale = false
				render()
			}
			continue
		}
		if _, pasted, ok := bytes.Cut(buf[:n], []byte("\033[200~")); ok {
			text := slices.Clone(pasted) // It can take several reads to arrive.
			for quiet := 0; !bytes.Contains(text, []byte("\033[201~")) && quiet < 5; {
				more, _ := os.Stdin.Read(buf)
				if more == 0 {
					quiet++
				}
				text = append(text, buf[:more]...)
			}
			text, _, _ = bytes.Cut(text, []byte("\033[201~"))
			v.paste(string(text))
			render()
			continue
		}
		if v.form.open && !v.offline {
			v.hush()
			if v.form.keys(buf[:n]) {
				v.start(render)
				refresh()
			}
			render()
			continue
		}
		if v.typing {
			if v.edit(buf[:n]) {
				v.send()
				refresh()
			}
			render()
			continue
		}

		in, rest := nextInput(buf[:n])
		for more := rest; in.key == 'j' || in.key == 'k' || in.key == 0; { // Held arrows and the wheel arrive in bunches.
			switch {
			case in.wheel != 0:
				v.scroll = max(0, v.scroll+in.wheel)
			case in.click:
				if row := in.y - 3; in.x <= v.listW && row >= 0 && row < len(v.rows) && v.rows[row] >= 0 {
					v.hush()
					move(v.rows[row])
				}
			case in.key != 0:
				v.hush()
				step := 1
				if in.key == 'k' {
					step = -1
				}
				if v.zoomed || v.help {
					v.scroll = max(0, v.scroll+3*step)
				} else {
					move(v.selected + step)
				}
			}
			if in = (input{}); len(more) == 0 {
				break
			}
			in, more = nextInput(more)
		}
		key := in.key
		if key == 0 {
			render()
			continue
		}
		armed := v.armed
		v.hush()
		if v.help {
			v.help, v.scroll = false, 0
			if key == '?' || key == 27 || key == 'q' {
				render()
				continue
			}
		}
		it := v.item()

		if it != nil && it.Ask != nil && v.answerKey(it, key) {
			refresh()
			render()
			continue
		}
		switch key {
		case 'q', 3:
			return 0
		case 27:
			v.zoomed = false
		case 'f':
			v.zoomed = !v.zoomed
		case '?':
			v.help, v.scroll = true, 0
		case 'J', ' ':
			v.scroll += 12
		case 'K':
			v.scroll = max(0, v.scroll-12)
		case '\t':
			move(nextWaiting(v.snap.Attention, v.selected))
		case 13, 10:
			if it != nil {
				if msg, err := fleet.Open(*it); err != nil {
					v.say(ansiYellow, err.Error())
				} else {
					v.say(ansiDim, msg)
				}
			}
		case 'r':
			v.startReply()
		case 'l':
			if it == nil {
				break
			}
			if why := cantLand(it); why != "" {
				v.say(ansiYellow, why)
				break
			}
			v.say(ansiDim, "One last check, then it lands…")
			render()
			resp, err := fleet.NewClient("").CallTimeout("run.land", map[string]any{
				"runId": it.RunID, "strategy": "squash", "cleanup": true,
			}, 5*time.Minute)
			if msg := failure(resp, err); msg != "" {
				v.say(ansiRed, "Couldn't land it: "+msg)
			} else {
				v.say(ansiGreen, "Landed “"+it.Title+"”")
				refresh()
			}
		case 'u':
			if it != nil {
				clash(it)
			}
		case 'p':
			if it == nil || it.RunID == "" {
				break
			}
			if it.PR != nil && !it.PR.Behind {
				v.say(ansiDim, it.PR.URL)
				break
			} else if it.PR == nil && !it.CanOpenPR {
				v.say(ansiYellow, "A pull request needs a finished task, a remote and the GitHub CLI.")
				break
			} else if it.PR == nil && armed != "p"+it.RunID {
				v.confirm("p", it.RunID, "Press p again to push "+it.Branch+" and put your task in a pull request.")
				break
			}
			doing, done := "Opening a pull request…", "Your pull request is open"
			if it.PR != nil {
				doing, done = "Pushing the latest changes…", "Your pull request is up to date"
			}
			v.say(ansiDim, doing)
			render()
			resp, err := fleet.NewClient("").CallTimeout("run.pr", map[string]any{"runId": it.RunID}, 4*time.Minute)
			if msg := failure(resp, err); msg != "" {
				v.say(ansiRed, msg)
			} else {
				if url, _ := resp.Data["url"].(string); url != "" {
					done += ": " + url
				}
				v.say(ansiGreen, done)
				refresh()
			}
		case 't':
			if it == nil || !it.CanRetry {
				break
			}
			if resp, err := fleet.NewClient("").Call("run.retry", map[string]any{"runId": it.RunID}); failure(resp, err) != "" {
				v.say(ansiRed, "Not started: "+failure(resp, err))
			} else {
				v.say(ansiDim, "Trying again")
				refresh()
			}
		case 'x':
			if it == nil {
				break
			}
			action, params, done := "session.clear", map[string]any{"repoDir": it.RepoRoot, "target": it.SessionID}, "Those files are free again"
			if isActive(it) {
				action, params, done = "run.cancel", map[string]any{"runId": it.RunID}, "Stopped “"+it.Title+"”"
			} else if it.RunID != "" {
				if armed != "x"+it.RunID {
					v.confirm("x", it.RunID, "Press x again to throw away this task and everything it changed. Any other key keeps it.")
					break
				}
				action, params, done = "run.discard", map[string]any{"runId": it.RunID}, "Threw away “"+it.Title+"”"
			} else if it.SessionID == "" || len(it.LockedFiles) == 0 {
				v.say(ansiYellow, "It isn't holding any files.")
				break
			}
			resp, err := fleet.NewClient("").Call(action, params)
			if msg := failure(resp, err); msg != "" {
				v.say(ansiRed, msg)
			} else {
				v.say(ansiDim, done)
				refresh()
			}
		case 'n':
			if v.offline {
				break
			}
			selected := ""
			if it != nil {
				selected = it.RepoRoot
			}
			v.form.show(focusDir, selected, v.snap.Repos, v.runners)
		}
		render()
	}
}

func isActive(it *fleet.Item) bool {
	return it.RunStatus == fleet.RunRunning || it.RunStatus == fleet.RunQueued
}

func canLand(it *fleet.Item) bool { return cantLand(it) == "" }

// cantLand says why it can't land now, and what to do about it. It is empty when it can.
func cantLand(it *fleet.Item) string {
	name := fleet.ClientName(it.Client)
	switch {
	case it.RunID == "":
		return "This is a session of your own, not a task you handed off, so there's nothing to land."
	case it.PR != nil:
		return "This one has a pull request, so merge it there."
	case isActive(it):
		return name + " is still on it. You can land it once it's done."
	case it.RunStatus == fleet.RunBlocked:
		return "It hasn't passed its check yet. Press r to ask " + name + " to fix it."
	case it.RunStatus != fleet.RunReadyToMerge && it.RunStatus != fleet.RunNeedsReview:
		return "It didn't finish, so there's nothing to land."
	case it.Subtitle == fleet.NothingChanged:
		return "It didn't change any files, so there's nothing to land."
	case it.Landing != nil && it.Landing.Kind == "moved":
		if it.Landing.Fix == "update" {
			return "It conflicts with " + it.Landing.Target + ". Press u and " + name + " will sort that out first."
		}
		return "It conflicts with " + it.Landing.Target + ", and that has to be sorted out first."
	case it.Landing != nil && it.Landing.Kind == "local":
		return "You have uncommitted changes in the same files. Commit or stash them, then land this."
	}
	return ""
}

func isWaiting(state string) bool {
	return state == moduleapi.StateBlocked || state == moduleapi.StateNeedsInput || state == moduleapi.StateReadyToMerge
}

// nextWaiting is the next agent after from that waits on the user, or from itself.
func nextWaiting(items []fleet.Item, from int) int {
	for step := 1; step <= len(items); step++ {
		if at := (from + step) % len(items); isWaiting(items[at].State) {
			return at
		}
	}
	return from
}

func failure(resp moduleapi.ActionResponse, err error) string {
	switch {
	case err != nil:
		return err.Error()
	case resp.OK:
		return ""
	case resp.Error != "":
		return resp.Error
	}
	return "Kith gave no reason."
}

// start hands off the task on the form.
func (v *fleetView) start(render func()) {
	f := &v.form
	if f.stale || f.signIn() != nil { // They may have signed in since.
		f.load()
	}
	if why := f.notYet(); why != "" {
		v.say(ansiYellow, why)
		return
	}
	v.say(ansiDim, "Starting…")
	render()
	resp, err := fleet.NewClient("").Call("dispatch", f.request())
	if msg := failure(resp, err); msg != "" {
		v.say(ansiRed, "Couldn't start it: "+msg)
		return
	}
	run, _ := resp.Data["run"].(map[string]any)
	v.started, _ = run["id"].(string)
	done := "Handed to " + fleet.ClientName(f.agent) + ". You'll see its work before anything lands."
	if f.plan.Wait != "" {
		done, _ = f.outlook()
	}
	v.form = taskForm{}
	v.zoomed = false
	v.say(ansiGreen, done)
}

// paste goes where you are writing, and nowhere else: pasted text must never act as keys.
func (v *fleetView) paste(text string) {
	switch {
	case v.form.open:
		v.form.paste(text)
	case v.typing:
		box := textBox{text: v.draft, at: len(v.draft)}
		box.insert(text, false)
		v.draft = box.text
	}
}

// Replies

func (v *fleetView) startReply() {
	it := v.item()
	if it == nil {
		return
	}
	if it.ReplyVia == "" {
		v.say(ansiYellow, "It can't take a message right now.")
		return
	}
	if v.replyTo != it.ID {
		v.draft = nil
	}
	if len(v.draft) == 0 && !it.ReplyDelivered {
		v.draft = []rune(it.PendingReply)
	}
	v.replyTo, v.typing = it.ID, true
}

// edit applies typed bytes to the draft and reports whether it should be sent. Only Enter on its own sends,
// so pasting several lines doesn't.
func (v *fleetView) edit(in []byte) bool {
	switch {
	case len(in) == 1 && (in[0] == 13 || in[0] == 10):
		v.typing = false
		return strings.TrimSpace(string(v.draft)) != ""
	case in[0] == 27 && len(in) == 1, in[0] == 3:
		v.typing = false
		return false
	case in[0] == 27:
		return false // arrows and other sequences
	}
	for len(in) > 0 {
		r, size := utf8.DecodeRune(in)
		in = in[size:]
		switch {
		case r == 127 || r == 8:
			if len(v.draft) > 0 {
				v.draft = v.draft[:len(v.draft)-1]
			}
		case r == 21: // Ctrl-U
			v.draft = nil
		case r == 13 || r == 10 || r == '\t':
			v.draft = append(v.draft, ' ')
		case r != utf8.RuneError && r >= 32:
			v.draft = append(v.draft, r)
		}
	}
	return false
}

func (v *fleetView) send() {
	var it *fleet.Item
	for i := range v.snap.Attention {
		if v.snap.Attention[i].ID == v.replyTo {
			it = &v.snap.Attention[i]
		}
	}
	if it == nil {
		v.say(ansiYellow, "That agent has left, so nothing was sent.")
		return
	}
	text := strings.TrimSpace(string(v.draft))
	c := fleet.NewClient("")
	var resp moduleapi.ActionResponse
	var err error
	done := ""
	switch it.ReplyVia {
	case fleet.ReplyAnswer:
		if it.Ask.Kind == "question" {
			v.pick(it, text)
		} else {
			v.answer(it, engine.AskAnswer{Message: text}, "Told it no, and why")
		}
		v.draft = nil
		return
	case fleet.ReplyNextStep, fleet.ReplyWake:
		done = "Sent. It'll read this at its next step"
		if it.ReplyVia == fleet.ReplyWake {
			done = "Sent. It's on it"
		}
		var ignored map[string]any
		err = daemon.NewClient("").Call("session.message", engine.SessionMessage{SessionKey: it.SessionKey, Text: text}, &ignored)
		resp.OK = err == nil
	case fleet.ReplyFollowUp:
		resp, err = c.Call("run.followup", map[string]any{"runId": it.RunID, "text": text})
		done = "Sent. It's picking the work back up"
	case fleet.ReplyPaste:
		if err := copyText(text); err != nil {
			v.say(ansiRed, err.Error())
			return
		}
		v.draft = nil
		if _, err := fleet.Open(*it); err != nil {
			v.say(ansiYellow, "Copied. Paste it into "+fleet.ClientName(it.Client)+" yourself: "+err.Error())
		} else {
			v.say(ansiDim, "Copied. Paste it into "+fleet.ClientName(it.Client))
		}
		return
	default:
		v.say(ansiYellow, "It can't take a message right now. Press r to get your text back.")
		return
	}
	if msg := failure(resp, err); msg != "" {
		v.say(ansiRed, "Not sent: "+msg)
		return
	}
	v.draft = nil
	v.say(ansiDim, done)
}

// answerKey handles the keys that answer a prompt and reports whether key was one of them.
func (v *fleetView) answerKey(it *fleet.Item, key byte) bool {
	switch {
	case it.Ask.Kind == "question":
		q := v.openQuestion(it)
		if q == nil || key < '1' || int(key-'1') >= len(q.Options) {
			return false
		}
		v.pick(it, q.Options[key-'1'].Label)
	case key == 'a':
		v.answer(it, engine.AskAnswer{Allow: true}, "Allowed")
	case key == 'A' && it.Ask.Always != "":
		v.answer(it, engine.AskAnswer{Allow: true, Always: true}, "Allowed, and saved "+it.Ask.Always)
	case key == 'd':
		v.answer(it, engine.AskAnswer{}, "Told it no")
	default:
		return false
	}
	return true
}

// openQuestion is the first question of the prompt without an answer yet.
func (v *fleetView) openQuestion(it *fleet.Item) *fleet.AskQuestion {
	if it.Ask == nil {
		return nil
	}
	if v.picksFor != it.Ask.ID {
		v.picksFor, v.picks = it.Ask.ID, map[string]string{}
	}
	for i := range it.Ask.Questions {
		if v.picks[it.Ask.Questions[i].Question] == "" {
			return &it.Ask.Questions[i]
		}
	}
	return nil
}

// pick answers the open question, and sends once every question has an answer.
func (v *fleetView) pick(it *fleet.Item, answer string) {
	q := v.openQuestion(it)
	if q == nil {
		return
	}
	v.picks[q.Question] = answer
	if v.openQuestion(it) == nil {
		v.answer(it, engine.AskAnswer{Allow: true, Answers: v.picks}, "Answered: "+answer)
		v.picksFor = "" // Start over if it couldn't be sent.
	}
}

func (v *fleetView) answer(it *fleet.Item, ans engine.AskAnswer, done string) {
	ans.ID = it.Ask.ID
	var ignored map[string]any
	if err := daemon.NewClient("").Call("session.answer", ans, &ignored); err != nil {
		v.say(ansiRed, "Not sent: "+err.Error())
		return
	}
	v.say(ansiDim, done)
}

// askLines draws the open prompt with the keys that answer it.
func (v *fleetView) askLines(it *fleet.Item, width int) []string {
	var out []string
	text := func(s, color string) {
		for _, l := range wrap(strings.ReplaceAll(s, "**", ""), min(width, 100)) {
			out = append(out, color+l+ansiReset)
		}
	}
	key := func(k, name string) { out = append(out, ansiBold+k+ansiReset+"  "+fit(name, width-4)) }
	if q := v.openQuestion(it); q != nil {
		text(q.Question, ansiYellow)
		for i, o := range q.Options {
			key(strconv.Itoa(i+1), o.Label)
			if o.Description != "" {
				for _, l := range wrap(o.Description, min(width, 100)-3) {
					out = append(out, "   "+ansiDim+l+ansiReset)
				}
			}
		}
		key("r", "Answer in your own words")
		return out
	}
	text(it.Ask.Title, ansiYellow)
	text(it.Ask.Reason, ansiDim)
	text(it.Ask.Detail, "")
	if it.Ask.Kind == "plan" {
		key("a", "Approve")
		key("r", "Ask for changes")
		return out
	}
	key("a", "Allow once")
	if it.Ask.Always != "" {
		key("A", "Always allow "+it.Ask.Always)
	}
	key("d", "Deny")
	key("r", "Deny and say what to do instead")
	return out
}

func copyText(text string) error {
	for _, tool := range [][]string{{"pbcopy"}, {"wl-copy"}, {"xclip", "-selection", "clipboard"}} {
		if path, err := exec.LookPath(tool[0]); err == nil {
			cmd := exec.Command(path, tool[1:]...)
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
	}
	return fmt.Errorf("no clipboard tool found (pbcopy, wl-copy or xclip)")
}

func replyRoute(it *fleet.Item) string {
	switch it.ReplyVia {
	case fleet.ReplyAnswer:
		if it.Ask.Kind != "question" {
			return "says no, with this note"
		}
		return "answers"
	case fleet.ReplyWake:
		return "starts its next turn"
	case fleet.ReplyNextStep:
		return "arrives at its next step"
	case fleet.ReplyFollowUp:
		return "picks up where it left off"
	}
	return "copies it and takes you to " + fleet.ClientName(it.Client)
}

// Drawing

// splitWidth is how wide a terminal must be to show an agent's details beside the list.
const splitWidth = 96

func (v *fleetView) frame(width, height int) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + ansiReset + ansiClrEOL + "\r\n") }
	b.WriteString(ansiHome)
	headline := v.snap.Headline
	if v.offline {
		headline = ""
	} else if v.form.open {
		headline = "New task"
	}
	line(" " + ansiBold + "Kith" + ansiReset + ansiDim + " Fleet   " + ansiReset + fit(headline, width-16))
	line(ansiDim + strings.Repeat("─", width))

	composer := v.composer(width, max(1, min(8, height-12)))
	body := max(6, height-4-len(composer))
	v.rows, v.listW = nil, 0
	form := v.form.open && !v.offline
	split := width >= splitWidth && !v.zoomed && !v.help && !form && len(v.snap.Attention) > 0
	if v.offline {
		split = false
	}
	switch {
	case form:
		for _, l := range v.form.draw(width, body) {
			line(l)
		}
	case v.help || v.offline || len(v.snap.Attention) == 0:
		text := []string{"", " " + ansiBold + "No agents running", " " + ansiDim + "Agents you start in a terminal or editor show up here.",
			" " + ansiDim + "Press n to hand one a task."}
		if v.help {
			text = v.window(helpLines(width), body)
		} else if v.offline {
			text = []string{"", " " + ansiBold + "Fleet isn't running", " " + ansiDim + "Your agents aren't affected. To start Fleet again, run:", "", "   kith install"}
		}
		for i := range body {
			if i < len(text) {
				line(text[i])
			} else {
				line("")
			}
		}
	case split:
		leftW := max(38, min(54, width*2/5))
		left := v.list(leftW, body)
		right := v.window(v.detail(width-leftW-4), body)
		for i := range body {
			line(pad(left[i], leftW) + ansiDim + " │ " + ansiReset + right[i])
		}
	case v.zoomed:
		for _, l := range v.window(v.detail(width-2), body) {
			line(" " + l)
		}
	default:
		for _, l := range v.list(width-1, body) {
			line(l)
		}
	}

	// A message takes the place of the rule, so the keys under it stay where they are.
	if v.banner != "" {
		line(" " + v.tone + fit(v.banner, width-2))
	} else {
		line(ansiDim + strings.Repeat("─", width))
	}
	for _, l := range composer {
		line(l)
	}
	b.WriteString(v.footer(width) + ansiReset + ansiClrEOL + ansiClrBot)
	return b.String()
}

// window returns exactly height lines from the scroll position, which it keeps inside the content.
func (v *fleetView) window(lines []string, height int) []string {
	v.scroll = max(0, min(v.scroll, len(lines)-height))
	out := make([]string, height)
	copy(out, lines[v.scroll:])
	if below := len(lines) - v.scroll - height; below > 0 {
		out[height-1] = ansiDim + fmt.Sprintf("↓ %d more lines", below+1) + ansiReset
	}
	return out
}

// composer draws the reply being written, wrapped so all of it can be read before it goes.
func (v *fleetView) composer(width, height int) []string {
	if !v.typing {
		return nil
	}
	name := "it"
	for i := range v.snap.Attention {
		if v.snap.Attention[i].ID == v.replyTo {
			name = fleet.ClientName(v.snap.Attention[i].Client)
		}
	}
	lines := wrap(string(v.draft), width-4)
	if n := len(v.draft); n > 0 && v.draft[n-1] == ' ' { // wrap drops the space that was just typed.
		lines[len(lines)-1] += " "
	}
	lines = lines[max(0, len(lines)-height):]
	out := []string{ansiBold + " Reply to " + name}
	for i, l := range lines {
		if i == len(lines)-1 {
			l += "\033[7m \033[27m"
		}
		out = append(out, "  "+l)
	}
	return out
}

// footer lists keys, what the selected agent needs first. On a narrow terminal the ones at the end give way.
func (v *fleetView) footer(width int) string {
	it := v.item()
	var keys [][2]string
	add := func(key, name string) { keys = append(keys, [2]string{key, name}) }
	switch {
	case v.typing:
		route := "send"
		for i := range v.snap.Attention {
			if v.snap.Attention[i].ID == v.replyTo {
				route = "send (" + replyRoute(&v.snap.Attention[i]) + ")"
			}
		}
		return keyLine([][2]string{{"esc", "cancel"}, {"enter", route}}, width)
	case v.form.open && !v.offline:
		add("esc", "back")
		add("enter", "start")
		switch kind, _, _ := strings.Cut(v.form.focus, ":"); kind {
		case "repo":
			if len(v.form.repos) > 1 {
				add("← →", "change")
			}
		case "agent", "place", "check":
			add("space", "choose")
		}
		add("tab", "next")
		if v.form.focus == "prompt" {
			add("ctrl-j", "new line")
		}
		return keyLine(keys, width)
	case v.help:
		return keyLine([][2]string{{"esc", "back"}}, width)
	case it != nil && !v.offline:
		if v.zoomed {
			add("f", "back")
		} else if width < splitWidth {
			add("f", "see details")
		}
		if it.Landing != nil && it.Landing.Fix == "update" {
			add("u", "have "+fleet.ClientName(it.Client)+" fix it")
		}
		if it.CanRetry {
			add("t", "try again")
		}
		if canLand(it) {
			add("l", "land")
		}
		if it.Landing != nil && it.Landing.Fix == "tell" {
			add("u", "tell "+fleet.ClientName(it.Client))
		}
		if it.ReplyVia != "" {
			add("r", "reply")
		}
		if it.CanOpenPR || it.PR != nil {
			add("p", "pull request")
		}
		add("enter", "open")
		switch {
		case isActive(it):
			add("x", "stop")
		case it.RunID != "":
			add("x", "throw away")
		case len(it.LockedFiles) > 0:
			add("x", "free its files")
		}
		if v.zoomed || width >= splitWidth {
			add("space", "scroll")
		}
		if !v.zoomed && width >= splitWidth {
			add("f", "full screen")
		}
	}
	add("n", "new task")
	add("q", "quit")
	return keyLine(append([][2]string{{"?", "all keys"}}, keys...), width)
}

// keyLine draws as many keys as fit. The first always does, and sits at the right-hand end.
func keyLine(keys [][2]string, width int) string {
	draw := func(k [2]string) string {
		return " " + ansiBold + k[0] + ansiReset + " " + ansiDim + k[1] + ansiReset + " "
	}
	last := draw(keys[0])
	out := ""
	for _, k := range keys[1:] {
		next := draw(k)
		if columns(out)+columns(next)+columns(last) >= width {
			break
		}
		out += next
	}
	return spread(out, last, width)
}

func helpLines(width int) []string {
	var out []string
	group := func(name string, keys ...string) {
		out = append(out, "", " "+ansiBold+name+ansiReset)
		for i := 0; i < len(keys); i += 2 {
			out = append(out, pad("   "+keys[i], 16)+ansiDim+fit(keys[i+1], width-17)+ansiReset)
		}
	}
	group("Getting around",
		"↑ ↓", "Choose an agent, or click it",
		"tab", "Go to the next one waiting for you",
		"space", "Scroll its details, or use the wheel",
		"f", "Give its details the full screen",
		"enter", "Open the window it's running in",
		"mouse", "To select text, hold fn in Terminal, option in iTerm2, or shift elsewhere")
	group("Any agent",
		"r", "Reply",
		"1 to 9", "Pick an answer to its question",
		"a  A  d", "Allow once, always allow, or deny",
		"x", "Free the files it has locked")
	group("Tasks you hand off",
		"n", "Hand off a new one",
		"l", "Check it once more, then land it on your branch",
		"u", "Have its agent sort out a conflict",
		"t", "Try again after it failed",
		"p", "Open a pull request (press twice)",
		"x", "Stop it, or throw it away once it's done (press twice)")
	return out
}

func stateColor(state string) string {
	switch state {
	case moduleapi.StateBlocked, moduleapi.StateNeedsInput:
		return ansiYellow
	case moduleapi.StateReadyToMerge:
		return ansiGreen
	}
	return ansiDim
}

// stateLabel is the state to show, which is not "Ready to land" when it can't.
func stateLabel(it *fleet.Item) (string, string) {
	if l := it.Landing; l != nil && it.State == moduleapi.StateReadyToMerge && (l.Kind == "moved" || l.Kind == "local") {
		return "Can't land yet", ansiYellow
	}
	return it.Label(), stateColor(it.State)
}

// stateNote is the state when it matters to the user, and the agent's age otherwise.
func stateNote(it *fleet.Item) (string, string) {
	if isWaiting(it.State) {
		return stateLabel(it)
	}
	return formatRelativeAge(it.UpdatedAt), ansiDim
}

// conflictNote is the few words about a conflict that fit in the list.
func conflictNote(it *fleet.Item) string {
	if it.Landing == nil {
		return ""
	}
	switch it.Landing.Kind {
	case "moved":
		return "Conflicts with " + it.Landing.Target
	case "local":
		return "Your own changes are in the way"
	case "ahead":
		return "Heading for a conflict"
	}
	return ""
}

func changeCounts(added, removed int) string {
	var parts []string
	if added > 0 {
		parts = append(parts, ansiGreen+"+"+strconv.Itoa(added)+ansiReset)
	}
	if removed > 0 {
		parts = append(parts, ansiRed+"−"+strconv.Itoa(removed)+ansiReset)
	}
	return strings.Join(parts, " ")
}

// list draws agents under their repository, scrolled so the selected one is in view.
func (v *fleetView) list(width, height int) []string {
	branches := map[string]string{}
	for _, r := range v.snap.Repos {
		branches[r.Root] = r.Branch
	}
	var lines []string
	var rows []int
	at := 0
	for i := range v.snap.Attention {
		it := &v.snap.Attention[i]
		if i == 0 || it.RepoRoot != v.snap.Attention[i-1].RepoRoot {
			if i > 0 {
				lines = append(lines, "")
			}
			name := it.RepoName
			if name == "" {
				name = "Elsewhere"
			}
			branch := fit(branches[it.RepoRoot], max(0, width-columns(name)-4))
			lines = append(lines, ansiDim+spread("  "+name, branch, width))
		}
		mark, title := "  ", it.Title
		if i == v.selected {
			at = len(lines)
			mark = ansiGreen + "▌ " + ansiReset + ansiBold
		}
		note, color := stateNote(it)
		counts := changeCounts(it.Added, it.Removed)
		about, tone := it.Subtitle, ansiDim
		if warning := conflictNote(it); warning != "" {
			about, tone = warning, ansiYellow
		}
		name := fleet.ClientName(it.Client) + "  "
		for len(rows) < len(lines) {
			rows = append(rows, -1)
		}
		rows = append(rows, i, i)
		lines = append(lines,
			spread(mark+fit(title, width-columns(note)-4)+ansiReset, color+note+ansiReset, width),
			spread(strings.TrimSuffix(mark, ansiBold)+ansiDim+name+ansiReset+tone+fit(about, width-columns(name)-columns(counts)-4)+ansiReset, counts, width))
	}
	start := max(0, min(at+2-height, len(lines)-height))
	if at+2 <= height {
		start = 0
	}
	out := make([]string, height)
	copy(out, lines[start:])
	v.rows, v.listW = rows[start:min(len(rows), start+height)], width
	return out
}

// detail is one scrollable page about the selected agent: where it stands, what it changed, its latest turn,
// then the diff and everything that was said before.
func (v *fleetView) detail(width int) []string {
	it := v.item()
	if it == nil {
		return nil
	}
	width = max(20, width)
	text := min(width, 100)
	place := it.RepoName
	if len(it.Places) > 1 {
		place = strings.Join(it.Places, ", ")
	}
	meta := []string{fleet.ClientName(it.Client), place, it.Branch}
	if it.RunID == "" {
		where := strings.TrimPrefix(it.Host.TTY, "/dev/")
		if it.Host.TmuxPane != "" {
			where = "tmux " + it.Host.TmuxPane
		}
		if it.Host.AppName != meta[0] {
			meta = append(meta, it.Host.AppName)
		}
		meta = append(meta, where)
		if it.PID > 0 {
			meta = append(meta, "pid "+strconv.Itoa(it.PID))
		}
	}
	label, color := stateLabel(it)
	title := wrap(it.Title, width-columns(label)-2)
	lines := []string{spread(ansiBold+title[0]+ansiReset, color+label+ansiReset, width)}
	for _, l := range title[1:min(len(title), 3)] {
		lines = append(lines, ansiBold+l+ansiReset)
	}
	lines = append(lines, ansiDim+fit(joinNonEmpty(meta, "  "), width)+ansiReset)
	gap := func() { lines = append(lines, "") }
	marked := func(mark, s string) {
		for i, part := range wrap(s, text-2) {
			if i > 0 {
				mark = "  "
			}
			lines = append(lines, mark+ansiReset+part)
		}
	}
	section := func(name, s, color string) {
		if s = strings.TrimSpace(s); s == "" {
			return
		}
		lines = append(lines, "", ansiDim+name+ansiReset)
		for _, l := range wrap(strings.ReplaceAll(s, "**", ""), text) {
			lines = append(lines, color+l+ansiReset)
		}
	}
	said := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			lines = append(append(lines, "", ansiDim+fleet.ClientName(it.Client)+ansiReset), prose(s, text)...)
		}
	}
	entry := func(h proc.HistoryEntry) {
		switch h.Who {
		case "you":
			section("You", h.Text, "")
		case "agent":
			said(h.Text)
		case "output":
			section("Output", h.Text, "")
		case "check":
			gap()
			marked(ansiDim+"… ", "Running "+h.Text)
		case "passed":
			gap()
			marked(ansiGreen+"✓ ", "Passed "+h.Text)
		case "failed":
			gap()
			marked(ansiRed+"✗ ", "Didn't pass "+h.Text)
			for _, l := range h.Steps[max(0, len(h.Steps)-12):] {
				lines = append(lines, ansiDim+"  "+fit(l, width-2)+ansiReset)
			}
		default:
			name := "Did 1 step"
			if len(h.Steps) > 1 {
				name = fmt.Sprintf("Did %d steps", len(h.Steps))
			}
			show := 3
			if it.State == moduleapi.StateWorking && len(v.history) > 0 && h.At == v.history[len(v.history)-1].At {
				show = 10 // what it is doing right now
			}
			section(name, strings.Join(h.Steps[max(0, len(h.Steps)-show):], "\n"), ansiDim)
		}
	}

	// Where it stands.
	history := v.history
	checked := false
	if n := len(history); it.RunID != "" && n > 0 && slices.Contains([]string{"check", "passed", "failed"}, history[n-1].Who) {
		entry(history[n-1])
		history, checked = history[:n-1], true
	}
	if l := it.Landing; l != nil {
		if !checked || history == nil {
			gap()
		}
		if l.Clean {
			marked(ansiGreen+"✓ ", l.Summary)
		} else {
			marked(ansiYellow+"! ", l.Summary)
			switch name := fleet.ClientName(it.Client); {
			case l.Fix == "update":
				lines = append(lines, "  "+ansiBold+"u"+ansiReset+"  Have "+name+" fix it")
			case l.Fix == "tell":
				if l.Kind == "ahead" && canLand(it) {
					for _, part := range wrap("You can still land this one. Whichever lands second will have a conflict to sort out.", text-2) {
						lines = append(lines, "  "+ansiDim+part+ansiReset)
					}
				}
				lines = append(lines, "  "+ansiBold+"u"+ansiReset+"  Tell "+name+" about it")
			}
		}
	}
	if it.PR != nil {
		lines = append(lines, "", it.PR.Summary, ansiDim+it.PR.URL+ansiReset)
	}
	if it.Ask != nil {
		lines = append(append(lines, ""), v.askLines(it, width)...)
	}
	waiting := it.Ask == nil && isWaiting(it.State) && it.State != moduleapi.StateReadyToMerge
	if waiting && it.RunID != "" && !checked {
		gap()
		marked(ansiYellow+"! ", it.Subtitle)
	}
	diff, files := diffLines(v.diff, width)
	if it.RunID != "" && len(files) > 0 {
		name := "Changed 1 file"
		if len(files) > 1 {
			name = fmt.Sprintf("Changed %d files", len(files))
		}
		lines = append(lines, "", ansiDim+name+ansiReset)
		for i, f := range files {
			if i == 6 && len(files) > 7 {
				lines = append(lines, ansiDim+fmt.Sprintf("and %d more", len(files)-i)+ansiReset)
				break
			}
			counts := changeCounts(f.added, f.removed)
			lines = append(lines, fit(f.path, text-columns(counts)-2)+"  "+counts)
		}
	}

	// Its latest turn.
	from := 0
	for i, h := range history {
		if h.Who == "you" {
			from = i
		}
	}
	latest, earlier := history[from:], history[:from]
	if len(latest) > 0 && latest[0].Who != "you" {
		section("You", it.LastPrompt, "") // Its turn is so long that what started it has scrolled out of reach.
	}
	if it.RunID != "" && !isActive(it) {
		// It's done, so what you asked and its answer come first. How it got there can wait until after the diff.
		for _, who := range []string{"you", "agent"} {
			for i := len(latest) - 1; i >= 0; i-- {
				if latest[i].Who == who {
					entry(latest[i])
					latest = slices.Delete(slices.Clone(latest), i, i+1)
					break
				}
			}
		}
		earlier = slices.Concat(earlier, latest)
	} else {
		for i, h := range latest {
			if i == 0 || i >= len(latest)-7 {
				entry(h)
			}
		}
	}
	if len(v.history) == 0 {
		section("You", it.LastPrompt, "")
		said(it.LastMessage)
		section("Output", v.log, "")
	}
	if waiting && it.RunID == "" {
		section(it.Label(), it.Subtitle, ansiYellow)
	}
	if it.PendingReply != "" && !it.ReplyDelivered {
		section("Your reply, waiting for its next step", it.PendingReply, "")
	}

	lines = append(lines, diff...)
	if len(earlier) > 0 {
		lines = append(lines, "", "", ansiBold+"How it got here"+ansiReset, ansiDim+strings.Repeat("─", width)+ansiReset)
		for _, h := range earlier[max(0, len(earlier)-8):] {
			entry(h)
		}
	}
	if it.RunID != "" {
		section("Set aside for it", strings.Join(it.LockedFiles, "\n"), "")
	}
	return lines
}

// prose wraps what an agent wrote, with its Markdown code in color instead of in backticks.
func prose(s string, width int) []string {
	var out []string
	code := false
	for _, l := range wrap(strings.ReplaceAll(s, "**", ""), width) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			continue
		}
		if l == "" {
			code = false // An unmatched backtick shouldn't color the rest.
		}
		var b strings.Builder
		if code {
			b.WriteString(ansiCyan)
		}
		for _, r := range l {
			if r != '`' {
				b.WriteRune(r)
				continue
			}
			if code = !code; code {
				b.WriteString(ansiCyan)
			} else {
				b.WriteString(ansiReset)
			}
		}
		out = append(out, b.String()+ansiReset)
	}
	return out
}

type fileChange struct {
	path           string
	added, removed int
}

// diffLines renders a git diff with line numbers and without git's own headers, and lists its files.
func diffLines(diff string, width int) ([]string, []fileChange) {
	var out []string
	var files []fileChange
	oldLine, newLine, head := 0, 0, -1
	inHunk := false
	finish := func() {
		if head >= 0 {
			f := files[len(files)-1]
			counts := changeCounts(f.added, f.removed)
			out[head] = spread(ansiBold+fit(f.path, width-columns(counts)-2)+ansiReset, counts, width)
		}
	}
	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			finish()
			_, path, _ := strings.Cut(l, " b/")
			files = append(files, fileChange{path: path})
			newLine, inHunk = 0, false
			out = append(out, "", "", ansiDim+strings.Repeat("─", width)+ansiReset)
			head = len(out) - 2
			continue
		}
		if head < 0 {
			continue
		}
		if strings.HasPrefix(l, "@@ ") {
			fields := strings.Fields(l)
			if len(fields) < 3 {
				continue
			}
			inHunk = true
			start := hunkStart(fields[2])
			if skipped := start - max(newLine, 1); skipped > 0 {
				unit := " unmodified lines"
				if skipped == 1 {
					unit = " unmodified line"
				}
				out = append(out, ansiDim+"        "+strconv.Itoa(skipped)+unit+ansiReset)
			}
			oldLine, newLine = hunkStart(fields[1]), start
			continue
		}
		if !inHunk || l == "" {
			continue
		}
		text := fit(l[1:], width-8)
		switch l[0] {
		case '+':
			out = append(out, fmt.Sprintf("%s%5d + %s%s", ansiGreen, newLine, text, ansiReset))
			files[len(files)-1].added++
			newLine++
		case '-':
			out = append(out, fmt.Sprintf("%s%5d - %s%s", ansiRed, oldLine, text, ansiReset))
			files[len(files)-1].removed++
			oldLine++
		case ' ':
			out = append(out, fmt.Sprintf("%s%5d%s   %s", ansiDim, newLine, ansiReset, text))
			oldLine++
			newLine++
		}
	}
	finish()
	return out, files
}

// hunkStart reads the first line number of "-12,7" or "+12".
func hunkStart(field string) int {
	first, _, _ := strings.Cut(field[1:], ",")
	n, _ := strconv.Atoi(first)
	return n
}

func joinNonEmpty(parts []string, sep string) string {
	var keep []string
	for _, p := range parts {
		if p != "" {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, sep)
}

func formatRelativeAge(tsMs int64) string {
	if tsMs <= 0 {
		return ""
	}
	d := time.Since(time.UnixMilli(tsMs))
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// Text measuring

// clean drops control characters, so text from an agent can't send commands to the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || (r >= 127 && r < 160) {
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "\t", "    "))
}

func runeColumns(r rune) int {
	switch {
	case r == 0x200D || (r >= 0x300 && r <= 0x36F) || (r >= 0xFE00 && r <= 0xFE0F):
		return 0
	case (r >= 0x1100 && r <= 0x115F) || (r >= 0x2E80 && r <= 0xA4CF) || (r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFE30 && r <= 0xFE6F) || (r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0x1F300 && r <= 0x1FAFF):
		return 2
	}
	return 1
}

// columns is the printed width of s, ignoring color codes.
func columns(s string) int {
	n, inEsc := 0, false
	for _, r := range s {
		switch {
		case inEsc:
			inEsc = !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'))
		case r == '\033':
			inEsc = true
		default:
			n += runeColumns(r)
		}
	}
	return n
}

// fit cleans plain text and cuts it to width.
func fit(s string, width int) string {
	s = clean(strings.ReplaceAll(s, "\n", " "))
	if width <= 0 {
		return ""
	}
	if columns(s) <= width {
		return s
	}
	used := 0
	for i, r := range s {
		if used += runeColumns(r); used > width-1 {
			return strings.TrimRight(s[:i], " ") + "…"
		}
	}
	return s
}

func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-columns(s)))
}

// spread puts left and right at the two ends of a line.
func spread(left, right string, width int) string {
	return left + strings.Repeat(" ", max(1, width-columns(left)-columns(right))) + right
}

// wrap breaks text at spaces and keeps its own line breaks and indentation.
func wrap(text string, width int) []string {
	var out []string
	for raw := range strings.SplitSeq(text, "\n") {
		raw = strings.TrimRight(clean(raw), " ")
		indent := raw[:len(raw)-len(strings.TrimLeft(raw, " "))]
		if columns(indent) > width/2 {
			indent = ""
		}
		line := indent
		for _, word := range strings.Fields(raw) {
			for columns(indent+word) > width {
				if line != indent {
					out = append(out, line)
					line = indent
				}
				cut, used := 0, columns(indent)
				for i, r := range word {
					if used += runeColumns(r); used > width && i > 0 {
						cut = i
						break
					}
				}
				if cut == 0 {
					break
				}
				out = append(out, indent+word[:cut])
				word = word[cut:]
			}
			switch {
			case line == indent:
				line += word
			case columns(line)+1+columns(word) <= width:
				line += " " + word
			default:
				out = append(out, line)
				line = indent + word
			}
		}
		out = append(out, line)
	}
	return out
}

func termSize(fd int) (int, int) {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err == nil && ws.Col > 20 && ws.Row > 8 {
		return int(ws.Col), int(ws.Row)
	}
	return 110, 32
}
