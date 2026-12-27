// Package console serves the opt-in, same-origin owner settings client.
// Its installation token is independent of device pairing.
package console

import (
	"bytes"
	"context"
	"encoding/hex"
	"strings"
	"time"

	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net/http"

	"slices"
	"sync"

	web "github.com/Waddleby/app-web"
	wa "github.com/go-webauthn/webauthn/webauthn"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

type Store interface {
	Hatched(context.Context) (bool, error)
	SetupStage(context.Context) (string, error)
	WorkPattern(context.Context) (*chat.WorkPattern, error)
	Linked(context.Context) (*chat.Linked, error)
	History(context.Context, chat.Window) (chat.Page, error)
	ChangeWork(context.Context, []byte) (chat.Page, error)
	ChangeMemory(context.Context, []byte) (chat.Page, error)
}

// Integrations is available only after the API authenticates the owner or
// device. OAuth callbacks and signed webhooks carry their own credentials.
type Integrations interface {
	http.Handler
	Groups(context.Context) (jsontext.Value, error)
	FirstReview(context.Context) (map[string]string, error)
}

type Console struct {
	Integrations Integrations
	Plan         func(context.Context, string) string
	planState    string
	SkillsDir    string
	Zone         string
	access       access
	loginMu      sync.Mutex
	Root         string
	enrollment   string
	enrollUntil  time.Time
	passkey      *wa.WebAuthn
	origin       string
	challenges   map[string]ceremony
	Store        Store
}

func (c *Console) Mount(mux *http.ServeMux) {
	site := web.Files()
	files := http.FileServerFS(site)
	secure := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.URL.Path == "/v1/pair" || strings.HasPrefix(r.URL.Path, "/v1/settings") {
				w.Header().Set("Content-Type", "application/json")
			}
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
			h.ServeHTTP(w, r)
		})
	}
	mux.Handle("GET /{$}", secure(files))
	mux.Handle("GET /artifact.html", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'; form-action 'none'; base-uri 'none'")
		files.ServeHTTP(w, r)
	})))
	// Apple's map runs its own script. The client puts this frame in a sandbox,
	// so the script reaches neither the page nor its session.
	if _, err := fs.Stat(site, "map.html"); err == nil {
		mux.Handle("GET /map.html", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' https://cdn.apple-mapkit.com; style-src 'unsafe-inline'; img-src data: blob: https://*.apple-mapkit.com; font-src https://*.apple-mapkit.com; connect-src https://*.apple-mapkit.com https://*.apple.com; worker-src blob:; frame-ancestors 'self'; form-action 'none'; base-uri 'none'")
			files.ServeHTTP(w, r)
		})))
	}
	bird, _ := fs.ReadFile(site, "pip.svg")
	mux.Handle("GET /avatar/{hex}", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		color := r.PathValue("hex")
		if _, err := hex.DecodeString(color); len(color) != 6 || err != nil {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(bytes.Replace(bird, []byte("#0038EE"), []byte("#"+color), 1))
	})))
	// Register each file, so the bundle can neither list a directory nor
	// shadow an API route.
	_ = fs.WalkDir(site, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || slices.Contains([]string{"index.html", "artifact.html", "map.html", "contract.json"}, name) {
			return err
		}
		if !strings.HasPrefix(name, "assets/") {
			mux.Handle("GET /"+name, secure(files))
			return nil
		}
		mux.Handle("GET /"+name, secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// These names contain a hash of the content.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			files.ServeHTTP(w, r)
		})))
		return nil
	})
	for _, route := range []struct {
		pattern string
		handler http.HandlerFunc
	}{
		{"POST /v1/settings/password", c.changePassword},
		{"GET /v1/settings/skills", c.skills}, {"GET /v1/settings/login", c.login}, {"POST /v1/settings/login", c.login}, {"/v1/settings/devices", c.accessRoute}, {"POST /v1/pair", c.pair},
	} {
		mux.Handle(route.pattern, secure(route.handler))
	}
	mux.Handle("GET /v1/settings/setup", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.authorized(r, false) {
			w.WriteHeader(401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		stage, err := c.Store.SetupStage(ctx)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		_ = json.MarshalWrite(w, map[string]string{"stage": stage})
	})))
	mux.Handle("GET /v1/settings/passkeys", secure(http.HandlerFunc(c.listPasskeys)))
	mux.Handle("POST /v1/settings/passkey/{action}", secure(http.HandlerFunc(c.passkeys)))
	mux.Handle("GET /v1/settings/plan", secure(http.HandlerFunc(c.planLogin)))
	mux.Handle("POST /v1/settings/plan", secure(http.HandlerFunc(c.planLogin)))
	mux.Handle("GET "+planCallback, secure(http.HandlerFunc(c.finishPlan)))
	mux.Handle("/v1/settings", secure(http.HandlerFunc(c.serve)))
	mux.Handle("POST /v1/settings/journeys", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.authorized(r, false) {
			c.forward(w, r)
			return
		}
		c.deviceRoute(w, r)
	})))
	for _, pattern := range []string{"POST /v1/settings/people", "POST /v1/settings/home", "POST /v1/settings/coding", "/v1/settings/discord/login", "/v1/settings/gateway", "GET /v1/settings/map"} {
		mux.Handle(pattern, secure(http.HandlerFunc(c.accountRoute)))
	}
	for _, pattern := range []string{"POST /v1/settings/review", "POST /v1/settings/meet"} {
		mux.Handle(pattern, secure(http.HandlerFunc(c.deviceRoute)))
	}
	for _, pattern := range []string{"POST /v1/hooks/{id}/{key}", "GET /oauth/slack/callback", "GET /oauth/notion/callback", "GET /oauth/t3code/callback", "GET /oauth/google/callback"} {
		mux.Handle(pattern, secure(http.HandlerFunc(c.forward)))
	}
}

