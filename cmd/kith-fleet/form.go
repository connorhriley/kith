package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/connorhriley/kith/internal/fleet"
	"github.com/connorhriley/kith/internal/repo"
)

const ansiReverse = "\033[7m"

// taskForm is the screen for handing off a task: what to do, where, who does it, and how it is checked.
// It keeps what you wrote when you leave it, until the task starts.
type taskForm struct {
	open   bool
	repos  []fleet.RepoDigest
	agents []fleet.RunnerInfo

	repo    string // root of the chosen repository
	agent   string
	prompt  textBox
	places  map[string]bool // chosen suggestions, by glob
	paths   textBox
	check   string // the chosen suggestion
	command textBox

	plan    fleet.Plan
	planned string // the repository plan is about
	problem string // why no task can start there
	stale   bool   // plan is out of date

	focus string
	stops []stop // what can have the focus, as last drawn
}

// stop is one thing on the form that can have the focus, and where it is on screen.
type stop struct {
	id         string
	row, x     int
	rows, cols int
}

// show opens the form for the repository at dir, or else for the one of the selected agent.
func (f *taskForm) show(dir, selected string, repos []fleet.RepoDigest, agents []fleet.RunnerInfo) {
	f.open, f.stale = true, true
	f.agents = slices.DeleteFunc(slices.Clone(agents), func(r fleet.RunnerInfo) bool { return !r.Available || r.Name == "cmd" })
	f.repos = slices.DeleteFunc(slices.Clone(repos), func(r fleet.RepoDigest) bool { return r.Root == "" })
	if dir == "" {
		dir, _ = os.Getwd()
	}
	here := ""
	if layout, err := repo.Discover(dir); err == nil {
		here = layout.CheckoutRoot
	}
	if here != "" && !f.knows(here) {
		f.repos = slices.Insert(f.repos, 0, fleet.RepoDigest{Name: filepath.Base(here), Root: here})
	}
	if f.repo == "" || !f.knows(f.repo) {
		switch {
		case here != "":
			f.repo = here
		case f.knows(selected):
			f.repo = selected
		case len(f.repos) > 0:
			f.repo = f.repos[0].Root
		default:
			f.repo = dir
		}
	}
	if f.places == nil {
		f.places = map[string]bool{}
	}
	if !slices.ContainsFunc(f.agents, func(r fleet.RunnerInfo) bool { return r.Name == f.agent }) {
		f.agent = ""
		if len(f.agents) > 0 {
			f.agent = f.agents[0].Name
		}
	}
	f.focus = "prompt"
}

func (f *taskForm) knows(root string) bool {
	return slices.ContainsFunc(f.repos, func(r fleet.RepoDigest) bool { return r.Root == root })
}

// load asks Fleet about the chosen repository: its busy folders, its checks, and what a task would wait for.
func (f *taskForm) load() {
	f.stale = false
	resp, err := fleet.NewClient("").Call("dispatch.plan", map[string]any{"repoDir": f.repo, "scopeGlobs": f.scopes()})
	if msg := failure(resp, err); msg != "" {
		f.plan, f.planned, f.problem = fleet.Plan{}, f.repo, msg
		return
	}
	var p fleet.Plan
	raw, _ := json.Marshal(resp.Data["plan"])
	_ = json.Unmarshal(raw, &p)
	f.take(p)
}

func (f *taskForm) take(p fleet.Plan) {
	first := f.planned != f.repo
	f.plan, f.planned, f.problem = p, f.repo, ""
	if !first {
		return
	}
	if len(f.command.text) == 0 {
		f.check = p.Check
	}
	if slices.ContainsFunc(f.agents, func(r fleet.RunnerInfo) bool { return r.Name == p.Runner }) {
		f.agent = p.Runner
	}
}

func (f *taskForm) chooseRepo(step int) {
	if len(f.repos) < 2 {
		return
	}
	at := slices.IndexFunc(f.repos, func(r fleet.RepoDigest) bool { return r.Root == f.repo })
	f.repo = f.repos[(at+step+len(f.repos))%len(f.repos)].Root
	// Folders and checks belong to the repository they were chosen for.
	f.places, f.paths, f.check, f.command = map[string]bool{}, textBox{}, "", textBox{}
	f.plan, f.planned, f.problem, f.stale = fleet.Plan{}, "", "", true
}

// scopes is every path the task is kept to, chosen or typed.
func (f *taskForm) scopes() []string {
	out := []string{}
	for _, p := range f.plan.Places {
		if f.places[p.Glob] {
			out = append(out, p.Glob)
		}
	}
	return append(out, strings.FieldsFunc(f.paths.String(), func(r rune) bool { return r == ',' || r == ' ' })...)
}

