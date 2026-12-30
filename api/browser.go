package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/browser"
	"waddleby.local/waddleby/browser/remote"
	"waddleby.local/waddleby/chat"
)

// liveBrowser is the optional browser service. The API checks who the owner is
// and passes messages on unread.
type liveBrowser struct {
	url, token string
	form       *remote.Client
}

// EnableBrowser takes the address of the browser service, such as http://browser-control:9400.
func (s *Server) EnableBrowser(address, token string) {
	s.browser = &liveBrowser{url: strings.TrimSuffix(address, "/") + "/v1/live", token: token, form: remote.New(address, token)}
}

func (s *Server) browserStatus(w http.ResponseWriter, _ *http.Request) {
	_ = json.MarshalWrite(w, map[string]bool{"enabled": s.browser != nil})
}

// browserForm passes on what the owner entered for a website. It is never
// stored, logged or part of a reply, and this is the only way it takes.
func (s *Server) browserForm(w http.ResponseWriter, r *http.Request) {
	if s.browser == nil {
		problem(w, http.StatusNotFound, "browser_disabled")
		return
	}
	body, ok := readLimited(w, r, "invalid_form", 64<<10)
	if !ok {
		return
	}
	var in struct {
		Form   string         `json:"form"`
		Values jsontext.Value `json:"values"`
	}
	if json.Unmarshal(body, &in, json.RejectUnknownMembers(true)) != nil || in.Values.Kind() != '{' {
		problem(w, 422, "invalid_form")
		return
	}
	run := r.PathValue("id")
	if err := s.store.ClaimForm(r.Context(), run, in.Form); err != nil {
		respond(w, nil, err)
		return
	}
	// A page can take longer than other requests.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(80 * time.Second))
	// From here on it has to end, also if the owner's connection is lost.
	ctx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 75*time.Second)
	defer stop()
	sent, err := s.browser.form.Send(ctx, run, in.Form, in.Values)
	if err != nil {
		sent = remote.Sent{State: "unsure"}
	}
	if err := s.store.FinishForm(ctx, run, sent); err != nil && !errors.Is(err, chat.ErrWorkChanged) {
		s.Metrics.Warn("browser", err)
	}
	reply := map[string]string{"state": sent.State}
	if sent.State == "problem" {
		reply["message"] = sent.Message
	}
	_ = json.MarshalWrite(w, reply)
}

const (
	browserSocket = "/v1/chat/browser/socket"
	// Pictures of a page are far below this. Text the owner pastes has its own limit.
	browserFrame = 8 << 20
	browserInput = 128 << 10
)

func (s *Server) browserLive(w http.ResponseWriter, r *http.Request) {
	s.sockets.RLock()
	defer s.sockets.RUnlock()
	select {
	case <-s.closing:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	default:
	}
	if s.browser == nil {
		problem(w, http.StatusNotFound, "browser_disabled")
		return
	}
	conn, session, ok := s.accept(w, r)
	if !ok {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	revoked, _ := r.Context().Value(revocationKey{}).(<-chan struct{})
	if session != "" {
		revoked = s.Web.Ended(session)
	}
	// Watching alone never extends a session, just as in a chat. The sites
	// here are signed in, so a call alone does not keep them open either.
	allowed := func() bool {
		if session == "" {
			return true
		}
		open, call := s.Web.WebSession(session, false)
		switch {
		case !open:
			_ = conn.Close(websocket.StatusPolicyViolation, "Unlock Waddleby")
		case call.ID != "":
			_ = conn.Close(closeSignIn, "Sign in again")
		default:
			return true
		}
		return false
	}
	if !allowed() {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	dial, stop := context.WithTimeout(ctx, 10*time.Second)
	up, _, err := websocket.Dial(dial, s.browser.url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + s.browser.token}}})
	stop()
	if err != nil {
		s.Metrics.Count("browser", "unavailable")
		_ = conn.Close(websocket.StatusTryAgainLater, "The browser is not running")
		return
	}
	defer func() { _ = up.CloseNow() }()
	span := s.Metrics.Begin("browser")
	outcome := "closed"
	defer func() { span.End(outcome) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		browser.Pipe(ctx, conn, up, browserInput, browserFrame)
	}()
	defer func() { cancel(); <-done }()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-s.closing:
			outcome = "shutdown"
			_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
			return
		case <-revoked:
			outcome = "denied"
			allowed()
			return
		case <-tick.C:
			if !allowed() {
				outcome = "denied"
				return
			}
		}
	}
}
