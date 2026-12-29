package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"

	"golang.org/x/crypto/argon2"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

type verifier struct {
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
}

type device struct {
	ID       string    `json:"id"`
	Platform string    `json:"platform"`
	Created  time.Time `json:"created"`
	Digest   string    `json:"digest,omitempty"`
}

// session is one signed-in browser tab. Words in a call that it started keep it
// open, but only for what that call needs. Everything else needs the owner's
// hands on this page within the last half hour.
type session struct {
	used  time.Time    // The last click, key press or sign-in.
	heard time.Time    // The last words of the caller, as the server heard them.
	call  chat.CallRef // That call.
	ended chan struct{}
}

const idle = 30 * time.Minute

func (s *session) fresh() bool { return time.Since(s.used) < idle }

type access struct {
	mu        sync.Mutex
	sessions  map[string]*session
	handovers map[string]handover // By the digest of their code.
	failures  int
	retry     time.Time
	code      string
	expires   time.Time
	devices   []device
	revoked   map[string]chan struct{}
	withdrawn chan struct{} // Closes when a device or the other sessions lose access.
}

// find returns an open session and forgets one that is over. It needs the lock.
func (a *access) find(token string) *session {
	s := a.sessions[token]
	if s == nil || s.fresh() || time.Since(s.heard) < idle {
		return s
	}
	a.end(token)
	return nil
}

// end closes the sockets and the call of a session at once. It needs the lock.
func (a *access) end(token string) {
	if s := a.sessions[token]; s != nil {
		close(s.ended)
		delete(a.sessions, token)
		maps.DeleteFunc(a.handovers, func(_ string, h handover) bool { return h.session == token })
	}
}

func (c *Console) authDir() string { return filepath.Join(c.Root, "access") }

// Only digests of paired device keys survive a restart. Session and
// enrollment secrets are transient and independent of the owner credential.
func (c *Console) LoadDevices() error {
	list, err := settings.Read[[]device](c.authDir(), "devices")
	if err != nil {
		return err
	}
	c.access.devices = list
	c.access.revoked = map[string]chan struct{}{}
	for _, d := range list {
		c.access.revoked[d.Digest] = make(chan struct{})
	}
	return nil
}
func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func (c *Console) Device(token string) <-chan struct{} {
	if len(token) != 64 {
		return nil
	}
	c.access.mu.Lock()
	defer c.access.mu.Unlock()
	return c.access.revoked[digest(token)]
}
func secret(n int) []byte {
	raw := make([]byte, n)
	rand.Read(raw)
	return raw
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(data, v, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return false
	}
	return true
}

func validPassword(password string) bool {
	return utf8.RuneCountInString(password) >= 8 && len(password) <= 512 && strings.TrimSpace(password) != ""
}

func passwordHash(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 32*1024, 1, 32)
}

func (a *access) failedLogin() {
	a.failures++
	if a.failures >= 5 {
		a.retry = time.Now().Add(time.Second << min(a.failures-5, 6))
	}
}

func (c *Console) changePassword(w http.ResponseWriter, r *http.Request) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	var input struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if !decode(w, r, &input) {
		return
	}
	a := &c.access
	if time.Now().Before(a.retry) {
		w.WriteHeader(429)
		return
	}
	if !validPassword(input.Password) || input.Password == input.Current {
		w.WriteHeader(422)
		return
	}
	stored, err := settings.Read[verifier](c.authDir(), "password")
	if err != nil || len(stored.Salt) != 16 || len(stored.Hash) != 32 {
		w.WriteHeader(503)
		return
	}
	if subtle.ConstantTimeCompare(stored.Hash, passwordHash(input.Current, stored.Salt)) != 1 {
		a.failedLogin()
		w.WriteHeader(403)
		return
	}
	salt := secret(16)
	next := verifier{salt, passwordHash(input.Password, salt)}
	a.mu.Lock()
	defer a.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	current := a.find(token)
	if current == nil || !current.fresh() {
		w.WriteHeader(401)
		return
	}
	if settings.Save(c.authDir(), "password", next) != nil {
		w.WriteHeader(503)
		return
	}
	a.failures = 0
	a.code = ""
	for other := range a.sessions {
		if other != token {
			a.end(other)
		}
	}
	clear(a.handovers)
	current.used = time.Now()
	a.withdraw()
	w.WriteHeader(204)
}

