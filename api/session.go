package api

import (
	"context"
	"net/http"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
)

// Sessions are the owner's signed-in browser tabs.
type Sessions interface {
	// WebSession checks a session, and a touch counts as use. While only a
	// call keeps it open, call names that call.
	WebSession(token string, touch bool) (open bool, call chat.CallRef)
	// Heard reports the caller's words in a call that this session started.
	Heard(token string, call chat.CallRef)
	// Ended closes as soon as the session does.
	Ended(token string) <-chan struct{}
	// Withdrawn closes when any device is removed or the password changes.
	Withdrawn() <-chan struct{}
}

type sessionKey struct{}

// callKey holds the call that alone keeps the session of a request open.
type callKey struct{}

func onlyCall(ctx context.Context) (chat.CallRef, bool) {
	c, ok := ctx.Value(callKey{}).(chat.CallRef)
	return c, ok
}

const (
	signInAgain = "sign_in_again"
	// A socket that needs more than a running call may do.
	closeSignIn = websocket.StatusCode(3003)
)

// duringCall is everything a session may do that only a call keeps open: read
// the conversation of the call and save its transcript. What such a read returns
// is limited in readPage, and which transcript is accepted in saveCall.
func duringCall(r *http.Request, call chat.CallRef) bool {
	switch r.Method + " " + r.URL.Path {
	case "POST /v1/chat/calls":
		return true
	case "GET /v1/chat":
		q, err := httpQuery(r)
		return err == nil && q.newest(call)
	}
	return false
}

func (r socketRequest) duringCall(call chat.CallRef) bool {
	if r.Method != "chat.history" {
		return false
	}
	q, err := socketQuery(r)
	return err == nil && q.newest(call)
}

func (q readQuery) newest(call chat.CallRef) bool {
	return q["scope"] == call.Conversation() && q.only("scope", "workspace", "limit")
}

// touches reports whether a request is something the owner did. A page saves
// the transcript by itself when a call ends.
func touches(r *http.Request) bool {
	return r.Method != http.MethodGet && r.URL.Path != "/v1/chat/calls"
}

func needSignIn(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_user_authentication"`)
	problem(w, http.StatusUnauthorized, signInAgain)
}

// holder is the device or browser session that started a call. The call ends
// with it.
type holder struct {
	gone  <-chan struct{}
	open  func() bool
	heard func()
}

func (s *Server) holder(ctx context.Context, offer voiceOffer) holder {
	if token, ok := ctx.Value(sessionKey{}).(string); ok {
		call := chat.CallRef{ID: offer.CallID, Chat: offer.ChatID, Topic: offer.TopicID}
		return holder{
			gone:  s.Web.Ended(token),
			open:  func() bool { open, _ := s.Web.WebSession(token, false); return open },
			heard: func() { s.Web.Heard(token, call) },
		}
	}
	revoked, _ := ctx.Value(revocationKey{}).(<-chan struct{})
	return holder{gone: revoked}
}

func (h holder) over() bool {
	select {
	case <-h.gone:
		return true
	default:
		return h.open != nil && !h.open()
	}
}
