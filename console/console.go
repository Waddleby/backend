// Package console serves the opt-in, same-origin owner settings client.
// Its installation token is independent of device pairing.
package console

import (
	"bytes"
	"context"
	"encoding/hex"
	"strings"
	"time"

	"embed"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	wa "github.com/go-webauthn/webauthn/webauthn"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/telemetry"
)

//go:embed web/*
var assets embed.FS

type Store interface {
	WithdrawReports(context.Context, string) error
	Exchange(context.Context, connector.Call) (connector.Result, error)
	Hatched(context.Context) (bool, error)
	SetupStage(context.Context) (string, error)
	Webhook(context.Context, connector.Account, string, string, string, time.Time) error
	PollStatuses(context.Context) (map[string]chat.PollStatus, error)
	AccountSuggestions(context.Context) (map[string]chat.AccountHints, error)
	WorkPattern(context.Context) (*chat.WorkPattern, error)
	History(context.Context, chat.Window) (chat.Page, error)
	ChangeWork(context.Context, []byte) (chat.Page, error)
	ChangeMemory(context.Context, []byte) (chat.Page, error)
}
type Console struct {
	Metrics       *telemetry.Metrics
	ReplacePeople func(context.Context, []chat.PersonAlias) error
	ReviewChanged func()
	Resume        func(context.Context, string, string, []chat.ToolApproval) (bool, error)
	events        *meetEvents
	people        recognition
	discordLinks  map[string]*discordLink
	discordHost
	slack     *slackApp
	Plan      func(context.Context, string) string
	planState string
	SkillsDir string
	Providers map[string]bool
	Servers   []mcpclient.Server
	Tokens    map[string]string
	gatewayState

	Zone        string
	access      access
	loginMu     sync.Mutex
	Root        string
	enrollment  string
	enrollUntil time.Time
	passkey     *wa.WebAuthn
	origin      string
	challenges  map[string]ceremony
	Store       Store
	Google      *oauth2.Config
	mu          sync.Mutex
	pending     map[string]flow
}

func (c *Console) Mount(mux *http.ServeMux) {
	site, _ := fs.Sub(assets, "web")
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
	mux.Handle("GET /icons/", secure(files))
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
	for _, name := range []string{"app.js", "people.js", "bird.js", "voices.js", "workspace.js", "trace.js", "trace.css", "preferences.js", "pdf.min.mjs", "pdf.worker.min.mjs", "PDFJS-LICENSE.txt", "wire.js", "workspace.css", "files.js", "plugins.js", "gateway.js", "style.css", "pip.svg", "moss.svg", "ember.svg", "wizard.js", "hatch.js", "wizard.css", "access.js"} {
		mux.Handle("GET /"+name, secure(files))
	}
	for _, route := range []struct {
		pattern string
		handler http.HandlerFunc
	}{
		{"POST /v1/settings/password", c.changePassword},
		{"GET /v1/settings/skills", c.skills}, {"GET /v1/settings/login", c.login}, {"POST /v1/settings/login", c.login}, {"/v1/settings/devices", c.accessRoute}, {"POST /v1/pair", c.pair},
	} {
		mux.Handle(route.pattern, secure(route.handler))
	}
	mux.Handle("POST /v1/settings/review", secure(http.HandlerFunc(c.nativeReview)))
	mux.Handle("POST /v1/settings/people", secure(http.HandlerFunc(c.peopleRoute)))
	mux.Handle("POST /v1/settings/meet", secure(http.HandlerFunc(c.meetRoute)))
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
	mux.Handle("/v1/settings", secure(http.HandlerFunc(c.serve)))
	mux.Handle("/v1/settings/discord/login", secure(http.HandlerFunc(c.discordLoginRoute)))
	mux.Handle("POST /v1/hooks/{id}/{key}", secure(http.HandlerFunc(c.webhook)))
	mux.Handle("/v1/settings/gateway", secure(http.HandlerFunc(c.gatewayRoute)))
	mux.Handle("POST /v1/settings/passkey/{action}", secure(http.HandlerFunc(c.passkeys)))
	mux.Handle("GET /v1/settings/plan", secure(http.HandlerFunc(c.planLogin)))
	mux.Handle("POST /v1/settings/plan", secure(http.HandlerFunc(c.planLogin)))
	mux.Handle("GET "+planCallback, secure(http.HandlerFunc(c.finishPlan)))
	mux.Handle("GET /oauth/slack/callback", secure(http.HandlerFunc(c.callback)))
	mux.Handle("GET /oauth/notion/callback", secure(http.HandlerFunc(c.callback)))
	mux.Handle("GET /oauth/google/callback", secure(http.HandlerFunc(c.callback)))
}

