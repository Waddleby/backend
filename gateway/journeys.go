package gateway

import (
	"crypto/rand"
	"encoding/json/v2"
	"net/http"
	"slices"
	"time"

	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type travelRequest struct {
	Action   string            `json:"action"`
	Account  string            `json:"account,omitempty"`
	Revision string            `json:"revision,omitempty"`
	Query    string            `json:"query,omitempty"`
	Text     string            `json:"text,omitempty"`
	Trip     *daily.Trip       `json:"trip,omitempty"`
	Args     map[string]string `json:"args,omitempty"`
}
type travelProfile struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Service     string      `json:"service"`
	Revision    string      `json:"revision"`
	Poll        bool        `json:"poll"`
	SavedRoute  bool        `json:"savedRoute,omitzero"`
	Watch       *daily.Trip `json:"watch,omitempty"`
	Origin      string      `json:"origin,omitempty"`
	Destination string      `json:"destination,omitempty"`
}
type travelPage struct {
	Profiles []travelProfile `json:"profiles"`
	Result   *daily.Result   `json:"result,omitempty"`
}

func (t target) savedRoute() bool {
	dest, _ := t.Entry.Values["destination"].(string)
	return t.Service == "maps" && dest != "" && t.Entry.Credentials["apiKey"] != ""
}

func (t target) departures() bool {
	home, _ := t.Entry.Values["home"].(string)
	return t.Service == "sbb" && home != "" && t.Entry.Values["leave"] == true
}

// workerRead limits what the worker's own checks may call. A model never
// reaches this scope.
func (t target) workerRead(p policy, q turn.ToolQuery) bool {
	if q.Action == turn.SentPoll {
		return t.requestsAllowed(p, q.Tool)
	}
	return p.Poll && (q.Tool == turn.PollTool(t.Service) || t.departures() && q.Tool == "find_journeys")
}

// Read event locations only while a timetable profile can use them.
func (c *Service) wantsPlaces() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	return err == nil && slices.ContainsFunc(targets, func(t target) bool {
		if !t.departures() {
			return false
		}
		p, err := c.policy(t)
		if err != nil || !p.Poll {
			return false
		}
		rule, ok := permitted(t, p, turn.ToolQuery{Tool: "find_journeys"}, true)
		return ok && rule.Mode == "allow"
	})
}

// Only signed-in owners and paired devices can import tickets or change
// watches. Model tools are read-only, including for approved scheduled runs.
func (c *Service) journeys(w http.ResponseWriter, r *http.Request) {
	var req travelRequest
	if r.Header.Get("Content-Type") != "application/json" || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 80<<10), &req, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	ctx := r.Context()
	page := travelPage{Profiles: []travelProfile{}}
	if req.Action == "places" {
		search, source := daily.Search, "geo.admin.ch · swisstopo"
		if c.providers().apple != nil {
			search, source = c.providers().apple.Places, "Apple Maps"
		}
		hits, err := search(ctx, req.Query)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		page.Result = &daily.Result{Places: hits, Source: source}
		_ = json.MarshalWrite(w, page)
		return
	}
	if req.Action == "profiles" {
		c.mu.Lock()
		defer c.mu.Unlock()
		targets, e := c.targets()
		if e != nil {
			w.WriteHeader(503)
			return
		}
		for _, t := range targets {
			if !daily.Known(t.Service) || t.Service == "feeds" {
				continue
			}
			p, e := c.policy(t)
			if e != nil {
				w.WriteHeader(503)
				return
			}
			origin, _ := t.Entry.Values["origin"].(string)
			dest, _ := t.Entry.Values["destination"].(string)
			watch := t.Entry.Watch
			if watch != nil {
				end, err := time.Parse(time.RFC3339, watch.Arrival)
				if err != nil || !time.Now().Before(end) {
					watch = nil
				}
			}
			if t.Service != "sbb" {
				origin, dest = "", ""
			}
			page.Profiles = append(page.Profiles, travelProfile{ID: t.ID, Name: t.Name, Service: t.Service, Revision: p.Rev, Poll: p.Poll, SavedRoute: t.savedRoute(), Watch: watch, Origin: origin, Destination: dest})
		}
		_ = json.MarshalWrite(w, page)
		return
	}
	c.mu.Lock()
	t, p, e := c.lookup(req.Account)
	c.mu.Unlock()
	if e != nil || !daily.Known(t.Service) || p.Rev != req.Revision {
		w.WriteHeader(409)
		return
	}
	switch req.Action {
	case "preview", "import", "clear", "watch", "stop":
		if t.Service != "sbb" {
			w.WriteHeader(400)
			return
		}
		var tickets []daily.Ticket
		if req.Action == "preview" || req.Action == "import" {
			tickets = daily.ParseTickets(req.Text)
			if len(tickets) == 0 {
				w.WriteHeader(422)
				return
			}
			if req.Action == "preview" {
				page.Result = &daily.Result{Tickets: tickets, Source: "Local import"}
				_ = json.MarshalWrite(w, page)
				return
			}
		}
		c.grants.Lock()
		defer c.grants.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		current, policy, e := c.lookup(req.Account)
		if e != nil || policy.Rev != p.Rev || ctx.Err() != nil {
			w.WriteHeader(409)
			return
		}
		entry := current.Entry
		switch req.Action {
		case "watch":
			if !p.Poll || !p.Automation || !daily.ValidWatch(req.Trip, time.Now()) {
				w.WriteHeader(422)
				return
			}
			entry.Watch = req.Trip
		case "stop":
			entry.Watch = nil
		case "clear":
			entry.Tickets = nil
		case "import":
			for _, v := range tickets {
				if !slices.Contains(entry.Tickets, v) {
					entry.Tickets = append(entry.Tickets, v)
				}
			}
			if len(entry.Tickets) > 64 {
				w.WriteHeader(422)
				return
			}
		}
		dir := c.accountDir("sbb")
		f, err := settings.Read[settings.File](dir, "config")
		if err != nil {
			w.WriteHeader(503)
			return
		}
		index := slices.IndexFunc(f.Entries, func(v settings.Entry) bool { return v.ID == entry.ID })
		if index < 0 {
			w.WriteHeader(409)
			return
		}
		if c.Store != nil && c.withdrawLocked(ctx, t.ID) != nil {
			w.WriteHeader(503)
			return
		}
		entry.TravelRev = rand.Text()
		f.Rev = rand.Text()
		f.Entries[index] = entry
		if ctx.Err() != nil || settings.Save(dir, "config", f) != nil {
			w.WriteHeader(503)
			return
		}
		c.reviewChanged()
	default:
		rule, ok := permitted(t, p, turn.ToolQuery{Tool: req.Action}, false)
		if !ok || rule.Mode != "allow" || !isDailyRead(t.Service, rule.Tool) {
			w.WriteHeader(403)
			return
		}
		args, _ := encode(req.Args)
		if req.Args == nil {
			args = "{}"
		}
		res, err := c.dailyRead(ctx, t, p, turn.ToolQuery{Action: "call_mcp_tool", Account: t.ID, Tool: req.Action, Arguments: args}, false)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		page.Result = &res
	}
	_ = json.MarshalWrite(w, page)
}
