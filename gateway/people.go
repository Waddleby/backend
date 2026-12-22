package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Confirmed links live beside the grants. Only the owner settings session
// can edit them. No tool output, message or matching name can create a link.
type personLink struct {
	Organization string `json:"organization,omitempty"`
	ID           string `json:"id"`
	Book         string `json:"book"`
	Contact      string `json:"contact"`
	Name         string `json:"name"`
	Account      string `json:"account"`
	Key          string `json:"key"`
	BookBinding  string `json:"bookBinding"`
	Binding      string `json:"binding"`
}
type personBook struct {
	Rev   string       `json:"rev"`
	Links []personLink `json:"links"`
}
type seenIdentity struct {
	account, binding, rev, tool, key string
	at                               time.Time
}
type recentContact struct {
	contact
	book, binding, rev string
	at                 time.Time
}
type recognition struct {
	recent   []seenIdentity
	contacts []recentContact
}

var personKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func normalizeKey(service, raw string) string {
	raw = strings.TrimSpace(raw)
	switch service {
	case "gmail", "calendar":
		return mailbox(raw)
	case "slack":
		if slackID.MatchString(raw) && strings.Contains("UW", raw[:1]) {
			return raw
		}
	case "github", "linear":
		if personKey.MatchString(raw) {
			return strings.ToLower(raw)
		}
	}
	return ""
}

// Only accept identifiers in known, structured provider fields. Do not
// search message bodies, issue text, meeting titles or participant names.
func readIdentities(service, tool, raw string) []string {
	var out []string
	add := func(s string) {
		if k := normalizeKey(service, s); k != "" && !slices.Contains(out, k) && len(out) < 64 {
			out = append(out, k)
		}
	}
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) != nil {
		return nil
	}
	field := func(v any, k string) string { m, _ := v.(map[string]any); s, _ := m[k].(string); return s }
	each := func(v any, f func(any)) {
		rows, _ := v.([]any)
		for _, row := range rows {
			f(row)
		}
	}
	switch service {
	case "gmail":
		switch tool {
		case "get_message":
			add(field(obj, "from"))
		case "get_thread", "search_threads":
			for _, k := range []string{"threads", "messages"} {
				each(obj[k], func(m any) { add(field(m, "from")) })
			}
		}
	case "calendar":
		if tool == "get_event" {
			add(field(obj["organizer"], "email"))
			each(obj["attendees"], func(a any) { add(field(a, "email")) })
		}
	case "slack":
		switch tool {
		case "slack_read_user_profile":
			add(field(obj, "user_id"))
		case "slack_read_thread", "slack_read_channel":
			each(obj["messages"], func(m any) { add(field(m, "user_id")) })
		}
	case "github":
		issue := func(v any) {
			m, _ := v.(map[string]any)
			add(field(m["user"], "login"))
			add(field(m["author"], "login"))
			each(m["assignees"], func(a any) { add(field(a, "login")) })
		}
		switch tool {
		case "issue_read", "pull_request_read", "list_issues", "search_issues", "list_pull_requests", "search_pull_requests":
			issue(obj)
			for _, k := range []string{"items", "issues", "pullRequests"} {
				each(obj[k], issue)
			}
		}
	case "linear":
		entity := func(v any) {
			m, _ := v.(map[string]any)
			if m["entityName"] == "User" {
				add(field(m, "id"))
			}
			for _, k := range []string{"assignee", "creator", "lead", "author"} {
				add(field(m[k], "id"))
			}
		}
		switch tool {
		case "GetCurrentUser":
			add(field(obj["user"], "id"))
		case "ListUsers", "ListTeamMembers":
			each(obj["users"], func(u any) { add(field(u, "id")) })
		case "ListIssues", "RetrieveEntities":
			each(obj["issues"], entity)
			each(obj["entities"], entity)
		}
	}
	return out
}

func (c *Service) rememberContacts(t target, p policy, items []contact) {
	now := time.Now()
	for _, item := range items {
		if item.ID == "" || len(item.Name) > 256 || item.Name == "" {
			continue
		}
		c.people.contacts = slices.DeleteFunc(c.people.contacts, func(x recentContact) bool { return x.book == t.ID && x.ID == item.ID || now.Sub(x.at) > 30*time.Minute })
		c.people.contacts = append(c.people.contacts, recentContact{item, t.ID, t.binding(), p.Rev, now})
	}
	if n := len(c.people.contacts); n > 80 {
		c.people.contacts = slices.Delete(c.people.contacts, 0, n-80)
	}
}

