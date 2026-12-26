package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json/v2"
	"io"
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
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/settings"
)

type verifier struct {
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
}

type device struct {
	ID       string    `json:"id"`
	Platform string    `json:"platform"`
	Name     string    `json:"name,omitempty"`
	Created  time.Time `json:"created"`
	Digest   string    `json:"digest,omitempty"`
}

type access struct {
	mu       sync.Mutex
	sessions map[string]time.Time
	failures int
	retry    time.Time
	code     string
	expires  time.Time
	devices  []device
	revoked  map[string]chan struct{}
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
	if !a.sessions[token].After(time.Now()) {
		w.WriteHeader(401)
		return
	}
	if settings.Save(c.authDir(), "password", next) != nil {
		w.WriteHeader(503)
		return
	}
	a.failures = 0
	a.code = ""
	clear(a.sessions)
	a.sessions[token] = time.Now().Add(30 * time.Minute)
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
		_ = json.MarshalWrite(w, map[string]any{"create": create, "hatched": hatched, "passkey": c.passkeyStatus(r)})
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
	c.issueSession(w)
}
func (c *Console) issueSession(w http.ResponseWriter) {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions == nil {
		a.sessions = map[string]time.Time{}
	}
	for id, t := range a.sessions {
		if time.Now().After(t) {
			delete(a.sessions, id)
		}
	}
	if len(a.sessions) >= 32 {
		w.WriteHeader(429)
		return
	}
	key := rand.Text()
	a.sessions[key] = time.Now().Add(30 * time.Minute)
	_ = json.MarshalWrite(w, map[string]string{"session": key})
}

// Browser chat uses the same short-lived owner session as settings. Passive
// synchronization must not extend an unattended session.
func (c *Console) WebSession(token string, touch bool) bool {
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessions[token].After(time.Now()) {
		delete(a.sessions, token)
		return false
	}
	if touch {
		a.sessions[token] = time.Now().Add(30 * time.Minute)
	}
	return true
}

func (c *Console) authorized(r *http.Request, logout bool) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		return false
	}
	a := &c.access
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessions[token].After(time.Now()) {
		delete(a.sessions, token)
		return false
	}
	if logout {
		delete(a.sessions, token)
	} else {
		a.sessions[token] = time.Now().Add(30 * time.Minute)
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
			Name   string `json:"name,omitempty"`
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
		case "rename":
			i := slices.IndexFunc(a.devices, func(d device) bool { return d.ID == input.ID })
			if i == -1 {
				w.WriteHeader(404)
				return
			}
			if !deviceName(input.Name) {
				w.WriteHeader(422)
				return
			}
			next := slices.Clone(a.devices)
			next[i].Name = strings.TrimSpace(input.Name)
			if settings.Save(c.authDir(), "devices", next) != nil {
				w.WriteHeader(503)
				return
			}
			a.devices = next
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
			w.WriteHeader(204)
		default:
			w.WriteHeader(400)
		}
	default:
		w.WriteHeader(405)
	}
}

// A name only helps the owner recognize a device. Without one, clients show
// the platform.
func deviceName(name string) bool { return agenttools.Text(name, 64) }

func (c *Console) pair(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Waddleby-Contract") != "v1" {
		w.WriteHeader(412)
		return
	}
	var in struct {
		Code     string `json:"code"`
		Platform string `json:"platform"`
		Name     string `json:"name,omitempty"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !slices.Contains([]string{"Mac", "iPad", "iPhone"}, in.Platform) || in.Name != "" && !deviceName(in.Name) {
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
	d := device{ID: rand.Text(), Platform: in.Platform, Name: strings.TrimSpace(in.Name), Created: time.Now().UTC(), Digest: digest(key)}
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
