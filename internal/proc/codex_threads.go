package proc

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/repo"
)

// The desktop app that runs Codex threads. One process runs all of them, so they are found through the
// logs Codex keeps, not the process table.
const codexAppBundleID = "com.openai.codex"

// codexThreadWindow is how long a finished thread stays listed while the app is open.
const codexThreadWindow = 12 * time.Hour

var codexThreadID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// codexThread is what one thread's log says about it.
type codexThread struct {
	id, cwd, originator string
	fromUser            bool // not a helper that another thread started
	modified            time.Time

	turn                    string // the last thing that happened to a turn: started | complete | aborted
	failure                 string // why the last turn ended early
	lastPrompt, lastMessage string
	question, activity      string
	files                   []string // edited, newest last
}

func (t codexThread) onDesktop() bool {
	return t.originator == "Codex Desktop" || t.originator == "codex_work_desktop"
}

func codexHome() string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

func isCodexApp(path string) bool {
	return strings.HasSuffix(path, "/ChatGPT.app/Contents/MacOS/ChatGPT") || strings.HasSuffix(path, "/Codex.app/Contents/MacOS/Codex")
}

// discoverCodexThreads lists the desktop app's recent threads. appPID is the running app.
func discoverCodexThreads(home string, appPID int, appStarted, now time.Time) []moduleapi.DiscoveredAgent {
	threads := codexThreadsSince(home, now.Add(-codexThreadWindow))
	if len(threads) == 0 {
		return nil
	}
	names := codexThreadNames(home)
	var out []moduleapi.DiscoveredAgent
	for _, t := range threads {
		if !t.onDesktop() || !t.fromUser {
			continue
		}
		a := moduleapi.DiscoveredAgent{Client: "codex", CWD: t.cwd, Host: moduleapi.HostContext{
			AppBundleID: codexAppBundleID, AppName: "ChatGPT", AppSessionID: t.id, PID: appPID, CWD: t.cwd,
		}}
		if layout, err := repo.Discover(t.cwd); err == nil {
			a.RepoRoot, a.RepoName = layout.CheckoutRoot, filepath.Base(layout.CheckoutRoot)
			_, a.Branch, _ = repo.ReadHead(layout)
		}
		t.apply(&a, names[t.id])
		if a.ActivityState == moduleapi.StateWorking && t.modified.Before(appStarted) {
			a.ActivityState, a.ActivityDetail = moduleapi.StateIdle, "Stopped when the app closed"
		}
		out = append(out, a)
	}
	return out
}

// applyCodexSession fills in a Codex CLI process from the newest thread in its folder.
func applyCodexSession(home string, a *moduleapi.DiscoveredAgent, now time.Time) bool {
	for _, t := range codexThreadsSince(home, now.Add(-codexThreadWindow)) { // newest first
		if t.fromUser && !t.onDesktop() && filepath.Clean(t.cwd) == filepath.Clean(a.CWD) {
			t.apply(a, codexThreadNames(home)[t.id])
			return true
		}
	}
	return false
}

func (t codexThread) apply(a *moduleapi.DiscoveredAgent, name string) {
	a.SessionKey, a.SessionName = t.id, cleanText(name, 90)
	if a.SessionName == "" {
		a.SessionName = cleanPromptTitle(t.lastPrompt, 56)
	}
	a.LastPrompt, a.LastMessage, a.LastActivityAt = t.lastPrompt, t.lastMessage, t.modified.UnixMilli()
	switch {
	case t.question != "":
		a.ActivityState, a.ActivityDetail = moduleapi.StateNeedsInput, cleanText(t.question, 160)
	case t.turn == "complete" && t.failure != "":
		a.ActivityState, a.ActivityDetail = moduleapi.StateBlocked, cleanText(t.failure, 160)
	case t.turn == "complete":
		a.ActivityState, a.ActivityDetail = moduleapi.StateIdle, firstNonEmptyStr(firstSentence(t.lastMessage), "Finished")
	case t.turn == "aborted":
		a.ActivityState, a.ActivityDetail = moduleapi.StateIdle, "Stopped"
	default:
		a.ActivityState, a.ActivityDetail = moduleapi.StateWorking, firstNonEmptyStr(t.activity, "Thinking")
	}
	if a.RepoRoot != "" {
		for _, f := range t.files {
			if dir, err := filepath.EvalSymlinks(filepath.Dir(f)); err == nil {
				f = filepath.Join(dir, filepath.Base(f)) // RepoRoot has its links resolved too.
			}
			if rel, err := filepath.Rel(a.RepoRoot, f); err == nil && filepath.IsLocal(rel) {
				a.RecentFiles = append(a.RecentFiles, rel)
			}
		}
	}
}