// Caller holds c.mu. Never broaden a scoped automation. Re-evaluate the
// contact permission even when a reviewed tool result is retrieved later.
func (c *Service) recognize(scope turn.Scope, t target, p policy, q turn.ToolQuery, raw string) string {
	if raw == "" || scope.Scheduled || scope.Program || len(scope.Routes) > 0 || scope.Topic == "" || q.Action != "call_mcp_tool" {
		return raw
	}
	if t.Service == "contacts" && (q.Tool == "search_contacts" || q.Tool == "get_contact") {
		var v struct {
			Contacts []contact `json:"contacts"`
		}
		if q.Tool == "get_contact" {
			var item contact
			if json.Unmarshal([]byte(raw), &item) != nil {
				return raw
			}
			v.Contacts = []contact{item}
		} else if json.Unmarshal([]byte(raw), &v) != nil {
			return raw
		}
		if r, ok := permitted(t, p, turn.ToolQuery{Tool: "search_contacts"}, false); !ok || r.Mode != "allow" {
			return raw
		}
		c.rememberContacts(t, p, v.Contacts)
		var hints []map[string]string
		book, err := settings.Read[personBook](c.policyDir(), "people")
		if err != nil {
			return raw
		}
		lookup := c.linkLookup()
		binding := t.binding()
		for _, link := range book.Links {
			if link.Book != t.ID || link.BookBinding != binding || !slices.ContainsFunc(v.Contacts, func(x contact) bool { return x.ID == link.Contact }) {
				continue
			}
			dst, dp, err := lookup(link.Account)
			if err != nil || dst.binding() != link.Binding {
				continue
			}
			tool := map[string]string{"gmail": "search_threads", "calendar": "get_event", "slack": "slack_read_user_profile", "github": "list_issues", "linear": "RetrieveEntities"}[dst.Service]
			if r, ok := permitted(dst, dp, turn.ToolQuery{Tool: tool}, false); !ok || r.Mode != "allow" {
				continue
			}
			hints = append(hints, map[string]string{"contactId": link.Contact, "account": link.Account, "identifier": link.Key, "person": digest(link.BookBinding + "/" + link.Contact)[:24], "evidence": "owner-confirmed link"})
		}
		return withPeople(raw, hints)
	}
	keys := readIdentities(t.Service, q.Tool, raw)
	if len(keys) == 0 || c.Google == nil {
		return raw
	}
	// Do not collect recent identifiers for installations without a contact book.
	files, err := settings.Read[settings.File](c.accountDir("contacts"), "config")
	if err != nil || len(files.Entries) == 0 {
		return raw
	}
	binding := t.binding()
	now := time.Now()
	for _, key := range keys {
		c.people.recent = slices.DeleteFunc(c.people.recent, func(x seenIdentity) bool { return x.account == t.ID && x.key == key || now.Sub(x.at) > 30*time.Minute })
		c.people.recent = append(c.people.recent, seenIdentity{t.ID, binding, p.Rev, q.Tool, key, now})
	}
	if n := len(c.people.recent); n > 200 {
		c.people.recent = slices.Delete(c.people.recent, 0, n-200)
	}
	book, err := settings.Read[personBook](c.policyDir(), "people")
	if err != nil {
		return raw
	}
	var hints []map[string]string
	allowed := map[string]bool{}
	for _, l := range book.Links {
		if l.Account != t.ID || l.Binding != binding || !slices.Contains(keys, l.Key) {
			continue
		}
		if _, checked := allowed[l.BookBinding]; !checked {
			ct, cp, err := c.lookup(l.Book)
			r, ok := permitted(ct, cp, turn.ToolQuery{Tool: "search_contacts"}, false)
			allowed[l.BookBinding] = err == nil && ct.Service == "contacts" && ct.binding() == l.BookBinding && ok && r.Mode == "allow"
		}
		if allowed[l.BookBinding] {
			hints = append(hints, map[string]string{"name": l.Name, "identifier": l.Key, "person": digest(l.BookBinding + "/" + l.Contact)[:24], "evidence": "owner-confirmed link"})
		}
	}
	return withPeople(raw, hints)
}

func withPeople(raw string, hints []map[string]string) string {
	if len(hints) == 0 {
		return raw
	}
	var obj map[string]jsontext.Value
	if json.Unmarshal([]byte(raw), &obj) != nil || obj == nil {
		return raw
	}
	obj["recognizedPeople"], _ = json.Marshal(hints)
	if data, err := encode(obj); err == nil && len(data) <= 48<<10 {
		return data
	}
	return raw
}

