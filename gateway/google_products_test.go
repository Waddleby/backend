package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func TestGooglePolicyTransfer(t *testing.T) {
	c, _ := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	entry := settings.Entry{ID: "google_0123456789abcdef", Name: "Office", GrantID: "owner", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.readonly"]}`}
	if err := settings.Save(c.accountDir("gmail"), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	prior := googleTarget("gmail", entry)
	prior.URL = "https://gmailmcp.googleapis.com/mcp/v1"
	rules := []rule{{Name: "search_threads", Read: true, Mode: "allow"}, {Name: "list_labels", Read: true, Mode: "blocked"}}
	if err := settings.Save(c.policyDir(), "permissions-"+prior.ID, policy{Binding: prior.binding(), Rev: "one", Poll: true, Automation: true, Tools: rules}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.PrepareGoogle(); err != nil {
			t.Fatal(err)
		}
		acct, p, err := c.lookup(prior.ID)
		if err != nil || !p.Poll || !p.Automation || p.Rev != "one" || acct.URL != mailBase {
			t.Fatal("policy lost", err)
		}
		for _, r := range p.Tools {
			if r.Name != "search_threads" && r.Mode != "blocked" {
				t.Fatal("expanded", r.Name)
			}
		}
	}
	for _, service := range googleProducts {
		for _, scope := range productScopes(service, settings.Entry{Write: true, Filters: true}) {
			if (service == "tasks" && scope == scopePrefix+"tasks") || (service == "meet" && scope == scopePrefix+"meetings.space.readonly") || (service == "contacts" && scope == scopePrefix+"contacts.readonly") {
				continue
			}
			if name, ok := editorScopes[service]; ok && scope == scopePrefix+name {
				continue
			}
			if !strings.HasPrefix(scope, scopePrefix+service+".") {
				t.Fatal("unrelated scope", service)
			}
		}
	}
}

type googleTransport func(*http.Request) (*http.Response, error)

func (f googleTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGoogleLocalApproval(t *testing.T) {
	c, _ := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	e := settings.Entry{ID: "google_0123456789abcdef", Name: "Office", GrantID: "grant", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.modify"]}`}
	if err := settings.Save(c.accountDir("gmail"), "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{e.ID: {AccessToken: "fixture", RefreshToken: "offline"}}
	var calls atomic.Int32
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = googleTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "gmail.googleapis.com" || req.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong destination")
			return nil, io.EOF
		}
		calls.Add(1)
		out := "{}"
		switch req.URL.Path {
		case "/gmail/v1/users/me/drafts":
			if req.Method != "POST" {
				t.Error("wrong method")
			}
		case "/gmail/v1/users/me/messages":
			v := req.URL.Query()
			if v.Get("fields") != "messages(id)" || v.Get("maxResults") != "10" || v.Get("labelIds") != "INBOX" || !strings.HasPrefix(v.Get("q"), "after:") {
				t.Error("wrong welcome scope")
			}
			out = `{"messages":[{"id":"one"}]}`
		case "/gmail/v1/users/me/messages/one":
			if req.URL.Query().Get("format") != "metadata" || strings.Contains(req.URL.RawQuery, "body") {
				t.Error("not headers only")
			}
			out = `{"id":"one","threadId":"thread","labelIds":["INBOX"],"snippet":"SECRET","payload":{"headers":[{"name":"Subject","value":"Agenda"}]}}`
		case "/gmail/v1/users/me/profile":
			// Only to say which address a draft would come from.
			calls.Add(-1)
			out = `{"emailAddress":"lea@studio.example"}`
		default:
			t.Error("wrong URL")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out))}, nil
	})
	id := e.ID + ".gmail"
	_, p, err := c.lookup(id)
	if err != nil || len(p.Tools) == 0 || p.Poll || p.Automation {
		t.Fatal("missing defaults", err)
	}
	modes := map[string]string{}
	for _, r := range p.Tools {
		modes[r.Name] = r.Mode
	}
	if modes["list_labels"] != "allow" || modes["get_message"] != "ask" || modes["trash_thread"] != "blocked" || modes["create_draft"] != "ask" {
		t.Fatal("defaults", modes)
	}
	if c.changePolicy(t.Context(), gatewayEdit{ID: id, Rev: p.Rev, Action: "discover"}) == nil {
		t.Fatal("discovery allowed")
	}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: "create_draft", Arguments: `{"to":"test@example.com","subject":"Test","body":"hi"}`}
	if _, err := c.Invoke(t.Context(), turn.Scope{Topic: "chat"}, q); err != nil || calls.Load() != 0 {
		t.Fatal("review missing", err)
	}
	for _, v := range c.reviews {
		if from := v.Card.Fields[0]; from.Label != "From" || from.Value != "lea@studio.example" {
			t.Fatal("the owner cannot see who writes", v.Card.Fields)
		}
	}
	// A label must not pass for the address that writes.
	c.mu.Lock()
	known := c.addresses
	c.addresses = nil
	target, policy, _ := c.lookup(id)
	unnamed := c.present(target, policy, rule{Mode: "ask", Name: "create_draft"}, q, "chat").Fields[0]
	c.addresses = known
	c.mu.Unlock()
	if unnamed.Label != "From" || unnamed.Value != "Address not confirmed. Account “"+target.Name+"”" {
		t.Fatal(unnamed)
	}
	for ticket := range c.reviews {
		if state, err := verdict(t, c, "approve", ticket); err != nil || state != "done" {
			t.Fatal(state, err)
		}
		if _, err := verdict(t, c, "approve", ticket); err == nil {
			t.Fatal("approval reused")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("wrong approval count")
	}
	sc := turn.Scope{Topic: "main", Scheduled: true, Routes: map[string]string{id: p.Rev}}
	q = turn.ToolQuery{Action: turn.WelcomeInbox, Account: id, Tool: "search_threads"}
	if _, err := c.Invoke(t.Context(), sc, q); err == nil {
		t.Fatal("no automation consent")
	}
	if err := c.changePolicy(t.Context(), gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Modes: modes, Poll: true, Automation: true}); err != nil {
		t.Fatal(err)
	}
	_, p, _ = c.lookup(id)
	sc.Routes[id] = p.Rev
	if data, err := c.Invoke(t.Context(), sc, q); err != nil || !strings.Contains(data, "Agenda") || strings.Contains(data, "SECRET") {
		t.Fatal("headers", err)
	}
	q.Action = "call_mcp_tool"
	q.Arguments = `{"query":"all"}`
	if _, err := c.Invoke(t.Context(), sc, q); err == nil || calls.Load() != 3 {
		t.Fatal("unrestricted welcome access")
	}
}

