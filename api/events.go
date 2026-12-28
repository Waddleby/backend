package api

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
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
	browser := s.WebSession != nil && r.Header.Get("Authorization") == "" && r.Header.Get("Sec-WebSocket-Protocol") == browserProtocol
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
	if err != nil || kind != websocket.MessageText || session == "" || !s.WebSession(session, false) {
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
	valid := func(touch bool) bool {
		if !browser || s.WebSession(session, touch) {
			return true
		}
		outcome = "denied"
		_ = conn.Close(websocket.StatusPolicyViolation, "Unlock Waddleby")
		return false
	}
	frame := []byte("ready")
	var err error
	for {
		select {
		case <-revoked:
			outcome = "denied"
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
			outcome = "denied"
			return
		case request := <-requests:
			select {
			case <-revoked:
				outcome = "denied"
				return
			default:
			}
			req, ok := decodeSocketRequest(request)
			if !ok {
				s.Metrics.Count("socket_invalid", "invalid")
				return
			}
			if !valid(req.mutation()) {
				return
			}
			frame, err = s.respond(ctx, req, browser)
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
			frame = []byte("heartbeat")
		}
	}
}