func (f *taskForm) request() map[string]any {
	check := f.check
	if typed := strings.TrimSpace(f.command.String()); typed != "" {
		check = typed
	}
	return map[string]any{
		"repoDir": f.repo, "prompt": strings.TrimSpace(f.prompt.String()), "runner": f.agent, "scopeGlobs": f.scopes(),
		"verifyCmd": check, "noVerify": check == "", "landingMode": "hold", "strategy": "squash",
	}
}

func (f *taskForm) signIn() *fleet.SignIn {
	for i := range f.plan.SignedOut {
		if f.plan.SignedOut[i].Runner == f.agent {
			return &f.plan.SignedOut[i]
		}
	}
	return nil
}

// notYet says what is missing before the task can start, or is empty.
func (f *taskForm) notYet() string {
	switch {
	case strings.TrimSpace(f.prompt.String()) == "":
		return "Say what needs doing first."
	case len(f.agents) == 0, f.problem != "", f.signIn() != nil:
		text, _ := f.outlook()
		return text
	}
	return ""
}

// outlook says what happens when the task starts, and whether that is worth a second look.
func (f *taskForm) outlook() (string, bool) {
	agent := fleet.ClientName(f.agent)
	switch {
	case len(f.agents) == 0:
		return "There's no agent here to hand it to yet. Install Claude Code, Codex or Gemini CLI first.", true
	case f.problem != "":
		return strings.TrimSuffix(f.problem, ".") + ".", true
	case f.planned != f.repo:
		return "Looking at the repository…", false
	case f.signIn() != nil:
		return agent + " is signed out. Run " + f.signIn().Command + " in another terminal, then press enter here.", true
	case f.plan.Wait != "":
		return strings.Replace(f.plan.Wait, "Waiting for", "It'll wait for", 1) + ". Then it starts by itself.", true
	case f.plan.Branch != "":
		return "Starts now, on a new branch from " + f.plan.Branch + ".", false
	}
	return "Starts now, on a new branch.", false
}

// Keys

func (f *taskForm) box() *textBox {
	switch f.focus {
	case "prompt":
		return &f.prompt
	case "paths":
		return &f.paths
	case "command":
		return &f.command
	}
	return nil
}

// edited keeps the rest of the form in step with what was typed.
func (f *taskForm) edited() {
	switch f.focus {
	case "paths":
		f.stale = true
	case "command":
		if len(f.command.text) > 0 {
			f.check = ""
		}
	}
}

func (f *taskForm) paste(s string) {
	box := f.box()
	if box == nil {
		f.focus, box = "prompt", &f.prompt
	}
	box.insert(s, f.focus == "prompt")
	f.edited()
}

// keys applies what was typed and reports whether the task should start.
func (f *taskForm) keys(in []byte) bool {
	if len(in) == 1 {
		switch in[0] {
		case 13:
			return true
		case 27, 3:
			f.open = false
			return false
		case '\t':
			f.next(1)
			return false
		case ' ':
			if f.box() == nil {
				f.press(f.focus)
				return false
			}
		}
	}
	if string(in) == "\033\r" || string(in) == "\n" { // Option-Enter and Ctrl-J
		if f.focus == "prompt" {
			f.prompt.insert("\n", true)
		}
		return false
	}
	if in[0] != 27 {
		if box := f.box(); box != nil {
			box.typed(in, f.focus == "prompt")
			f.edited()
		}
		return false
	}
	for len(in) > 0 && in[0] == 27 {
		var got input
		got, in = nextInput(in)
		if got.click {
			f.click(got.x, got.y-3)
			continue
		}
		f.special(got.seq)
	}
	return false
}

// special applies a key that isn't a character, by name.
func (f *taskForm) special(name string) {
	box := f.box()
	step := 1
	if name == "up" || name == "left" || name == "backtab" {
		step = -1
	}
	switch name {
	case "up", "down":
		if f.focus != "prompt" || !f.prompt.line(step) {
			f.move(step)
		}
	case "left", "right":
		switch {
		case box != nil:
			box.at = max(0, min(box.at+step, len(box.text)))
		case f.focus == "repo":
			f.chooseRepo(step)
		default:
			f.beside(step)
		}
	case "backtab":
		f.next(step)
	case "home", "end", "delete":
		if box != nil {
			box.typed(map[string][]byte{"home": {1}, "end": {5}, "delete": {4}}[name], false)
			f.edited()
		}
	}
}