func (c *Console) forward(w http.ResponseWriter, r *http.Request) {
	if c.Integrations == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	c.Integrations.ServeHTTP(w, r)
}
func (c *Console) accountRoute(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	c.forward(w, r)
}
func (c *Console) deviceRoute(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	revoked := c.Device(token)
	if !ok || len(r.Header.Values("Authorization")) != 1 || revoked == nil {
		w.WriteHeader(401)
		return
	}
	if r.Header.Get("X-Waddleby-Contract") != "v1" {
		if r.URL.Path == "/v1/settings/meet" {
			w.WriteHeader(401)
		} else {
			w.WriteHeader(412)
		}
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-revoked:
			cancel()
		case <-ctx.Done():
		}
	}()
	c.forward(w, r.WithContext(ctx))
}

type panel struct {
	Linked      *chat.Linked      `json:"linked,omitempty"`
	Pattern     *chat.WorkPattern `json:"pattern,omitempty"`
	Connections []chat.Connection `json:"connections"`
	Morning     *chat.BriefPlan   `json:"morning,omitempty"`
	Zone        string            `json:"timezone"`
	Attention   chat.Attention    `json:"attention"`
	ChatID      string            `json:"chatId"`
	Identity    chat.Identity     `json:"identity"`
	Version     int64             `json:"version"`
	Notes       []chat.Note       `json:"notes"`
	Groups      jsontext.Value    `json:"groups"`
}
type change struct {
	Reauthorize bool             `json:"reauthorize,omitzero"`
	Command     *chat.WorkChange `json:"command,omitzero"`
	Service     string           `json:"service"`
	Rev         string           `json:"rev"`
	Remove      bool             `json:"remove"`
	FormRev     string           `json:"formRev"`

	Entry    settings.Values    `json:"entry"`
	Identity *chat.WorkChange   `json:"identity,omitzero"`
	Memory   *chat.MemoryChange `json:"memory,omitzero"`
}

