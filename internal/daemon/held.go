package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"

	"github.com/connorhriley/kith/internal/engine"
	"github.com/connorhriley/kith/internal/proc"
	"github.com/connorhriley/kith/internal/version"
)

// holdAsk keeps a hook's connection open until its prompt is answered, here or in the agent's own window.
func (s *Server) holdAsk(ctx context.Context, conn net.Conn, enc *json.Encoder, params json.RawMessage) {
	var a engine.SessionAsk
	if err := json.Unmarshal(params, &a); err != nil || a.SessionKey == "" {
		_ = enc.Encode(errResp(errors.New("sessionKey is required")))
		return
	}
	if a.Blocking && !s.engine.ModuleLive("fleet") {
		_ = enc.Encode(okResp(nil)) // Nobody could answer, so don't keep the client waiting.
		return
	}
	id, answer := s.engine.OpenAsk(a)
	defer s.engine.CloseAsk(id)
	hold(ctx, conn, enc, answer)
}

// holdListener keeps an idle session's connection open until the user sends it something.
func (s *Server) holdListener(ctx context.Context, conn net.Conn, enc *json.Encoder, params json.RawMessage) {
	var p engine.SessionMessage
	if err := json.Unmarshal(params, &p); err != nil || p.SessionKey == "" {
		_ = enc.Encode(errResp(errors.New("sessionKey is required")))
		return
	}
	text := s.engine.ListenForMessage(p.SessionKey)
	defer s.engine.StopListening(p.SessionKey, text)
	hold(ctx, conn, enc, text)
}

// hold sends what ch yields, or null once it closes. It gives up when the other end goes away.
func hold[T any](ctx context.Context, conn net.Conn, enc *json.Encoder, ch <-chan T) {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
	case <-gone:
	case v, ok := <-ch:
		if ok {
			_ = enc.Encode(okResp(v))
		} else {
			_ = enc.Encode(okResp(nil))
		}
	}
}

// PeerIsUser refuses a caller that runs under a coding agent, so an agent can't approve its own permission
// prompt or pass its own words off as the user's. It stops an agent that calls Kith, not a program set on
// getting around it: anything running as the user could also edit the agent's settings. kithd itself (its pid,
// or 0) passes, since it has already checked whoever it speaks for.
func PeerIsUser(conn net.Conn, kithd int) error {
	pid := peerPID(conn)
	if pid <= 0 || pid == kithd {
		return nil // The platform can't say.
	}
	return proc.CheckUserProcess(pid, filepath.Join(version.StateDir(), "Kith.app")+string(filepath.Separator))
}