// press chooses a suggestion, or lets go of it.
func (f *taskForm) press(id string) {
	kind, rest, _ := strings.Cut(id, ":")
	switch kind {
	case "repo":
		f.chooseRepo(1)
	case "agent":
		f.agent = rest
	case "place":
		if f.places[rest] {
			delete(f.places, rest)
		} else {
			f.places[rest] = true
		}
		f.stale = true
	case "check":
		f.command = textBox{}
		if f.check == rest {
			f.check = ""
		} else {
			f.check = rest
		}
	}
}

func (f *taskForm) click(x, row int) {
	for _, s := range f.stops {
		if row >= s.row && row < s.row+s.rows && x >= s.x && x < s.x+s.cols {
			f.focus = s.id
			f.press(s.id)
			return
		}
	}
}

func (f *taskForm) at() int {
	return max(0, slices.IndexFunc(f.stops, func(s stop) bool { return s.id == f.focus }))
}

func (f *taskForm) next(step int) {
	if n := len(f.stops); n > 0 {
		f.focus = f.stops[(f.at()+step+n)%n].id
	}
}

// move goes to the nearest stop on the line above or below.
func (f *taskForm) move(step int) {
	if len(f.stops) == 0 {
		return
	}
	from, best := f.stops[f.at()], -1
	far := func(s stop) int { return max(s.row-from.row, from.row-s.row)*1000 + max(s.x-from.x, from.x-s.x) }
	for i, s := range f.stops {
		if (s.row-from.row)*step > 0 && (best < 0 || far(s) < far(f.stops[best])) {
			best = i
		}
	}
	if best >= 0 {
		f.focus = f.stops[best].id
	}
}

// beside goes to the stop to the left or right on the same line.
func (f *taskForm) beside(step int) {
	if to := f.at() + step; to >= 0 && to < len(f.stops) && f.stops[to].row == f.stops[f.at()].row {
		f.focus = f.stops[to].id
	}
}

// Drawing

// draw fills height lines. What happens next stays at the bottom, and the rest scrolls to keep the focus in view.
func (f *taskForm) draw(width, height int) []string {
	width = min(width, 104)
	var foot []string
	text, look := f.outlook()
	color := ansiDim
	if look {
		color = ansiYellow
	}
	for _, l := range wrap(text, width-4) {
		foot = append(foot, "  "+color+l+ansiReset)
	}
	if f.problem == "" && f.plan.LeftOut != "" {
		for _, l := range wrap(f.plan.LeftOut, width-4) {
			foot = append(foot, "  "+ansiYellow+l+ansiReset)
		}
	}
	foot = append([]string{""}, foot[:min(len(foot), max(1, height-4))]...)

	lines := f.content(width, max(3, min(7, height-len(foot)-7)))
	// With room to spare, what happens next follows the form instead of sitting at the far end of the window.
	room := min(len(lines), height-len(foot))
	top := 0
	if s := f.stops[f.at()]; s.id != "prompt" && len(lines) > room {
		// One line more than the focus needs, for the note that there is more below.
		top = max(0, min(s.row+s.rows+1, len(lines))-room)
	}
	for i := range f.stops {
		f.stops[i].row -= top
	}
	out := make([]string, height)
	copy(out[:room], lines[top:])
	if more := len(lines) - top - room; more > 0 {
		out[room-1] = "  " + ansiDim + "↓ More below" + ansiReset
	}
	copy(out[room:], foot)
	return out
}