type peopleEdit struct {
	Action  string `json:"action"`
	Book    string `json:"book"`
	Rev     string `json:"rev"`
	Query   string `json:"query"`
	Account string `json:"account"`
	Contact string `json:"contact"`
	Key     string `json:"key"`
	ID      string `json:"id"`
}
type peopleTarget struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Service string   `json:"service"`
	Seen    []string `json:"seen,omitempty"`
}

func (c *Service) peopleRoute(w http.ResponseWriter, r *http.Request) {
	var in peopleEdit
	if !decode(w, r, &in) {
		return
	}
	if in.Action == "link" || in.Action == "remove" {
		c.grants.Lock()
		defer c.grants.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ct, cp, err := c.lookup(in.Book)
	if err != nil || ct.Service != "contacts" {
		w.WriteHeader(404)
		return
	}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: in.Book, Tool: "search_contacts"}
	rule, ok := permitted(ct, cp, q, false)
	enabled := ok && rule.Mode == "allow"
	var searched []contact
	if in.Action == "search" {
		if !enabled {
			w.WriteHeader(403)
			return
		}
		q.Arguments, _ = encode(map[string]string{"query": in.Query})
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		raw, e := c.execute(ctx, ct, cp, rule, q)
		cancel()
		c.mu.Lock()
		if e != nil {
			w.WriteHeader(502)
			return
		}
		now, p, e := c.lookup(in.Book)
		if e != nil || now.binding() != ct.binding() || cp.Rev != p.Rev {
			w.WriteHeader(409)
			return
		}
		var result struct {
			Contacts []contact `json:"contacts"`
		}
		if json.Unmarshal([]byte(raw), &result) != nil {
			w.WriteHeader(502)
			return
		}
		searched = result.Contacts
		c.rememberContacts(ct, cp, result.Contacts)
	}
	book, err := settings.Read[personBook](c.policyDir(), "people")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	targets, err := c.targets()
	if err != nil {
		w.WriteHeader(503)
		return
	}
	routes := map[string]target{}
	var options []peopleTarget
	for _, t := range targets {
		if !slices.Contains([]string{"gmail", "calendar", "slack", "github", "linear"}, t.Service) {
			continue
		}
		p, err := c.policy(t)
		if err != nil {
			continue
		}
		routes[t.ID] = t
		option := peopleTarget{ID: t.ID, Label: t.Name, Service: t.Service}
		for _, s := range c.people.recent {
			if s.account == t.ID && time.Since(s.at) < 30*time.Minute && s.binding == t.binding() && s.rev == p.Rev {
				if _, ok := permitted(t, p, turn.ToolQuery{Tool: s.tool}, false); ok {
					option.Seen = append(option.Seen, s.key)
				}
			}
		}
		options = append(options, option)
	}
	var contacts []contact
	if enabled {
		for _, x := range slices.Backward(c.people.contacts) {
			if x.book == in.Book && x.binding == ct.binding() && x.rev == cp.Rev && time.Since(x.at) < 30*time.Minute {
				contacts = append(contacts, x.contact)
			}
		}
	}
	// Bind the editor revision to grants as well as the link file. A stale
	// editor must not attach a previous workspace's identifiers to a new one.
	versions := []string{book.Rev, ct.binding(), cp.Rev}
	for _, opt := range options {
		versions = append(versions, routes[opt.ID].binding())
	}
	slices.Sort(versions)
	rev := digest(strings.Join(versions, "/"))
	if in.Action == "link" || in.Action == "remove" {
		if in.Rev != rev {
			w.WriteHeader(409)
			return
		}
		if in.Action == "link" {
			dst, ok := routes[in.Account]
			index := slices.IndexFunc(contacts, func(item contact) bool { return item.ID == in.Contact })
			key := normalizeKey(dst.Service, in.Key)
			if !ok || index < 0 || key == "" || len(book.Links) >= 500 {
				w.WriteHeader(422)
				return
			}
			if slices.ContainsFunc(book.Links, func(l personLink) bool { return l.Binding == dst.binding() && l.Key == key }) {
				w.WriteHeader(409)
				return
			}
			book.Links = append(book.Links, personLink{contacts[index].Organization, rand.Text(), in.Book, in.Contact, contacts[index].Name, in.Account, key, ct.binding(), dst.binding()})
		} else {
			index := slices.IndexFunc(book.Links, func(l personLink) bool { return l.ID == in.ID && l.Book == in.Book })
			if index < 0 {
				w.WriteHeader(409)
				return
			}
			book.Links = slices.Delete(book.Links, index, index+1)
		}
		book.Rev = rand.Text()
		if err := settings.Save(c.policyDir(), "people", book); err != nil {
			w.WriteHeader(503)
			return
		}
		if err := c.syncPeople(r.Context()); err != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
		return
	}
	if in.Action != "list" && in.Action != "search" {
		w.WriteHeader(400)
		return
	}
	var links []map[string]any
	for _, l := range book.Links {
		if l.Book != in.Book {
			continue
		}
		dst, ok := routes[l.Account]
		label := "Disconnected"
		if ok {
			label = fmt.Sprintf("%s · %s", dst.Service, dst.Name)
		}
		links = append(links, map[string]any{"id": l.ID, "name": l.Name, "key": l.Key, "account": l.Account, "label": label, "inactive": !enabled || !ok || dst.binding() != l.Binding || ct.binding() != l.BookBinding})
	}
	if in.Action == "search" {
		contacts = slices.DeleteFunc(contacts, func(it contact) bool {
			return !slices.ContainsFunc(searched, func(v contact) bool { return v.ID == it.ID })
		})
	}
	_ = json.MarshalWrite(w, map[string]any{"rev": rev, "enabled": enabled, "targets": options, "contacts": contacts, "links": links})
}

