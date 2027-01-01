package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/version"
)

// Server implements a thin MCP stdio JSON-RPC 2.0 server backed by kithd.
// Exposes the clean 6-tool compact surface only.
type Server struct {
	defaultRepo string
	client      *daemon.Client
	sessions    map[string]string // repoDir -> sessionID owned by this stdio connection
}

// NewServer creates a compact MCP server talking to sockPath (or default kithd.sock).
func NewServer(defaultRepo, sockPath string) *Server {
	if defaultRepo == "" {
		defaultRepo, _ = os.Getwd()
	}
	return &Server{
		defaultRepo: defaultRepo,
		client:      daemon.NewClient(sockPath),
		sessions:    make(map[string]string),
	}
}

func canonicalRepoKey(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// Cleanup releases any active sessions owned by this MCP stdio connection on EOF/exit.
func (s *Server) Cleanup() {
	for repoDir, sid := range s.sessions {
		if sid == "" {
			continue
		}
		var ignored map[string]any
		_ = s.client.Call("session.clear", map[string]string{
			"repoDir": repoDir,
			"target":  sid,
		}, &ignored)
	}
	clear(s.sessions)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio serves JSON-RPC 2.0 newline-delimited frames until EOF and cleans up active sessions on exit.
func (s *Server) ServeStdio(r io.Reader, w io.Writer) error {
	defer s.Cleanup()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		// Notifications have no ID and expect no reply.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		resp := s.handle(req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func (s *Server) handle(req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		proto := p.ProtocolVersion
		if proto == "" {
			proto = "2024-11-05"
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]string{
					"name":    "kith",
					"version": version.Version,
				},
				"instructions": "Local multi-agent coordination. Call kith_brief before editing, kith_work to declare a task, kith_claim for file/glob locks, kith_handoff to leave context, and kith_finish (with optional commitMessage) when done.",
			},
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": compactToolDefinitions()},
		}

	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid tool call params"}}
		}
		out, isErr := s.callTool(p.Name, p.Arguments)
		raw, _ := json.MarshalIndent(out, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]string{
					{"type": "text", "text": string(raw)},
				},
				"isError": isErr,
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) callTool(name string, args map[string]any) (any, bool) {
	if args == nil {
		args = map[string]any{}
	}
	repoDir := strArg(args, "repo")
	if repoDir == "" {
		repoDir = s.defaultRepo
	}
	repoKey := canonicalRepoKey(repoDir)
	sessID := strArg(args, "sessionId")
	if sessID == "" {
		sessID = s.sessions[repoKey]
	}

	switch name {
	case "kith_brief":
		var ws engine.WorkspaceStatus
		if err := s.client.Call("status", map[string]string{"targetDir": repoDir}, &ws); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		return ws, false

	case "kith_work":
		req := engine.BeginWorkRequest{
			RepoDir:         repoDir,
			SessionID:       sessID,
			Client:          "mcp",
			PID:             proc.ResolveOwnerPID(),
			Title:           strArg(args, "title"),
			IntentSummary:   strArg(args, "intentSummary"),
			ScopeGlobs:      strSliceArg(args, "scopeGlobs"),
			IsolateWorktree: boolArg(args, "isolateWorktree"),
		}
		var res engine.BeginWorkResponse
		if err := s.client.Call("work.begin", req, &res); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		if res.SessionID != "" {
			s.sessions[repoKey] = res.SessionID
		}
		return res, !res.OK

	case "kith_claim":
		req := engine.ClaimRequest{
			RepoDir:   repoDir,
			SessionID: sessID,
			Client:    "mcp",
			PID:       proc.ResolveOwnerPID(),
			Patterns:  strSliceArg(args, "patterns"),
			Reason:    strArg(args, "reason"),
			Release:   boolArg(args, "release"),
		}
		var res engine.ClaimResponse
		if err := s.client.Call("claim", req, &res); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		if res.SessionID != "" {
			s.sessions[repoKey] = res.SessionID
		}
		return res, !res.OK

	case "kith_handoff":
		req := engine.HandoffRequest{
			RepoDir:     repoDir,
			SessionID:   sessID,
			Client:      "mcp",
			TaskID:      strArg(args, "taskId"),
			Kind:        strArg(args, "kind"),
			Summary:     strArg(args, "summary"),
			Files:       strSliceArg(args, "files"),
			ReleaseTask: boolArg(args, "releaseTask"),
		}
		var res map[string]any
		if err := s.client.Call("handoff.write", req, &res); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		return res, false

	case "kith_finish":
		if sessID == "" {
			return map[string]any{"ok": false, "error": "sessionId is required (call kith_work first or pass sessionId)"}, true
		}
		req := engine.FinishWorkRequest{
			RepoDir:       repoDir,
			SessionID:     sessID,
			Summary:       strArg(args, "summary"),
			CommitMessage: strArg(args, "commitMessage"),
			CommitFiles:   strSliceArg(args, "commitFiles"),
			Abandon:       boolArg(args, "abandon"),
		}
		var res engine.FinishWorkResponse
		if err := s.client.Call("work.finish", req, &res); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		if res.OK && sessID == s.sessions[repoKey] {
			delete(s.sessions, repoKey)
		}
		return res, !res.OK

	case "kith_resource":
		// Leases need an owner even before kith_work, or two agents would share one.
		owner := sessID
		if owner == "" {
			owner = fmt.Sprintf("mcp-conn-%d", os.Getpid())
		}
		req := engine.ResourceRequest{
			RepoDir:    repoDir,
			SessionID:  owner,
			Action:     strArg(args, "action"),
			Name:       strArg(args, "name"),
			Token:      strArg(args, "token"),
			BasePort:   intArg(args, "basePort"),
			TTLSeconds: intArg(args, "ttlSeconds"),
		}
		var res engine.ResourceResponse
		if err := s.client.Call("resource", req, &res); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		isErr := !res.OK
		if (req.Action == "acquire_mutex" || req.Action == "acquire_port") && !res.Acquired {
			isErr = true
		}
		return res, isErr

	default:
		return map[string]any{"ok": false, "error": fmt.Sprintf("unknown tool: %s", name)}, true
	}
}

func compactToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "kith_brief",
			"description": "Read active sessions, file/scope claims, tasks, and recent handoffs for a repository or multi-repo workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo": map[string]any{"type": "string", "description": "Optional repository or parent workspace directory (defaults to MCP working directory)."},
				},
			},
		},
		{
			"name":        "kith_work",
			"description": "Register a session and declare a task. Only explicitly provided scopeGlobs are locked (default empty).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"title"},
				"properties": map[string]any{
					"repo":            map[string]any{"type": "string", "description": "Repository directory (defaults to MCP working directory)."},
					"sessionId":       map[string]any{"type": "string", "description": "Existing session ID to reuse (optional; auto-generated if omitted)."},
					"title":           map[string]any{"type": "string", "description": "Short human-readable task title shown to peer agents and UIs."},
					"intentSummary":   map[string]any{"type": "string", "description": "Optional summary of planned changes to help peers avoid duplicate work."},
					"scopeGlobs":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional file paths, globs, directories, or symbol:<file>#<name> claims to lock immediately."},
					"isolateWorktree": map[string]any{"type": "boolean", "description": "Create an isolated Git worktree for this session (honored even when the repo defaults to main mode)."},
				},
			},
		},
		{
			"name":        "kith_claim",
			"description": "Acquire or release exclusive file, glob, or symbol claims. Omit patterns with release=true to release all claims for the session.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo":      map[string]any{"type": "string", "description": "Repository directory (defaults to MCP working directory)."},
					"sessionId": map[string]any{"type": "string", "description": "Session ID owning the claims (defaults to this MCP connection's session)."},
					"patterns":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Repo-relative paths, globs, directories, `file:<literal>`, or `symbol:<file>#<name>` patterns. Empty array with release=true releases all claims."},
					"reason":    map[string]any{"type": "string", "description": "Optional reason shown to peers if a claim conflict occurs."},
					"release":   map[string]any{"type": "boolean", "description": "Set true to release the matching claims instead of acquiring them."},
				},
			},
		},
		{
			"name":        "kith_handoff",
			"description": "Record a structured handoff note for the next agent (progress, blocked, done, or abandoned).",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"summary"},
				"properties": map[string]any{
					"repo":        map[string]any{"type": "string", "description": "Repository directory (defaults to MCP working directory)."},
					"sessionId":   map[string]any{"type": "string", "description": "Session ID authoring the handoff (defaults to this MCP connection's session)."},
					"taskId":      map[string]any{"type": "string", "description": "Optional task ID to attach this handoff to (defaults to session's active task)."},
					"kind":        map[string]any{"type": "string", "enum": []string{"progress", "blocked", "done", "abandoned"}, "description": "Handoff status kind (defaults to `progress`)."},
					"summary":     map[string]any{"type": "string", "description": "Concise summary of what was done, what remains, or what is blocked."},
					"files":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of relevant files (defaults to files recently touched by this session)."},
					"releaseTask": map[string]any{"type": "boolean", "description": "Set true to return the active task to the queue and release its scope locks."},
				},
			},
		},
		{
			"name":        "kith_finish",
			"description": "Finish or abandon a session, optionally creating a safe scoped Git commit, writing a handoff, and releasing all claims.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo":          map[string]any{"type": "string", "description": "Repository directory (defaults to MCP working directory)."},
					"sessionId":     map[string]any{"type": "string", "description": "Session ID to finish (defaults to this MCP connection's session from kith_work)."},
					"summary":       map[string]any{"type": "string", "description": "Optional completion or abandonment handoff summary."},
					"commitMessage": map[string]any{"type": "string", "description": "Optional commit message to create a safe scoped Git commit before releasing locks."},
					"commitFiles":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional file list for the scoped commit (defaults to files locked or touched by this session)."},
					"abandon":       map[string]any{"type": "boolean", "description": "Set true to mark the session abandoned and requeue its active task without committing."},
				},
			},
		},
		{
			"name":        "kith_resource",
			"description": "Acquire, release, or list shared command mutexes and collision-free localhost TCP ports.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"repo":       map[string]any{"type": "string", "description": "Repository directory (defaults to MCP working directory)."},
					"sessionId":  map[string]any{"type": "string", "description": "Lease owner session ID (defaults to this MCP connection's session)."},
					"action":     map[string]any{"type": "string", "enum": []string{"acquire_mutex", "release_mutex", "acquire_port", "release_port", "list"}, "description": "Resource operation to perform."},
					"name":       map[string]any{"type": "string", "description": "Mutex name or service name (required for acquire_mutex/release_mutex; defaults to `default` for ports)."},
					"token":      map[string]any{"type": "string", "description": "Lease token returned by acquire_mutex for renewal or release."},
					"basePort":   map[string]any{"type": "integer", "description": "Starting localhost TCP port for acquire_port (defaults to 3100)."},
					"ttlSeconds": map[string]any{"type": "integer", "description": "Lease duration in seconds (1-3600, defaults to 300)."},
				},
			},
		},
	}
}

func strArg(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func boolArg(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	b, _ := v.(bool)
	return b
}

func intArg(m map[string]any, key string) int {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}

func strSliceArg(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}