// content draws the form itself, with at most promptRows lines for the request.
func (f *taskForm) content(width, promptRows int) []string {
	f.stops = f.stops[:0]
	lines := []string{"", "  " + ansiBold + "What needs doing?" + ansiReset}
	mark := func(id string) string {
		if f.focus == id {
			return ansiGreen + "▌ " + ansiReset
		}
		return "  "
	}
	add := func(id string, rows int) {
		f.stops = append(f.stops, stop{id: id, row: len(lines), x: 1, rows: rows, cols: width})
	}

	text := f.prompt.draw(width-4, promptRows, f.focus == "prompt", "Describe it, or paste the error or the ticket.")
	for len(text) < 3 {
		text = append(text, "")
	}
	add("prompt", len(text))
	for _, l := range text {
		lines = append(lines, mark("prompt")+l)
	}

	lines = append(lines, "")
	name, branch := filepath.Base(f.repo), f.plan.Branch
	for _, r := range f.repos {
		if r.Root == f.repo {
			name = r.Name
			if branch == "" {
				branch = r.Branch
			}
		}
	}
	if len(f.repos) > 1 {
		name = "‹ " + name + " ›"
		add("repo", 1)
	}
	lines = append(lines, mark("repo")+pad("In", 8)+ansiBold+fit(name, width/2)+ansiReset+"  "+ansiDim+fit(branch, width/2-14)+ansiReset)
	f.grid(&lines, pad("  Who", 10), len(f.agents), 20, min(3, (width-10)/20), func(i int) choice {
		a := f.agents[i]
		return choice{id: "agent:" + a.Name, name: a.Label, chosen: a.Name == f.agent}
	})

	section := func(title, note string) {
		lines = append(lines, "", "  "+ansiBold+title+ansiReset+"  "+ansiDim+fit(note, width-columns(title)-4)+ansiReset)
	}
	field := func(id, label, hint string, box *textBox) {
		add(id, 1)
		lines = append(lines, mark(id)+ansiDim+label+ansiReset+"  "+box.draw(width-columns(label)-5, 1, f.focus == id, hint)[0])
	}
	across := 1
	if width >= 76 {
		across = 2
	}
	cell := (width - 2) / across

	section("Keep it to", "Choose nothing and it gets the whole repo to itself.")
	f.grid(&lines, "  ", len(f.plan.Places), cell, across, func(i int) choice {
		p := f.plan.Places[i]
		c := choice{id: "place:" + p.Glob, name: p.Name, chosen: f.places[p.Glob], note: strconv.Itoa(p.Changes) + " recent changes"}
		if p.Changes == 1 {
			c.note = "1 recent change"
		}
		if p.Who != "" {
			c.note, c.busy = p.Who, true
		}
		return c
	})
	label := "Other paths"
	if len(f.plan.Places) == 0 {
		label = "Paths"
	}
	field("paths", label, "like src/auth/**, src/api.ts", &f.paths)

	section("Check it with", "Runs when the task is done, before you see it.")
	f.grid(&lines, "  ", len(f.plan.Checks), cell, across, func(i int) choice {
		c := f.plan.Checks[i]
		return choice{id: "check:" + c, name: c, chosen: f.check == c}
	})
	label, hint := "Other command", "type one here"
	if len(f.plan.Checks) == 0 {
		label, hint = "Command", "like make test"
	}
	field("command", label, hint, &f.command)

	if !slices.ContainsFunc(f.stops, func(s stop) bool { return s.id == f.focus }) {
		f.focus = "prompt" // What had the focus is no longer offered.
	}
	return lines
}

type choice struct {
	id, name, note string
	chosen, busy   bool
}

// grid draws things to choose from, several to a line, after lead on the first.
func (f *taskForm) grid(lines *[]string, lead string, n, cell, across int, item func(int) choice) {
	across = max(1, across)
	line := lead
	longest := 0
	for i := range n {
		if c := item(i); c.note != "" {
			longest = max(longest, columns(c.name))
		}
	}
	longest = min(longest, cell/2)
	for i := range n {
		if i > 0 && i%across == 0 {
			*lines = append(*lines, line)
			line = strings.Repeat(" ", columns(lead))
		}
		c := item(i)
		f.stops = append(f.stops, stop{id: c.id, row: len(*lines), x: columns(line) + 1, rows: 1, cols: cell - 1})
		box, tone := "[ ]", ""
		if c.chosen {
			box, tone = "[x]", ansiBold
		}
		if f.focus == c.id {
			box = ansiReverse + box + ansiReset
		}
		name := pad(fit(c.name, cell-6), longest)
		text := box + " " + tone + name + ansiReset
		room := cell - 8 - columns(name)
		switch {
		case c.busy && room > 18:
			who, quoted := strings.CutPrefix(c.note, "“")
			if quoted {
				who = "“" + fit(strings.TrimSuffix(who, "”"), room-13) + "”"
			}
			text += "  " + ansiYellow + fit(who, room-11) + " is in here" + ansiReset
		case c.busy && room >= 4:
			text += "  " + ansiYellow + "busy" + ansiReset
		case c.note != "" && room >= columns(c.note):
			text += "  " + ansiDim + c.note + ansiReset
		}
		line += pad(text, cell)
	}
	if n > 0 {
		*lines = append(*lines, line)
	}
}

// Text boxes

// textBox is text with a cursor in it.
type textBox struct {
	text  []rune
	at    int
	width int // as last drawn, for moving between its lines
}

func (b *textBox) String() string { return string(b.text) }

// insert adds text at the cursor. Control characters are dropped, and line breaks too unless lines is set.
func (b *textBox) insert(s string, lines bool) {
	var add []rune
	for _, r := range strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(s) {
		switch {
		case r == '\n' && !lines:
			add = append(add, ' ')
		case r == '\n', r >= 32 && (r < 127 || r >= 160) && r != utf8.RuneError:
			add = append(add, r)
		}
	}
	b.text = slices.Insert(b.text, b.at, add...)
	b.at += len(add)
}