func TestGoogleAPICatalog(t *testing.T) {
	for service, tools := range googleTools {
		names := map[string]bool{}
		for _, spec := range tools {
			if names[spec.name] || !json.Valid(spec.schema()) {
				t.Fatal(service, spec.name)
			}
			names[spec.name] = true
			if spec.mode == "allow" && !(target{Service: service}).read(mcpclient.Tool{Name: spec.name}) {
				t.Fatal("unsafe default")
			}
			if _, err := parseGoogle(service, spec.name, `{"endpoint":"https://other.example"}`); err == nil {
				t.Fatal("accepted custom endpoint")
			}
		}
	}
	for _, raw := range []string{`{"fileId":"../foo"}`, `{"fileId":"%2F"}`, `{"fileId":"id","fileId":"other"}`, `{"fileId":true}`} {
		if _, err := parseGoogle("drive", "read_file_content", raw); err == nil {
			t.Fatal("unsafe id")
		}
	}
}

func TestRecapAccessIsScoped(t *testing.T) {
	c, _ := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	install := func(service, id string, names ...string) string {
		entry := settings.Entry{ID: id, Name: "Studio", GrantID: id, Token: `{"client_id":"client","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/calendar.events.readonly","https://www.googleapis.com/auth/drive.readonly","https://www.googleapis.com/auth/gmail.readonly","https://www.googleapis.com/auth/meetings.space.readonly"]}`}
		if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
			t.Fatal(err)
		}
		route := id + "." + service
		target, _, err := c.lookup(route)
		if err != nil {
			t.Fatal(err)
		}
		p := policy{Rev: "initial", Binding: target.binding(), Automation: true}
		for _, n := range names {
			p.Tools = append(p.Tools, rule{Name: n, Read: true, Mode: "allow"})
		}
		if err := settings.Save(c.policyDir(), "permissions-"+route, p); err != nil {
			t.Fatal(err)
		}
		return route
	}
	cal := install("calendar", "google_0123456789abcdef", "list_events")
	drive := install("drive", "google_0000000000000000", "read_file_content", "search_files", "get_file_metadata")
	gmail := install("gmail", "google_1111111111111111", "search_threads")
	edit := gatewayEdit{Action: "save", ID: cal, Rev: "initial", Automation: true, Poll: true, Notes: gmail, Modes: map[string]string{"list_events": "allow"}}
	_, initial, _ := c.lookup(cal)
	for _, r := range initial.Tools {
		edit.Modes[r.Name] = r.Mode
	}
	if c.changePolicy(ctx, edit) == nil {
		t.Fatal("accepted unrelated account")
	}
	edit.Notes = drive
	if err := c.changePolicy(ctx, edit); err != nil {
		t.Fatal(err)
	}
	_, p, _ := c.lookup(cal)
	sc := turn.Scope{Scheduled: true, Topic: "main", Routes: map[string]string{drive: "initial", cal: p.Rev}, Calendar: cal}
	catalog, err := c.Invoke(ctx, sc, turn.ToolQuery{Action: "list_mcp_tools"})
	if err != nil || !strings.Contains(catalog, "read_file_content") || strings.Contains(catalog, "get_file_metadata") || strings.Contains(catalog, "search_threads") {
		t.Fatal("wrong recap scope", err)
	}
	q := turn.ToolQuery{Action: "inspect_mcp_tool", Account: drive, Tool: "search_files"}
	if _, err = c.Invoke(ctx, sc, q); err != nil {
		t.Fatal(err)
	}
	sc.Routes[drive] = "changed"
	if _, err = c.Invoke(ctx, sc, q); err == nil {
		t.Fatal("stale grant")
	}
	first := turn.Scope{Scheduled: true, Topic: "main", Routes: map[string]string{gmail: "initial"}}
	if _, err = c.Invoke(ctx, first, q); err == nil {
		t.Fatal("review reached unselected Drive")
	}
	meet := install("meet", "google_2222222222222222", "read_meet_transcript", "check_meet_transcript")
	edit.Notes, edit.Rev = meet, p.Rev
	if err := c.changePolicy(ctx, edit); err != nil {
		t.Fatal(err)
	}
	_, p, _ = c.lookup(cal)
	sc.Routes = map[string]string{meet: "initial", cal: p.Rev}
	catalog, err = c.Invoke(ctx, sc, turn.ToolQuery{Action: "list_mcp_tools"})
	if err != nil || !strings.Contains(catalog, "read_meet_transcript") || strings.Contains(catalog, "check_meet_transcript") || strings.Contains(catalog, drive) {
		t.Fatal("unexpected Meet scope", err)
	}
	if _, err := c.Invoke(ctx, sc, q); err == nil {
		t.Fatal("Meet recap reached Drive")
	}
	sc.Routes[meet] = "stale"
	if _, err := c.Invoke(ctx, sc, turn.ToolQuery{Action: "list_mcp_tools"}); err == nil {
		t.Fatal("accepted stale Meet binding")
	}
}