var codexLogs = struct {
	sync.Mutex
	byPath map[string]cachedCodexThread
}{byPath: make(map[string]cachedCodexThread)}

type cachedCodexThread struct {
	size   int64
	thread codexThread
}

// codexThreadsSince reads the threads that changed after cutoff, newest first. Unchanged logs are not
// read again.
func codexThreadsSince(home string, cutoff time.Time) []codexThread {
	var out []codexThread
	seen := make(map[string]bool)
	codexLogs.Lock()
	defer codexLogs.Unlock()
	_ = filepath.WalkDir(filepath.Join(home, "sessions"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		seen[path] = true
		c, ok := codexLogs.byPath[path]
		if !ok || c.size != info.Size() || !c.thread.modified.Equal(info.ModTime()) {
			before := c.thread
			c = cachedCodexThread{size: info.Size(), thread: readCodexThread(path)}
			c.thread.modified = info.ModTime()
			// A long turn can push these out of the part that is read.
			c.thread.lastPrompt = firstNonEmptyStr(c.thread.lastPrompt, before.lastPrompt)
			c.thread.lastMessage = firstNonEmptyStr(c.thread.lastMessage, before.lastMessage)
			codexLogs.byPath[path] = c
		}
		if c.thread.id != "" {
			out = append(out, c.thread)
		}
		return nil
	})
	for path := range codexLogs.byPath {
		if !seen[path] {
			delete(codexLogs.byPath, path)
		}
	}
	slices.SortStableFunc(out, func(a, b codexThread) int { return b.modified.Compare(a.modified) })
	return out
}