func (c *Console) login(w http.ResponseWriter, r *http.Request) {
	a := &c.access
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	stored, err := settings.Read[verifier](c.authDir(), "password")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if r.Method == "GET" {
		create := len(stored.Hash) == 0
		hatched := false
		if !create && c.Store != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
			defer cancel()
			// A failed artwork lookup must never block authentication.
			hatched, _ = c.Store.Hatched(ctx)
		}
		_ = json.MarshalWrite(w, map[string]any{"create": create, "hatched": hatched, "passkey": c.passkeyStatus(r), "contract": chat.Contract, "oldestClient": chat.OldestClient})
		return
	}
	var input struct {
		Password  string `json:"password"`
		Bootstrap string `json:"bootstrap,omitempty"`
	}
	if !decode(w, r, &input) {
		return
	}
	if time.Now().Before(a.retry) {
		w.WriteHeader(429)
		return
	}
	if !validPassword(input.Password) {
		w.WriteHeader(422)
		return
	}

	valid := false
	if len(stored.Hash) == 0 {
		if time.Now().Before(c.enrollUntil) && input.Password != input.Bootstrap && subtle.ConstantTimeCompare([]byte(c.enrollment), []byte(digest(input.Bootstrap))) == 1 {
			salt := secret(16)
			if settings.Save(c.authDir(), "password", verifier{salt, passwordHash(input.Password, salt)}) != nil {
				w.WriteHeader(503)
				return
			}
			c.enrollment = ""
			valid = true
		}
	} else if input.Bootstrap == "" && len(stored.Salt) == 16 {
		valid = subtle.ConstantTimeCompare(stored.Hash, passwordHash(input.Password, stored.Salt)) == 1
	}
	if !valid {
		a.failedLogin()
		w.WriteHeader(401)
		return
	}
	a.failures = 0
	c.issueSession(w, r)
}

// issueSession answers a successful sign-in. A tab that is still open keeps its
// session, so signing in again does not end its call.
func (c *Console) issueSession(w http.ResponseWriter, r *http.Request) {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	key := bearer(r)
	if s := a.find(key); s != nil {
		s.used = time.Now()
		_ = json.MarshalWrite(w, map[string]string{"session": key})
		return
	}
	if a.sessions == nil {
		a.sessions = map[string]*session{}
	}
	for id := range a.sessions {
		a.find(id)
	}
	if len(a.sessions) >= 32 {
		w.WriteHeader(429)
		return
	}
	key = rand.Text()
	a.sessions[key] = &session{used: time.Now(), ended: make(chan struct{})}
	_ = json.MarshalWrite(w, map[string]string{"session": key})
}

// WebSession checks the session of a browser chat, which it shares with
// settings. Passive synchronization must not extend an unattended session, so
// only a touch does. While nothing but a call keeps the session open, call
// names it, and no touch counts until the owner signs in again.
func (c *Console) WebSession(token string, touch bool) (open bool, call chat.CallRef) {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.find(token)
	switch {
	case s == nil:
		return false, chat.CallRef{}
	case !s.fresh():
		return true, s.call
	case touch:
		s.used = time.Now()
	}
	return true, chat.CallRef{}
}

// Heard counts the owner's words in a running call as use of the session that
// started it. It never revives a session that is over.
func (c *Console) Heard(token string, call chat.CallRef) {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.find(token); s != nil && call.ID != "" {
		s.heard, s.call = time.Now(), call
	}
}

// Ended closes when the session does.
func (c *Console) Ended(token string) <-chan struct{} {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.find(token); s != nil {
		return s.ended
	}
	over := make(chan struct{})
	close(over)
	return over
}

// Withdrawn closes when the owner next removes a device or changes the
// password. A call from before a restart does not know which device it is on.
func (c *Console) Withdrawn() <-chan struct{} {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.withdrawn == nil {
		a.withdrawn = make(chan struct{})
	}
	return a.withdrawn
}

// withdraw needs the lock.
func (a *access) withdraw() {
	if a.withdrawn != nil {
		close(a.withdrawn)
		a.withdrawn = nil
	}
}

