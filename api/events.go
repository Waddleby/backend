package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
)

const browserProtocol = "waddleby.v1"

// Shutdown joins hijacked connections, which http.Server.Shutdown skips.
func (s *Server) Shutdown() {
	close(s.closing)
	s.sockets.Lock()
	defer s.sockets.Unlock()
	s.calls.Wait()
}

// accept upgrades an authenticated request. The session is empty for a device,
// which has already sent its key as a header.
func (s *Server) accept(w http.ResponseWriter, r *http.Request) (conn *websocket.Conn, session string, ok bool) {
	w.Header().Del("Content-Type")
	browser := s.Web != nil && r.Header.Get("Authorization") == "" && r.Header.Get("Sec-WebSocket-Protocol") == browserProtocol
	var opts *websocket.AcceptOptions
	if browser {
		opts = &websocket.AcceptOptions{Subprotocols: []string{browserProtocol}}
	}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return nil, "", false
	}
	if !browser {
		return conn, "", true
	}
	// Browser WebSocket constructors cannot set Authorization. Authenticate
	// the first frame before subscribing. No credential goes in a URL or cookie.
	conn.SetReadLimit(128)
	read, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer stop()
	kind, raw, err := conn.Read(read)
	session = string(raw)
	open := false
	if err == nil && kind == websocket.MessageText && session != "" {
		open, _ = s.Web.WebSession(session, false)
	}
	if !open {
		s.Metrics.Count("socket", "denied")
		_ = conn.Close(websocket.StatusPolicyViolation, "Unlock Waddleby")
		_ = conn.CloseNow()
		return nil, "", false
	}
	return conn, session, true
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	s.sockets.RLock()
	defer s.sockets.RUnlock()
	select {
	case <-s.closing:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	default:
	}
	if r.Method != http.MethodGet || r.URL.RawQuery != "" {
		problem(w, http.StatusBadRequest, "invalid_subscription")
		return
	}
	conn, session, ok := s.accept(w, r)
	if !ok {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	browser := session != ""
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	socket := s.Metrics.Begin("socket")
	outcome := "closed"
	defer func() { socket.End(outcome) }()
	conn.SetReadLimit(128 << 10)
	requests := make(chan []byte)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() {
		defer close(done)
		defer cancel()
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil || kind != websocket.MessageText {
				return
			}
			select {
			case requests <- data:
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()

	// Subscribe before ready so the initial API catch-up cannot race a commit.
	next := s.store.Watch()
	var partial <-chan struct{}
	shown := map[string]string{}
	// First snapshot includes any answer already in progress on reconnect.
	flush := time.After(0)
	revoked, _ := r.Context().Value(revocationKey{}).(<-chan struct{})
	if browser {
		revoked = s.Web.Ended(session)
	}
	var call chat.CallRef
	valid := func(touch bool) bool {
		if !browser {
			return true
		}
		var open bool
		if open, call = s.Web.WebSession(session, touch); open {
			return true
		}
		outcome = "denied"
		_ = conn.Close(websocket.StatusPolicyViolation, "Unlock Waddleby")
		return false
	}
	var leave func()
	move := func(front bool) {
		if front == (leave != nil) {
			return
		}
		if front {
			leave = s.inFront(ctx, conn)
			return
		}
		leave()
		leave = nil
	}
	defer func() { move(false) }()
	frame := []byte("ready")
	var err error
	for {
		select {
		case <-revoked:
			outcome = "denied"
			if browser {
				_ = conn.Close(websocket.StatusPolicyViolation, "Unlock Waddleby")
			}
			return
		default:
		}
		if !valid(false) {
			return
		}
		if frame != nil {
			write, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Write(write, websocket.MessageText, frame)
			cancel()
			if err != nil {
				return
			}
		}
		frame = nil
		select {
		case <-ctx.Done():
			return
		case <-s.closing:
			_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
			return
		case <-revoked:
			continue // The loop starts with the refusal.
		case request := <-requests:
			select {
			case <-revoked:
				continue
			default:
			}
			if at := string(request); at == "front" || at == "away" {
				if !valid(false) {
					return
				}
				if at == "away" && leave != nil {
					s.seen(ctx) // Until now they were here.
				}
				// A page that waits for a sign-in shows no answers.
				move(at == "front" && call.ID == "")
				continue
			}
			req, ok := decodeSocketRequest(request)
			if !ok {
				s.Metrics.Count("socket_invalid", "invalid")
				return
			}
			if !valid(req.mutation()) {
				return
			}
			switch {
			case call.ID == "":
				frame, err = s.respond(ctx, req, browser)
			case req.duringCall(call):
				frame, err = s.respond(context.WithValue(ctx, callKey{}, call), req, browser)
			default:
				frame, err = json.Marshal(socketResponse{ID: req.ID, Error: signInAgain})
			}
			if err != nil {
				return
			}
		case <-partial:
			partial = nil
			flush = time.After(40 * time.Millisecond)
		case <-flush:
			flush = nil
			if !valid(false) {
				return
			}
			frames, watch := s.preview.snapshot(shown)
			partial = watch
			for _, f := range frames {
				write, stop := context.WithTimeout(ctx, 5*time.Second)
				err := conn.Write(write, websocket.MessageText, f)
				stop()
				if err != nil {
					return
				}
			}
		case <-next:
			next = s.store.Watch()
			frame = []byte("changed")
		case <-tick.C:
			if partial != nil {
				flush = time.After(0)
			}
			if call.ID != "" {
				move(false)
			}
			frame = []byte("heartbeat")
		}
	}
}