// Exercise the routes that used to depend on MCP discovery or an extra
// provider challenge. Only synthetic envelopes and document text are used.
func TestGoogleAPIRoutes(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls atomic.Int32
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		q := r.URL.Query()
		if r.URL.Scheme != "https" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong credentials")
		}
		var out string
		switch r.Method + " " + r.URL.Host + r.URL.Path {
		case "GET gmail.googleapis.com/gmail/v1/users/me/threads":
			if q.Get("q") != "in:inbox" || q.Get("fields") != "threads(id),nextPageToken" {
				t.Error("query or privacy boundary")
			}
			out = `{"threads":[{"id":"AAA","snippet":"private"}],"nextPageToken":"more"}`
		case "GET gmail.googleapis.com/gmail/v1/users/me/threads/AAA":
			if q.Get("format") != "metadata" || strings.Contains(q.Get("fields"), "body") {
				t.Error("body requested during metadata search")
			}
			out = `{"messages":[{"id":"BBB","threadId":"AAA","payload":{"headers":[{"name":"Subject","value":"Budget"}]}},{"id":"CCC","threadId":"AAA","labelIds":["DRAFT"],"payload":{"headers":[{"name":"Subject","value":"private"}]}}]}`
		case "GET www.googleapis.com/calendar/v3/calendars/primary/events":
			if q.Get("timeMin") != "2027-01-22T09:00:00+01:00" || q.Get("timeMax") != "2027-01-24T09:00:00+01:00" || strings.Contains(q.Get("fields"), "attendees") {
				t.Error("incorrect time window or field selection")
			}
			out = `{"items":[{"id":"meeting"}]}`
		case "POST www.googleapis.com/calendar/v3/freeBusy":
			out = `{"calendars":{"primary":{"busy":[{"start":"2027-01-22T08:00:00Z","end":"2027-01-22T08:30:00Z"}]},"guest@example.org":{"busy":[{"start":"2027-01-22T08:45:00Z","end":"2027-01-22T09:00:00Z"}]}}}`
		case "GET www.googleapis.com/drive/v3/files":
			if strings.Contains(q.Get("fields"), "content") || q.Get("orderBy") != "modifiedTime desc" || q.Get("q") != "trashed = false" {
				t.Error("Drive listing")
			}
			out = `{"files":[{"id":"doc","name":"Roadmap","modifiedTime":"2027-01-12T09:00:00Z"}]}`
		case "GET www.googleapis.com/drive/v3/files/doc":
			out = `{"mimeType":"application/vnd.google-apps.document"}`
		case "GET www.googleapis.com/drive/v3/files/doc/export":
			if q.Get("mimeType") != "text/plain" {
				t.Error("unexpected export")
			}
			out = "Meeting notes"
		case "GET www.googleapis.com/drive/v3/files/doc/comments":
			out = `{"comments":[{"id":"thread"}]}`
		default:
			t.Error("unexpected route", r.Method, r.URL.Path)
			return nil, io.EOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out))}, nil
	})
	g := googleReader{token: "fixture", current: func() bool { return true }}
	for _, item := range []struct{ service, tool, args, expected string }{
		{"gmail", "search_threads", `{"query":"in:inbox"}`, "Budget"},
		{"calendar", "list_events", `{"startTime":"2027-01-22T09:00"}`, "meeting"},
		{"calendar", "suggest_time", `{"attendeeEmails":["guest@example.org"],"durationMinutes":30,"startTime":"2027-01-22T08:00:00Z","endTime":"2027-01-22T10:00:00Z"}`, "10:00:00+01:00"},
		{"drive", "list_recent_files", `{"pageSize":20,"orderBy":"lastModified","excludeContentSnippets":true}`, "Roadmap"},
		{"drive", "read_file_content", `{"fileId":"doc"}`, "Meeting notes"},
		{"drive", "list_file_comments", `{"fileId":"doc"}`, "thread"},
	} {
		got, err := g.google(t.Context(), item.service, item.tool, item.args, "Europe/Zurich")
		if err != nil || !strings.Contains(got, item.expected) || strings.Contains(got, "private") {
			t.Error(item.tool, got, err)
		}
	}
	before := calls.Load()
	for _, args := range []string{`{"messageId":"a","addLabelIds":["TRASH"]}`, `{"messageId":"a","removeLabelIds":["SPAM"]}`} {
		if _, err := g.google(t.Context(), "gmail", "update_message_labels", args, ""); err == nil {
			t.Error("bypassed a sensitive permission")
		}
	}
	if calls.Load() != before {
		t.Error("unauthorized call")
	}
	var checks int
	g.current = func() bool { checks++; return checks == 1 }
	if _, err := g.google(t.Context(), "drive", "read_file_content", `{"fileId":"doc"}`, ""); err == nil || calls.Load() != before+1 {
		t.Fatal("reauthorization not checked before export")
	}
}