type group struct {
	Hints   map[string]chat.AccountHints `json:"hints,omitempty"`
	Rev     string                       `json:"rev"`
	FormRev string                       `json:"formRev"`
	Entries []settings.Values            `json:"entries"`
	settings.Live
}
type panel struct {
	Pattern     *chat.WorkPattern `json:"pattern,omitempty"`
	Connections []chat.Connection `json:"connections"`
	Morning     *chat.BriefPlan   `json:"morning,omitempty"`
	Zone        string            `json:"timezone"`
	Attention   chat.Attention    `json:"attention"`
	ChatID      string            `json:"chatId"`
	Identity    chat.Identity     `json:"identity"`
	Version     int64             `json:"version"`
	Notes       []chat.Note       `json:"notes"`
	Groups      map[string]group  `json:"groups"`
}
type change struct {
	Reauthorize bool             `json:"reauthorize,omitzero"`
	Command     *chat.WorkChange `json:"command,omitzero"`
	Service     string           `json:"service"`
	Rev         string           `json:"rev"`
	Remove      bool             `json:"remove"`
	FormRev     string           `json:"formRev"`
	bound       settings.Entry
	Entry       settings.Values    `json:"entry"`
	Identity    *chat.WorkChange   `json:"identity,omitzero"`
	Memory      *chat.MemoryChange `json:"memory,omitzero"`
}

