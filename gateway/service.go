// Package gateway owns provider credentials, tool policy and execution.
// Its HTTP handlers are internal adapters for authenticated API requests.
package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/telemetry"
)

type Store interface {
	WithdrawReports(context.Context, string) error
	Exchange(context.Context, connector.Call) (connector.Result, error)
	Webhook(context.Context, connector.Account, string, string, string, connector.Origin, time.Time) error
	PollStatuses(context.Context) (map[string]integration.PollStatus, error)
	AccountSuggestions(context.Context) (map[string]integration.AccountHints, error)
}

type Service struct {
	Metrics       *telemetry.Metrics
	ReplacePeople func(context.Context, []integration.PersonAlias) error
	ReviewChanged func()
	Resume        func(context.Context, string, string, []integration.ToolApproval) (bool, error)
	people        recognition
	receipts      receiptSnapshot
	discordLinks  map[string]*discordLink
	discordHost
	homeHost
	codingHost
	slackState
	Providers map[string]bool
	gatewayState

	Zone  string
	Root  string
	Store Store
	// Origin is where Google and Slack return to.
	Origin string
	apps   providerApps
	// Take grants before mu. Ingestion holds a shared grant through worker
	// persistence. Edits serialize withdrawal, configuration and alias updates
	// without blocking unrelated approval snapshots on a worker round trip.
	grants      sync.RWMutex
	withdrawing string
	mu          sync.Mutex
	pending     map[string]flow
	addresses   map[string]accountAddress
	watches     map[string]googleWatch
	// Last answers from GitHub, by account.
	notifications map[string]notificationCheck
}

func (c *Service) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/settings", c.serve)
	mux.HandleFunc("POST /v1/settings/journeys", c.journeys)
	mux.HandleFunc("GET /v1/settings/map", c.mapAccess)
	mux.HandleFunc("POST /v1/settings/meet", c.meetRoute)
	mux.HandleFunc("POST /v1/settings/people", c.peopleRoute)
	mux.HandleFunc("POST /v1/settings/home", c.homeRoute)
	mux.HandleFunc("POST /v1/settings/coding", c.codingRoute)
	mux.HandleFunc("/v1/settings/discord/login", c.discordLoginRoute)
	mux.HandleFunc("/v1/settings/gateway", c.gatewayRoute)
	mux.HandleFunc("POST /v1/hooks/{id}/{key}", c.webhook)
	for _, provider := range []string{"google", "notion", "slack", t3code.ID} {
		mux.HandleFunc("GET "+callbackFor(provider), c.callback)
	}
	return mux
}

func (c *Service) FirstReview(_ context.Context) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.firstReview()
}
func (c *Service) Groups(ctx context.Context) (jsontext.Value, error) {
	suggestions, err := c.Store.AccountSuggestions(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	p, err := c.snapshot(suggestions)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return json.Marshal(p.Groups)
}
func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(data, v, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return false
	}
	return true
}

type group struct {
	Hints   map[string]integration.AccountHints `json:"hints,omitempty"`
	Rev     string                              `json:"rev"`
	FormRev string                              `json:"formRev"`
	Entries []settings.Values                   `json:"entries"`
	settings.Live
}
type panel struct {
	Groups map[string]group `json:"groups"`
}
type change struct {
	Reauthorize bool   `json:"reauthorize,omitzero"`
	Service     string `json:"service"`
	Rev         string `json:"rev"`
	Remove      bool   `json:"remove"`
	FormRev     string `json:"formRev"`
	bound       settings.Entry
	Entry       settings.Values `json:"entry"`
}