// Reuse account reads only within one locked projection. The next request
// must see any new binding, revoked grant or changed policy.
func (c *Service) linkLookup() func(string) (target, policy, error) {
	type result struct {
		loaded bool
		t      target
		p      policy
		err    error
	}
	var seen map[string]result
	var readErr error
	return func(id string) (target, policy, error) {
		if seen == nil {
			seen = make(map[string]result)
			var targets []target
			targets, readErr = c.targets()
			for _, t := range targets {
				if _, exists := seen[t.ID]; !exists {
					seen[t.ID] = result{t: t}
				}
			}
		}
		if readErr != nil {
			return target{}, policy{}, readErr
		}
		r, ok := seen[id]
		if !ok {
			return target{}, policy{}, errDenied
		}
		if !r.loaded {
			r.p, r.err = c.policy(r.t)
			r.loaded = true
			seen[id] = r
		}
		return r.t, r.p, r.err
	}
}

// Only owner-confirmed identities from current grants can annotate activity.
// A permission change invalidates previous evidence until access is restored.
func (c *Service) syncPeople(ctx context.Context) error {
	if c.ReplacePeople == nil {
		return nil
	}
	aliases := []integration.PersonAlias{}
	book, err := settings.Read[personBook](c.policyDir(), "people")
	if err != nil {
		return err
	}
	lookup := c.linkLookup()
	for _, l := range book.Links {
		dst, dp, err := lookup(l.Account)
		if err != nil || dst.binding() != l.Binding || dst.Entry.GrantID == "" {
			continue
		}
		if dst.Service == "calendar" && !dst.Entry.MatchGuests {
			continue
		}
		tool := map[string]string{"calendar": "list_events", "gmail": "search_threads", "slack": "slack_read_channel"}[dst.Service]
		if tool == "" {
			continue
		}
		if _, ok := permitted(dst, dp, turn.ToolQuery{Tool: tool}, true); !ok {
			continue
		}
		t, p, err := lookup(l.Book)
		if err != nil || t.binding() != l.BookBinding {
			continue
		}
		r, ok := permitted(t, p, turn.ToolQuery{Tool: "search_contacts"}, false)
		if !ok || r.Mode != "allow" {
			continue
		}
		guest := ""
		if dst.Service == "calendar" {
			guest = digest(l.ID)
		}
		aliases = append(aliases, integration.PersonAlias{Guest: guest, Connector: dst.Entry.ID, Principal: "mcp:" + dst.Entry.GrantID, Reference: strings.ToLower(l.Key), Person: digest(l.BookBinding + "/" + l.Contact), Label: l.Name, Organization: l.Organization})
	}
	c.mu.Unlock()
	defer c.mu.Lock()
	return c.ReplacePeople(ctx, aliases)
}

func (c *Service) SyncPeople(ctx context.Context) error {
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncPeople(ctx)
}