func (c *Console) snapshot(ctx context.Context) (panel, error) {
	var p panel
	history, err := c.Store.History(ctx, chat.Window{Workspace: true, Limit: 1})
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
	p.Attention = history.Workspace.Attention
	p.ChatID = history.ChatID
	p.Identity = history.Workspace.Identity
	p.Version = history.Memory.Version
	for _, n := range history.Memory.Notes {
		if n.ProfilePage == "assistant" {
			p.Notes = append(p.Notes, n)
		}
	}
	suggestions, err := c.Store.AccountSuggestions(ctx)
	if err != nil {
		return p, err
	}
	p.Groups = map[string]group{}
	dirs, err := os.ReadDir(c.Root)
	if err != nil {
		return p, err
	}
	for _, d := range dirs {
		id := d.Name()
		if !d.IsDir() || !connector.ValidName(id) || len(id) > 15 || id == "access" || id == "constructor" {
			continue
		}
		dir := filepath.Join(c.Root, id)
		definition := settings.Definition(id)
		if id == "slack" {
			definition = c.slackForm()
		}
		live := settings.Live{Form: definition}
		switch id {
		case "mcp":
		case "homeassistant", "github", "linear", "notion", "slack", "discord":
			if !c.Providers[id] || id == "slack" && c.slack == nil {
				continue
			}
		case "google":
			if c.Google != nil {
				for _, service := range googleProducts {
					f, err := settings.Read[settings.File](c.accountDir(service), "config")
					if err != nil {
						return p, err
					}
					form := settings.Definition(service)
					g := group{Form: form, Rev: f.Rev, FormRev: form.Revision()}
					for _, entry := range f.Entries {
						g.Entries = append(g.Entries, settings.Public(form, entry))
					}
					p.Groups[service] = g
				}
			}
			continue
		case "voice", "decisions", "calendar", "gmail", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides":
			continue
		default:
			var up bool
			live, up = settings.Status(dir)
			if !up || live.Form.Kind != "connector" || !live.Form.Valid() || live.Form.Authorization == "oauth" {
				continue
			}
			live.Static = false
		}
		f, err := settings.Read[settings.File](dir, "config")
		if err != nil {
			return p, err
		}
		g := group{Live: live, Rev: f.Rev, FormRev: live.Form.Revision()}
		for _, entry := range f.Entries {
			g.Entries = append(g.Entries, settings.Public(live.Form, entry))
			if id == "discord" && c.discordOnline(entry.ID) {
				if g.Ready == nil {
					g.Ready = map[string]string{}
				}
				g.Ready[entry.ID] = "connected"
			}
			if hints, ok := suggestions[entry.ID]; ok {
				if g.Hints == nil {
					g.Hints = map[string]chat.AccountHints{}
				}
				if live.Ready[entry.ID] == "" {
					hints.People = nil
					hints.Projects = nil
				}
				g.Hints[entry.ID] = hints
			}
		}
		p.Groups[id] = g
	}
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
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := c.snapshot(r.Context())
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if r.Method == "GET" {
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
			if command.Attention == nil || command.Attention.Mode != "hours" && !slices.Contains([]string{"work", "work_briefs", "personal", "anytime"}, command.Attention.Mode) {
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
			setup.FirstDay, err = c.firstReview()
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
		g, ok := p.Groups[in.Service]
		if !ok {
			w.WriteHeader(404)
			return
		}
		if in.Rev != g.Rev || in.FormRev != g.FormRev {
			w.WriteHeader(409)
			return
		}
		file, errRead := settings.Read[settings.File](c.accountDir(in.Service), "config")
		if errRead != nil {
			w.WriteHeader(503)
			return
		}
		in.bound, err = settings.Bind(in.Service, g.Form, in.Entry, in.Remove, file.Entries)
		if err != nil {
			w.WriteHeader(422)
			return
		}
		if g.Form.Authorization == "oauth" && !in.Remove {
			// Editing labels, area and filters does not change the grant. Only
			// permission changes or explicit reauthorization require a browser hop.
			for _, prior := range file.Entries {
				if prior.ID == in.bound.ID && prior.Write == in.bound.Write && prior.Filters == in.bound.Filters && prior.OtherContacts == in.bound.OtherContacts && prior.Directory == in.bound.Directory && !in.Reauthorize {
					err = c.apply(r.Context(), in)
					if err != nil {
						w.WriteHeader(422)
						return
					}
					w.WriteHeader(204)
					return
				}
			}
			switch in.Service {
			case "slack":
				c.beginSlack(w, r, in)
			case "notion":
				c.beginNotion(w, r, in)
			default:
				c.begin(w, r, in)
			}
			return
		}
		err = c.apply(r.Context(), in)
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
func (c *Console) apply(ctx context.Context, in change) error {
	dir := c.accountDir(in.Service)
	f, err := settings.Read[settings.File](dir, "config")
	if err != nil {
		return err
	}
	if f.Rev != in.Rev {
		return settings.ErrConflict
	}
	if in.Service == "slack" && !in.Remove {
		if err = checkSlackAccount(&in.bound, f.Entries); err != nil {
			return err
		}
	}
	changedAccess := in.bound.ID != "" && (in.Remove || in.bound.Token != "" || in.Service == "discord" || in.Service == "slack" && !in.bound.Events)
	if err = f.Edit(in.Service, in.bound, in.Remove); err != nil {
		return err
	}
	if changedAccess && c.Store != nil {
		if err := c.Store.WithdrawReports(ctx, in.bound.ID); err != nil {
			return err
		}
	}
	if err := settings.Save(dir, "config", f); err != nil {
		return err
	}
	if changedAccess {
		c.reviewChanged()
		c.people = recognition{}
		if links, e := settings.Read[personBook](c.policyDir(), "people"); e == nil {
			n := len(links.Links)
			belongs := func(key string) bool { return key == in.bound.ID || strings.HasPrefix(key, in.bound.ID+".") }
			links.Links = slices.DeleteFunc(links.Links, func(l personLink) bool { return belongs(l.Book) || belongs(l.Account) })
			if n != len(links.Links) {
				links.Rev = digest(links.Rev + "-disconnect")
				if e = settings.Save(c.policyDir(), "people", links); e != nil {
					return e
				}
			}
		}
	}
	if err := c.syncPeople(ctx); err != nil {
		return err
	}
	if in.Service == "discord" {
		c.detachDiscord(in.bound.ID)
		if in.Remove {
			c.removeDiscordProfileLocked(in.bound.ID)
		} else {
			c.resetDiscordProfileLocked(in.bound.ID)
		}
	}
	return nil
}