func (c *Service) snapshot(suggestions map[string]integration.AccountHints) (panel, error) {
	var p panel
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
		case "homeassistant", "github", "linear", "notion", "slack", "discord", t3code.ID:
			if !c.Providers[id] || id == "slack" && len(c.providers().slack) == 0 {
				continue
			}
		case "google":
			if c.providers().google != nil {
				for _, service := range googleProducts {
					f, err := settings.Read[settings.File](c.accountDir(service), "config")
					if err != nil {
						return p, err
					}
					form := c.googleForm(service)
					g := group{Form: form, Rev: f.Rev, FormRev: form.Revision()}
					for _, entry := range f.Entries {
						entry.App = c.linkedApp(entry)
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
			if id == "slack" {
				entry.App = entry.Credentials["client"]
			}
			g.Entries = append(g.Entries, settings.Public(live.Form, entry))
			if id == "discord" && c.discordOnline(entry.ID) || id == home.ID && c.homeClient(entry.ID) != nil && c.homeClient(entry.ID).Connected() {
				if g.Ready == nil {
					g.Ready = map[string]string{}
				}
				g.Ready[entry.ID] = "connected"
			}
			if hints, ok := suggestions[entry.ID]; ok {
				if g.Hints == nil {
					g.Hints = map[string]integration.AccountHints{}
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
	for id, a := range daily.Adapters {
		f, err := settings.Read[settings.File](c.accountDir(id), "config")
		if err != nil {
			return p, err
		}
		g := group{Form: a.Form, Rev: f.Rev, FormRev: a.Form.Revision()}
		for _, e := range f.Entries {
			g.Entries = append(g.Entries, settings.Public(a.Form, e))
		}
		p.Groups[id] = g
	}
	return p, nil
}
func (c *Service) serve(w http.ResponseWriter, r *http.Request) {
	var in change
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := c.snapshot(nil)
	if err != nil {
		w.WriteHeader(503)
		return
	}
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
			if prior.ID == in.bound.ID && prior.Write == in.bound.Write && prior.Filters == in.bound.Filters && prior.OtherContacts == in.bound.OtherContacts && prior.Directory == in.bound.Directory && prior.URL == in.bound.URL && !in.Reauthorize && (in.bound.App == "" || in.bound.App == c.appOf(in.Service, prior)) {
				in.bound.App = ""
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
			c.mu.Unlock()
			c.grants.Unlock()
			defer func() { c.grants.Lock(); c.mu.Lock() }()
			c.beginNotion(w, r, in)
		case t3code.ID:
			c.mu.Unlock()
			c.grants.Unlock()
			defer func() { c.grants.Lock(); c.mu.Lock() }()
			c.beginCoding(w, r, in)
		default:
			c.begin(w, r, in)
		}
		return
	}
	err = c.apply(r.Context(), in)
	if errors.Is(err, settings.ErrConflict) {
		w.WriteHeader(409)
		return
	}
	if err != nil {
		w.WriteHeader(422)
		return
	}
	w.WriteHeader(204)
}
func (c *Service) apply(ctx context.Context, in change) error {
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
	var coding settings.Entry
	if in.Service == t3code.ID {
		if !in.Remove {
			if err = checkCodingAccount(&in.bound, f.Entries); err != nil {
				return err
			}
		}
		if i := slices.IndexFunc(f.Entries, func(e settings.Entry) bool { return e.ID == in.bound.ID }); i >= 0 && (in.Remove || in.bound.Token != "") {
			coding = f.Entries[i]
		}
	}
	if daily.Known(in.Service) && !in.Remove {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		if in.Service == "sbb" {
			for _, old := range f.Entries {
				if old.ID == in.bound.ID {
					in.bound.Tickets = old.Tickets
					in.bound.TravelRev = old.TravelRev
					in.bound.Watch = old.Watch
				}
			}
			if id, _ := in.bound.Values["gmail"].(string); id != "" {
				box, _, e := c.lookup(id)
				if e != nil || box.Service != "gmail" || box.Entry.GrantID == "" {
					return settings.ErrInvalid
				}
				in.bound.Credentials["mailGrant"] = box.Entry.GrantID
			}
		}
	}
	changedAccess := in.bound.ID != "" && (in.Remove || daily.Known(in.Service) || in.bound.Token != "" || in.Service == "discord" || in.Service == "slack" && !in.bound.Events)
	// A renewed sign-in to the same computer shows the same threads.
	if in.Service == t3code.ID && !in.Remove && coding.Credentials["environment"] == in.bound.Credentials["environment"] {
		changedAccess = false
	}
	known := len(f.Entries)
	if err = f.Edit(in.Service, in.bound, in.Remove); err != nil {
		return err
	}
	if changedAccess && c.Store != nil {
		if err := c.withdrawLocked(ctx, in.bound.ID); err != nil {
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
	if coding.ID != "" {
		if err := c.forgetCoding(coding, in.Remove); err != nil {
			return err
		}
	} else if in.Service == t3code.ID {
		c.wakeCoding()
	}
	if in.Service == home.ID {
		c.dropHome()
		if len(f.Entries) > known {
			if err := c.shareHome(f.Entries[known]); err != nil {
				return err
			}
		}
		if in.Remove {
			if err := settings.Save(c.policyDir(), "home-access-"+in.bound.ID, homeAccess{}); err != nil {
				return err
			}
			if err := settings.Save(c.policyDir(), "home-scope-"+in.bound.ID, homeScope{}); err != nil {
				return err
			}
			for _, name := range []string{"home-", "home-cursor-"} {
				if err := settings.Save(c.policyDir(), name+in.bound.ID, homeSelection{}); err != nil {
					return err
				}
			}
		}
	}
	if in.Service == "discord" {
		c.detachDiscord(in.bound.ID)
		if in.Remove {
			c.removeDiscordProfileLocked(in.bound.ID)
		} else {
			c.resetDiscordProfileLocked(in.bound.ID)
		}
	}
	return c.syncPeople(ctx)
}

// Both locks are held on entry and return. Deny account access during the
// handoff, even if the worker is slow or withdrawal fails.
func (c *Service) withdrawLocked(ctx context.Context, id string) error {
	c.withdrawing = id
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.withdrawing = "" }()
	return c.Store.WithdrawReports(ctx, id)
}