func readCodexThread(path string) codexThread {
	var t codexThread
	f, err := os.Open(path)
	if err != nil {
		return t
	}
	defer f.Close()
	first, _ := bufio.NewReaderSize(f, 64*1024).ReadString('\n')
	var meta struct {
		Payload struct {
			ID         string          `json:"id"`
			CWD        string          `json:"cwd"`
			Originator string          `json:"originator"`
			Parent     string          `json:"parent_thread_id"`
			Source     json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(first), &meta) != nil || !codexThreadID.MatchString(meta.Payload.ID) {
		return t
	}
	m := meta.Payload
	t.id, t.cwd, t.originator = m.ID, m.CWD, m.Originator
	t.fromUser = m.Parent == "" && !strings.HasPrefix(string(m.Source), "{")

	openID := ""
	for _, e := range readCodexEvents(path, 1024*1024) {
		switch e.kind {
		case "started":
			t.turn, t.failure = "started", ""
			t.question, openID, t.activity = "", "", "" // An answer, or anything else you say, starts a new turn.
		case "complete", "aborted":
			t.turn, t.failure = e.kind, e.text
		case "you":
			t.lastPrompt = cleanText(e.text, 600)
			t.question, openID = "", ""
		case "reply":
			if openID != "" && strings.Contains(e.text, openID) {
				t.question, openID = "", ""
			}
		case "question":
			t.question, openID = firstLineOf(e.text), e.id // The choices follow on their own lines.
			t.lastMessage = cleanText(e.text, 2400)
		case "agent":
			t.lastMessage = cleanText(e.text, 2400)
			t.activity = firstSentence(t.lastMessage)
		case "did":
			t.activity = e.text
			for _, f := range e.files {
				t.files = append(slices.DeleteFunc(t.files, func(x string) bool { return x == f }), f)
			}
		}
	}
	t.files = t.files[max(0, len(t.files)-32):]
	if t.lastPrompt == "" {
		t.lastPrompt = lastCodexPrompt(path)
	}
	return t
}

// lastCodexPrompt looks further back, for a thread that has worked for a long time since you last wrote.
func lastCodexPrompt(path string) string {
	lines := strings.Split(string(readTailBytes(path, 48*1024*1024)), "\n")
	for _, line := range slices.Backward(lines) {
		if !strings.Contains(line[:min(len(line), 600)], `"UserMessage"`) {
			continue
		}
		if e, ok := parseCodexEvent(line); ok && e.kind == "you" {
			return cleanText(e.text, 600)
		}
	}
	return ""
}

func firstLineOf(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// codexEvent is one log entry that matters to a person.
type codexEvent struct {
	kind  string // started | complete | aborted | you | reply | question | agent | did
	text  string
	id    string
	files []string
	at    int64
}

func readCodexEvents(path string, tail int64) []codexEvent {
	var out []codexEvent
	for line := range strings.SplitSeq(string(readTailBytes(path, tail)), "\n") {
		if e, ok := parseCodexEvent(line); ok {
			out = append(out, e)
		}
	}
	return out
}

func parseCodexEvent(line string) (codexEvent, bool) {
	if !strings.Contains(line[:min(len(line), 200)], `"event_msg"`) {
		return codexEvent{}, false
	}
	var rec struct {
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Error   *struct {
				Message string `json:"message"`
			} `json:"error"`
			Item codexItem `json:"item"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &rec) != nil {
		return codexEvent{}, false
	}
	e := codexEvent{at: rec.Timestamp.UnixMilli()}
	switch p := rec.Payload; p.Type {
	case "task_started":
		e.kind = "started"
	case "task_complete":
		e.kind = "complete"
		if p.Error != nil {
			e.text = firstNonEmptyStr(p.Error.Message, "It stopped with an error")
		}
	case "turn_aborted":
		e.kind = "aborted"
	case "user_message": // older versions
		e.kind, e.text = "you", codexPrompt(p.Message)
	case "agent_message":
		e.kind, e.text = "agent", codexReply(p.Message)
	case "item_completed":
		e = p.Item.event(e.at)
	}
	if e.kind == "" || (e.text == "" && (e.kind == "you" || e.kind == "agent")) {
		return codexEvent{}, false
	}
	return e, true
}

// codexReply drops what an agent message says to the app and not to you.
func codexReply(s string) string {
	if strings.HasPrefix(strings.TrimSpace(s), "<heartbeat>") {
		return ""
	}
	var keep []string
	for line := range strings.SplitSeq(s, "\n") {
		if !strings.HasPrefix(line, "::") {
			keep = append(keep, line)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

type codexItem struct {
	Type    string                     `json:"type"`
	ID      string                     `json:"id"`
	Content json.RawMessage            `json:"content"`
	Command json.RawMessage            `json:"command"`
	Kind    string                     `json:"kind"`
	Query   string                     `json:"query"`
	Tool    string                     `json:"tool"`
	AppName string                     `json:"appName"`
	Server  string                     `json:"server"`
	Changes map[string]json.RawMessage `json:"changes"`
}

func (it codexItem) event(at int64) codexEvent {
	e := codexEvent{at: at, id: it.ID, kind: "did"}
	switch it.Type {
	case "UserMessage", "AgentMessage":
		var parts []struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(it.Content, &parts)
		var texts []string
		for _, p := range parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		e.kind, e.text = "agent", strings.Join(texts, "\n\n")
		switch {
		case it.Type == "UserMessage" && strings.Contains(e.text, "<send_user_message_question_reply>"):
			e.kind = "reply"
		case it.Type == "UserMessage":
			e.kind, e.text = "you", codexPrompt(e.text)
		case strings.HasPrefix(it.ID, "call_"): // a message made by the tool that asks the user
			e.kind = "question"
		default:
			e.text = codexReply(e.text)
		}
	case "CommandExecution":
		e.text = "Ran " + firstNonEmptyStr(codexCommand(it.Command), "a command")
	case "FileChange":
		for f := range it.Changes {
			e.files = append(e.files, f)
		}
		slices.Sort(e.files)
		var names []string
		for _, f := range e.files {
			names = append(names, filepath.Base(f))
		}
		e.text = "Edited " + strings.Join(names, ", ")
	case "McpToolCall", "DynamicToolCall":
		e.text = "Used " + strings.ReplaceAll(it.Tool, "_", " ")
		if from := firstNonEmptyStr(it.AppName, it.Server); from != "" {
			e.text = "Used " + from
		}
	case "Extension":
		e.text = "Used " + firstNonEmptyStr(it.Kind, "a tool")
		if strings.HasPrefix(it.Kind, "web") {
			e.text = strings.TrimSpace("Searched the web " + cleanText(it.Query, 90))
		}
	case "ImageView":
		e.text = "Looked at an image"
	default:
		e.kind = ""
	}
	if e.kind == "did" {
		e.text = cleanText(e.text, 160)
	}
	return e
}

// codexCommand is the script itself, without the shell that runs it.
func codexCommand(raw json.RawMessage) string {
	var args []string
	if json.Unmarshal(raw, &args) != nil || len(args) == 0 {
		return ""
	}
	if len(args) == 3 && strings.HasPrefix(args[1], "-") {
		return strings.Join(strings.Fields(args[2]), " ")
	}
	return strings.Join(args, " ")
}

// codexPrompt is what the user typed, without the context the app adds around it.
func codexPrompt(s string) string {
	if _, after, ok := strings.Cut(s, "## My request for Codex:"); ok {
		s = after
	}
	if s = strings.TrimSpace(s); strings.HasPrefix(s, "<") {
		return ""
	}
	return s
}

// codexThreadNames reads the titles Codex gives its threads. Later lines replace earlier ones.
func codexThreadNames(home string) map[string]string {
	names := make(map[string]string)
	for line := range strings.SplitSeq(string(readTailBytes(filepath.Join(home, "session_index.jsonl"), 1024*1024)), "\n") {
		var rec struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.ID != "" {
			names[rec.ID] = rec.Name
		}
	}
	return names
}

var codexReplyAnswer = regexp.MustCompile(`"answer"\s*:\s*"((?:[^"\\]|\\.)*)"`)

// CodexHistory retells the recent part of a Codex thread. It returns nil when sessionID isn't one.
func CodexHistory(sessionID string, limit int) []HistoryEntry {
	return readCodexHistory(codexHome(), sessionID, limit)
}

func readCodexHistory(home, sessionID string, limit int) []HistoryEntry {
	if home == "" || !codexThreadID.MatchString(sessionID) {
		return nil
	}
	hits, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "*-"+sessionID+".jsonl"))
	if len(hits) == 0 {
		return nil
	}
	var out []HistoryEntry
	for _, e := range readCodexEvents(hits[0], 2*1024*1024) {
		switch e.kind {
		case "reply":
			var answers []string
			for _, m := range codexReplyAnswer.FindAllStringSubmatch(e.text, -1) {
				var s string
				if json.Unmarshal([]byte("\""+m[1]+"\""), &s) == nil {
					answers = append(answers, s)
				}
			}
			if text := cleanText(strings.Join(answers, "\n"), 6000); text != "" {
				out = append(out, HistoryEntry{Who: "you", Text: text, At: e.at})
			}
		case "you", "agent", "question":
			who := "agent"
			if e.kind == "you" {
				who = "you"
			}
			if text := cleanText(e.text, 6000); text != "" {
				out = append(out, HistoryEntry{Who: who, Text: text, At: e.at})
			}
		case "did":
			if n := len(out); n > 0 && out[n-1].Who == "did" {
				if steps := out[n-1].Steps; steps[len(steps)-1] != e.text {
					out[n-1].Steps = append(steps, e.text)
				}
				out[n-1].At = e.at
			} else {
				out = append(out, HistoryEntry{Who: "did", Steps: []string{e.text}, At: e.at})
			}
		}
	}
	return out[max(0, len(out)-limit):]
}