// typed applies what came from the keyboard in one go: text, or an editing key.
func (b *textBox) typed(in []byte, lines bool) {
	for len(in) > 1 && (in[0] == 127 || in[0] == 8) { // Holding backspace can deliver several at once.
		b.typed(in[:1], lines)
		in = in[1:]
	}
	if len(in) != 1 || in[0] >= 32 && in[0] != 127 {
		b.insert(string(in), lines)
		return
	}
	from := b.at
	switch in[0] {
	case 127, 8:
		from = max(0, b.at-1)
	case 21: // Ctrl-U
		from = 0
	case 23: // Ctrl-W
		for from > 0 && b.text[from-1] == ' ' {
			from--
		}
		for from > 0 && b.text[from-1] != ' ' && b.text[from-1] != '\n' {
			from--
		}
	case 1: // Ctrl-A
		b.at, from = 0, 0
	case 5: // Ctrl-E
		b.at = len(b.text)
		from = b.at
	case 4: // Ctrl-D
		if b.at < len(b.text) {
			b.text = slices.Delete(b.text, b.at, b.at+1)
		}
	}
	b.text = slices.Delete(b.text, from, b.at)
	b.at = from
}

// spans splits the text into the lines it is drawn on.
func (b *textBox) spans(width int) [][2]int {
	var out [][2]int
	start, space, used := 0, -1, 0
	for i, r := range b.text {
		if r == '\n' {
			out = append(out, [2]int{start, i})
			start, space, used = i+1, -1, 0
			continue
		}
		if r != ' ' && used+runeColumns(r) > width && i > start {
			cut := i
			if space >= start {
				cut = space + 1
			}
			out = append(out, [2]int{start, cut})
			start, used = cut, columns(string(b.text[cut:i]))
		}
		used += runeColumns(r)
		if r == ' ' {
			space = i
		}
	}
	return append(out, [2]int{start, len(b.text)})
}

// row is the line the cursor is on.
func (b *textBox) row(spans [][2]int) int {
	for i := len(spans) - 1; i > 0; i-- {
		if b.at >= spans[i][0] {
			return i
		}
	}
	return 0
}

// line moves the cursor a line up or down, and reports false when there is none.
func (b *textBox) line(step int) bool {
	spans := b.spans(max(1, b.width))
	from := b.row(spans)
	to := from + step
	if to < 0 || to >= len(spans) {
		return false
	}
	end := spans[to][1]
	if to < len(spans)-1 && end == spans[to+1][0] {
		end-- // The end of a wrapped line is the start of the next.
	}
	b.at = min(spans[to][0]+b.at-spans[from][0], end)
	return true
}

// draw shows at most height lines, around the cursor.
func (b *textBox) draw(width, height int, focused bool, hint string) []string {
	b.width = max(1, width-1)
	switch {
	case len(b.text) == 0 && focused:
		hint = fit(hint, width)
		return []string{ansiReverse + hint[:1] + ansiReset + ansiDim + hint[1:] + ansiReset}
	case len(b.text) == 0:
		return []string{ansiDim + fit(hint, width) + ansiReset}
	case height == 1 && !focused:
		return []string{fit(b.String(), width)}
	case height == 1: // It slides along with the cursor.
		from, to := 0, b.at
		for columns(string(b.text[from:b.at])) > b.width-1 {
			from++
		}
		for to < len(b.text) && columns(string(b.text[from:to+1])) <= b.width {
			to++
		}
		return []string{b.cursor(from, to)}
	}
	spans := b.spans(b.width)
	row, top := -1, 0
	if focused {
		row = b.row(spans)
		top = max(0, min(row-height/2, len(spans)-height))
	}
	var out []string
	for i := top; i < min(len(spans), top+height); i++ {
		if i == row {
			out = append(out, b.cursor(spans[i][0], spans[i][1]))
		} else {
			out = append(out, strings.TrimRight(string(b.text[spans[i][0]:spans[i][1]]), " "))
		}
	}
	if hidden := len(spans) - top - height; hidden > 0 && row != top+height-1 {
		out[height-1] = ansiDim + fmt.Sprintf("↓ %d more lines", hidden+1) + ansiReset
	}
	return out
}

func (b *textBox) cursor(from, to int) string {
	if b.at >= to {
		return string(b.text[from:to]) + ansiReverse + " " + ansiReset
	}
	return string(b.text[from:b.at]) + ansiReverse + string(b.text[b.at]) + ansiReset + string(b.text[b.at+1:to])
}