func (c *Console) snapshot(ctx context.Context) (panel, error) {
	var p panel
	history, err := c.Store.History(ctx, chat.Window{Limit: 1})
	if err != nil || history.Workspace == nil || history.Memory == nil {
		return p, errors.New("workspace unavailable")
	}
	p.Zone = c.Zone
	p.Connections = history.Workspace.Connections
	for _, b := range history.Workspace.Briefs {
		if b.Morning {
			p.Morning = &b
			break
		}
	}
	if !history.Workspace.Attention.HoursSet && !history.Workspace.Attention.Learn {
		p.Pattern, err = c.Store.WorkPattern(ctx)
		if err != nil {
			return p, err
		}
	}
	if p.Linked, err = c.Store.Linked(ctx); err != nil {
		return p, err
	}
	p.Attention = history.Workspace.Attention
	p.ChatID = history.ChatID
	p.Identity = history.Workspace.Identity
	p.Version = history.Memory.Version
	for _, n := range history.Memory.Notes {
		if n.ProfilePage == "assistant" {
			p.Notes = append(p.Notes, n)
		}
	}
	p.Groups = jsontext.Value("{}")
	return p, nil
}
func (c *Console) serve(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	if r.Method != "GET" && r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var in change
	if r.Method == "POST" {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
		if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &in, json.RejectUnknownMembers(true)) != nil {
			w.WriteHeader(400)
			return
		}
		if in.Identity == nil && in.Command == nil && in.Memory == nil {
			r.Body = io.NopCloser(bytes.NewReader(b))
			c.forward(w, r)
			return
		}
	}
	p, err := c.snapshot(r.Context())
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if r.Method == "GET" {
		if c.Integrations != nil {
			p.Groups, err = c.Integrations.Groups(r.Context())
			if err != nil {
				w.WriteHeader(503)
				return
			}
		}
		_ = json.MarshalWrite(w, p)
		return
	}
	switch {
	case in.Command != nil:
		command := in.Command
		switch command.Action {
		case "personal_skill":
			if command.Target == "" || command.Rev < 1 || !slices.Contains([]string{"enable", "pause", "delete", "helpful", "missed"}, command.Status) || (command.Status == "enable") != (command.Answer != "") {
				w.WriteHeader(422)
				return
			}
		case "set_attention":
			// Corrections of one alert belong to the conversation.
			if command.Attention == nil || !command.Attention.Valid() || command.Attention.Mode == "classify" {
				w.WriteHeader(422)
				return
			}
		case "edit_delivery":
			if command.Target == "" || command.Rev < 1 || command.Status == "" {
				w.WriteHeader(422)
				return
			}
		case "login_codes":
			if command.Target != "" || command.Rev < 1 || !slices.Contains([]string{"hide", "notify", "show"}, command.Status) {
				w.WriteHeader(422)
				return
			}
		case "undo_adaptation":
			if command.Target == "" || command.Rev != 0 {
				w.WriteHeader(422)
				return
			}
		case "preview_morning":
			if command.Target != "" || command.Brief != nil || command.Rev != 0 {
				w.WriteHeader(422)
				return
			}
		default:
			w.WriteHeader(422)
			return
		}
		b, _ := json.Marshal(command)
		_, err = c.Store.ChangeWork(r.Context(), b)
	case in.Identity != nil && in.Identity.Action == "set_identity":
		if setup := in.Identity.Setup; setup != nil {
			// Capture the exact grants at confirmation. Linking another account
			// later must never silently expand an already queued review.
			if c.Integrations == nil {
				w.WriteHeader(503)
				return
			}
			setup.FirstDay, err = c.Integrations.FirstReview(r.Context())
			if err != nil {
				w.WriteHeader(503)
				return
			}
		}
		b, _ := json.Marshal(in.Identity)
		_, err = c.Store.ChangeWork(r.Context(), b)
	case in.Memory != nil && permittedNote(p, in.Memory):
		b, _ := json.Marshal(in.Memory)
		_, err = c.Store.ChangeMemory(r.Context(), b)
	default:
		w.WriteHeader(404)
		return

	}
	if errors.Is(err, settings.ErrConflict) || errors.Is(err, chat.ErrMemoryStale) || errors.Is(err, chat.ErrWorkChanged) || errors.Is(err, chat.ErrChanged) {
		w.WriteHeader(409)
		return
	}
	if err != nil {
		w.WriteHeader(422)
		return
	}
	w.WriteHeader(204)
}
func permittedNote(p panel, n *chat.MemoryChange) bool {
	if n.TopicID != "" || n.Area != nil || n.Category != "communication" && n.Category != "identity" {
		return false
	}
	return n.Action == "add" || slices.ContainsFunc(p.Notes, func(x chat.Note) bool { return x.ID == n.ID && n.Category == x.Category })
}