func TestEditorSetup(t *testing.T) {
	c, _ := testServer(t)
	c.Google = &oauth2.Config{ClientID: "fixture"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	panel, err := c.snapshot(nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"docs": "documents", "sheets": "spreadsheets", "slides": "presentations"} {
		group, ok := panel.Groups[id]
		if !ok || !group.Form.Valid() || group.Form.Icon != id || group.Form.Authorization != "oauth" {
			t.Fatal("missing editor setup", id)
		}
		scopes := productScopes(id, settings.Entry{})
		if len(scopes) != 1 || scopes[0] != scopePrefix+scope+".readonly" {
			t.Fatal("read-only access expanded", id)
		}
		target := googleTarget(id, settings.Entry{Token: `{"scopes":["` + scopes[0] + `"]}`})
		rules := googlePolicy(target, policy{}).Tools
		if len(rules) == 0 {
			t.Fatal("missing tools", id)
		}
		for _, r := range rules {
			want := "blocked"
			if r.Read {
				want = "ask"
			}
			if r.Mode != want || (target.restriction(r.Tool) == "") != r.Read {
				t.Fatal("incorrect editor default", id, r.Name, r.Mode)
			}
		}
		editable := googleTarget(id, settings.Entry{Write: true, Token: `{"scopes":["` + scopePrefix + scope + `"]}`})
		for _, rule := range googlePolicy(editable, policy{}).Tools {
			if rule.Mode != "ask" || rule.Locked != "" {
				t.Fatal("approval required for editor tools", id, rule.Name)
			}
		}

	}
}

func TestUnrelatedGrantDuringRefresh(t *testing.T) {
	c := Service{Google: &oauth2.Config{ClientID: "fixture", Endpoint: oauth2.Endpoint{TokenURL: "https://fixture.invalid/token", AuthStyle: oauth2.AuthStyleInParams}}}
	account := func(id string) target {
		return googleTarget("gmail", settings.Entry{ID: id, Token: `{"client_id":"fixture","refresh_token":"old"}`})
	}
	c.oauth.items = map[string]*oauth2.Token{"ready": {AccessToken: "cached", RefreshToken: "old"}}
	started, release := make(chan struct{}), make(chan struct{})
	old := http.DefaultTransport
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return nil, context.Canceled
	})
	done := make(chan error, 1)
	go func() { _, err := c.accountToken(t.Context(), account("slow")); done <- err }()
	defer func() {
		close(release)
		err := <-done
		http.DefaultTransport = old
		if !errors.Is(err, context.Canceled) {
			t.Error("expected canceled refresh", err)
		}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh never started")
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if token, err := c.accountToken(ctx, account("ready")); err != nil || token != "cached" {
		t.Fatal("cached account blocked", err)
	}
}
