package daemon

import "encoding/json"

// Request is a newline-delimited JSON-RPC frame sent over kithd.sock.
type Request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is a newline-delimited JSON-RPC reply sent over kithd.sock.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// PingResult identifies the running daemon version, protocol, and additive capabilities.
type PingResult struct {
	Version        string   `json:"version"`
	DaemonProtocol int      `json:"daemonProtocol"`
	Capabilities   []string `json:"capabilities,omitempty"`
	PID            int      `json:"pid"`
	DBPath         string   `json:"dbPath"`
	StartedAt      int64    `json:"startedAt"`
}
