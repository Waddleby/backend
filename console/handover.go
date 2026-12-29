package console

import (
	"crypto/rand"
	"encoding/json/v2"
	"io"
	"net/http"
	"time"
)

const (
	// handoverTime covers one reload of the web app, not a walk to another computer.
	handoverTime = 20 * time.Second
	handoverSize = 1 << 20
)

// A handover carries one browser session and unsent text over the reload into
// another version of the web app. The tab keeps only the code. It works once,
// for a few seconds, and only while the session lasts. So what a browser saves
// of a closed tab opens nothing.
type handover struct {
	session, text string
	until         time.Time
}

func (c *Console) startHandover(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	var input struct {
		// Text is the app's own record of what is unsent. Never look into it.
		Text string `json:"text"`
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, handoverSize))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(data, &input, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.handovers) >= 8 {
		w.WriteHeader(429)
		return
	}
	if a.handovers == nil {
		a.handovers = map[string]handover{}
	}
	code := rand.Text()
	id := digest(code)
	a.handovers[id] = handover{bearer(r), input.Text, time.Now().Add(handoverTime)}
	time.AfterFunc(handoverTime, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.handovers, id)
	})
	_ = json.MarshalWrite(w, map[string]string{"code": code})
}

// finishHandover ends the old session. A copied tab with the same code gets
// nothing, and neither does anyone after a lock or a new password.
func (c *Console) finishHandover(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &input) {
		return
	}
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	id := digest(input.Code)
	h, ok := a.handovers[id]
	delete(a.handovers, id)
	old := a.find(h.session)
	// Words in a call keep a session open for the call only, never for a new page.
	if !ok || !h.until.After(time.Now()) || old == nil || !old.fresh() {
		w.WriteHeader(401)
		return
	}
	a.end(h.session)
	key := rand.Text()
	a.sessions[key] = &session{used: time.Now(), ended: make(chan struct{})}
	_ = json.MarshalWrite(w, map[string]string{"session": key, "text": h.text})
}