func bearer(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		return ""
	}
	return token
}

// signInFirst refuses everything in settings to a session that only a call
// keeps open, except signing in again and signing out.
func (c *Console) signInFirst(r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/settings/login", "POST /v1/settings/login", "POST /v1/settings/passkey/login", "POST /v1/settings/passkey/verify", "DELETE /v1/settings/devices":
		return false
	}
	_, call := c.WebSession(bearer(r), false)
	return call.ID != ""
}

func (c *Console) authorized(r *http.Request, logout bool) bool {
	token := bearer(r)
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.find(token)
	if s == nil {
		return false
	}
	if logout {
		a.end(token)
		return true
	}
	if !s.fresh() {
		return false
	}
	// Open lists read settings by themselves. The page reports clicks and key
	// presses by reading the devices.
	if r.Method != "GET" || r.URL.Path == "/v1/settings/devices" {
		s.used = time.Now()
	}
	return true
}
func (c *Console) accessRoute(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, r.Method == "DELETE") {
		w.WriteHeader(401)
		return
	}
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	switch r.Method {
	case "DELETE":
		a.code = ""
		w.WriteHeader(204)
	case "GET":
		list := slices.Clone(a.devices)
		for i := range list {
			list[i].Digest = ""
		}
		_ = json.MarshalWrite(w, list)
	case "POST":
		var input struct {
			Action string `json:"action"`
			Origin string `json:"origin,omitempty"`
			ID     string `json:"id,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		switch input.Action {
		case "issue":
			if len(a.devices) >= 32 {
				w.WriteHeader(409)
				return
			}
			u, err := url.Parse(input.Origin)
			if err != nil || len(input.Origin) > 512 || u.Hostname() == "" || u.User != nil || input.Origin != u.Scheme+"://"+u.Host || strings.Contains(input.Origin, "|") || u.Scheme != "https" && (u.Scheme != "http" || !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname())) {
				w.WriteHeader(422)
				return
			}
			code := rand.Text()
			png, err := qrcode.Encode("WB1|"+input.Origin+"|"+code, qrcode.Medium, 512)
			if err != nil {
				w.WriteHeader(422)
				return
			}
			a.code = code
			a.expires = time.Now().Add(5 * time.Minute)
			_ = json.MarshalWrite(w, map[string]any{"code": a.code, "expires": a.expires, "qr": png})
		case "cancel":
			if input.ID == a.code {
				a.code = ""
			}
			w.WriteHeader(204)
		case "revoke":
			i := slices.IndexFunc(a.devices, func(d device) bool { return d.ID == input.ID })
			if i == -1 {
				w.WriteHeader(404)
				return
			}
			d := a.devices[i]
			next := slices.Delete(slices.Clone(a.devices), i, i+1)
			if settings.Save(c.authDir(), "devices", next) != nil {
				w.WriteHeader(503)
				return
			}
			a.devices = next
			close(a.revoked[d.Digest])
			delete(a.revoked, d.Digest)
			a.withdraw()
			w.WriteHeader(204)
		default:
			w.WriteHeader(400)
		}
	default:
		w.WriteHeader(405)
	}
}

func (c *Console) pair(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Waddleby-Contract") != "v1" {
		w.WriteHeader(412)
		return
	}
	var in struct {
		Code     string `json:"code"`
		Platform string `json:"platform"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !slices.Contains([]string{"Mac", "iPad", "iPhone"}, in.Platform) {
		w.WriteHeader(400)
		return
	}
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code == "" || time.Now().After(a.expires) || subtle.ConstantTimeCompare([]byte(in.Code), []byte(a.code)) != 1 {
		w.WriteHeader(401)
		return
	}
	key := hex.EncodeToString(secret(32))
	d := device{ID: rand.Text(), Platform: in.Platform, Created: time.Now().UTC(), Digest: digest(key)}
	next := append(slices.Clone(a.devices), d)
	if settings.Save(c.authDir(), "devices", next) != nil {
		w.WriteHeader(503)
		return
	}
	a.devices = next
	a.revoked[d.Digest] = make(chan struct{})
	a.code = ""
	_ = json.MarshalWrite(w, map[string]string{"token": key})
}
