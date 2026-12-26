package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func TestDailyConnectors(t *testing.T) {
	c, mux := testServer(t)
	for id, fields := range map[string]settings.Values{
		"weather":  {"name": "Bern", "point": "46.95,7.44", "apiKey": "fictional-weather"},
		"maps":     {"name": "Station", "point": "46.95,7.44", "mode": "Walking"},
		"holidays": {"name": "Office", "region": "CH-BE", "observe": true},
		"sbb":      {"name": "Commuting", "origin": "Bern"},
	} {
		if !settings.Definition(id).Valid() {
			t.Fatal(id)
		}
		send(t, mux, "fixture-session", &change{Service: id, Entry: fields}, 204)
	}
	raw, _ := io.ReadAll(send(t, mux, "fixture-session", nil, 200).Body)
	if strings.Contains(string(raw), "fictional-weather") {
		t.Fatal("secret leaked")
	}
	// Without a key there is no map to unlock.
	access := httptest.NewRecorder()
	c.mapAccess(access, httptest.NewRequest("GET", "/v1/settings/map", nil))
	if access.Code != 404 {
		t.Fatal("map access without a key", access.Code)
	}
	list, err := c.Invoke(t.Context(), turn.Scope{Topic: "main"}, turn.ToolQuery{Action: "list_mcp_tools"})
	var accounts []turn.ToolAccount
	if err != nil || json.Unmarshal([]byte(list), &accounts) != nil || len(accounts) != 4 {
		t.Fatal(list, err)
	}
	var rail turn.ToolAccount
	for _, a := range accounts {
		if len(a.Read) == 0 || a.Poll || a.Principal == "" {
			t.Fatal("unexpected access", a)
		}
		if a.Service == "sbb" {
			rail = a
		}
		if _, e := c.Invoke(t.Context(), turn.Scope{Scheduled: true}, turn.ToolQuery{Account: a.ID, Action: "call_mcp_tool", Tool: turn.PollTool(a.Service), Arguments: "{}"}); e == nil {
			t.Fatal("ungranted scheduled access")
		}
	}
	// Event addresses are read only for a permitted profile that needs them.
	dir := c.accountDir("sbb")
	file, err := settings.Read[settings.File](dir, "config")
	if err != nil {
		t.Fatal(err)
	}
	file.Entries[0].Values = map[string]any{"home": "Bundesplatz 3, Bern", "leave": true}
	if err := settings.Save(dir, "config", file); err != nil {
		t.Fatal(err)
	}
	if c.wantsPlaces() {
		t.Fatal("reads places without permission")
	}
	_, p, err := c.lookup(rail.ID)
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]string{"check_journeys": "allow", "list_tickets": "allow", "find_journeys": "allow"}
	if err = c.changePolicy(t.Context(), gatewayEdit{Action: "save", ID: rail.ID, Rev: p.Rev, Poll: true, Automation: true, Modes: modes}); err != nil {
		t.Fatal(err)
	}
	if !c.wantsPlaces() {
		t.Fatal("ignores a complete profile")
	}
	// The worker's departure check goes through the same scope as a poll. It
	// may use this one extra read and only while the owner wants it.
	_, p, _ = c.lookup(rail.ID)
	old := http.DefaultTransport
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if q := r.URL.Query(); r.URL.Host != "transport.opendata.ch" || q.Get("from") != "Bundesplatz 3, Bern" || q.Get("to") != "Sechseläutenplatz 1, Zürich" || q.Get("isArrivalTime") != "1" {
			t.Error("wrong journey", r.URL)
		}
		return gmailResponse(200, `{"connections":[{"from":{"station":{"name":"Bern, Bundesplatz 3"},"departureTimestamp":1798884000},"to":{"station":{"name":"Zürich, Sechseläutenplatz 1"},"arrivalTimestamp":1798888980},"products":["IC 1"],"transfers":0}]}`), nil
	})
	worker := turn.Scope{Scheduled: true, PollRevision: p.Rev}
	journey := turn.ToolQuery{Action: "call_mcp_tool", Account: rail.ID, Tool: "find_journeys", Arguments: `{"origin":"home","destination":"Sechseläutenplatz 1, Zürich","arriveBy":"2027-01-02T14:00:00+01:00"}`}
	data, err := c.Invoke(t.Context(), worker, journey)
	var found daily.Result
	if err != nil || json.Unmarshal([]byte(data), &found) != nil || len(found.Trips) != 1 || found.Trips[0].Destination != "Zürich, Sechseläutenplatz 1" {
		t.Fatal("the departure check is blocked", data, err)
	}
	http.DefaultTransport = old
	other := journey
	other.Tool, other.Arguments = "list_tickets", "{}"
	stale := worker
	stale.PollRevision = "older"
	for _, tc := range []struct {
		scope turn.Scope
		query turn.ToolQuery
	}{{worker, other}, {stale, journey}, {turn.Scope{Scheduled: true}, journey}} {
		if _, err := c.Invoke(t.Context(), tc.scope, tc.query); err == nil {
			t.Fatal("worker scope widened", tc.query.Tool)
		}
	}
	file.Entries[0].Values = map[string]any{"home": "Bundesplatz 3, Bern"}
	if err := settings.Save(dir, "config", file); err != nil {
		t.Fatal(err)
	}
	_, p, _ = c.lookup(rail.ID)
	if err = c.changePolicy(t.Context(), gatewayEdit{Action: "save", ID: rail.ID, Rev: p.Rev, Poll: true, Automation: true, Modes: modes}); err != nil {
		t.Fatal(err)
	}
	_, p, _ = c.lookup(rail.ID)
	worker.PollRevision = p.Rev
	if _, err := c.Invoke(t.Context(), worker, journey); err == nil || c.wantsPlaces() {
		t.Fatal("departure check without the owner's switch")
	}
	post := func(req travelRequest, token string, status int) travelPage {
		t.Helper()
		body, _ := json.Marshal(req)
		r := httptest.NewRequest("POST", "https://console.example/v1/settings/journeys", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Waddleby-Contract", "v1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s got %d want %d", req.Action, w.Code, status)
		}
		var result travelPage
		if status == 200 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid response")
		}
		return result
	}
	post(travelRequest{Action: "profiles"}, "unknown", 401)
	token, revoke := pairDevice(t, mux)
	profiles := post(travelRequest{Action: "profiles"}, token, 200)
	if len(profiles.Profiles) != 4 {
		t.Fatal(profiles)
	}
	_, p, _ = c.lookup(rail.ID)
	d := time.Now().Add(4 * time.Hour)
	trip := &daily.Trip{Origin: "Bern", Destination: "Thun", Train: "IC 6", Departure: d.Format(time.RFC3339), Arrival: d.Add(time.Hour).Format(time.RFC3339)}
	req := travelRequest{Account: rail.ID, Revision: p.Rev, Action: "watch", Trip: trip}
	post(req, token, 200)
	post(req, token, 409)
	_, p, _ = c.lookup(rail.ID)
	if !p.Poll {
		t.Fatal("lost permission")
	}
	post(travelRequest{Action: "stop", Account: rail.ID, Revision: p.Rev}, "fixture-session", 200)
	revoke()
	post(req, token, 401)
	_, p, _ = c.lookup(rail.ID)
	post(travelRequest{Action: "import", Account: rail.ID, Revision: p.Rev, Text: "Streckenbillett\nBern\nThun\n2. Klasse\nCHF 10.00\nGültig: 11.01.2027 00:00"}, "fixture-session", 200)
	_, p, _ = c.lookup(rail.ID)
	data, e := c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: p.Rev}, turn.ToolQuery{Action: "call_mcp_tool", Account: rail.ID, Tool: "check_journeys", Arguments: "{}"})
	if e != nil || !strings.Contains(data, "Streckenbillett") {
		t.Fatal(data, e)
	}
}

func TestSBBMailboxPermissions(t *testing.T) {
	c, mux := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	box := settings.Entry{ID: "google_0123456789abcdef", Name: "Fictional", GrantID: "grant", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.readonly"]}`}
	if err := settings.Save(c.accountDir("gmail"), "config", settings.File{Entries: []settings.Entry{box}}); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{box.ID: {AccessToken: "fixture", RefreshToken: "offline"}}
	mailID := box.ID + ".gmail"
	send(t, mux, "fixture-session", &change{Service: "sbb", Entry: settings.Values{"name": "Commute", "gmail": mailID}}, 204)
	profiles, err := settings.Read[settings.File](c.accountDir("sbb"), "config")
	if err != nil || len(profiles.Entries) != 1 {
		t.Fatal(err)
	}
	rail := profiles.Entries[0].ID
	set := func(id, tool, mode string) {
		t.Helper()
		_, p, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		modes := map[string]string{}
		for _, r := range p.Tools {
			modes[r.Name] = r.Mode
		}
		modes[tool] = mode
		if err = c.changePolicy(t.Context(), gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Modes: modes, Automation: true, Poll: id == rail}); err != nil {
			t.Fatal(err)
		}
	}
	set(rail, "check_journeys", "allow")
	calls := 0
	prior := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prior })
	http.DefaultTransport = googleTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "gmail.googleapis.com" || req.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("unexpected destination")
		}
		calls++
		var body string
		switch req.URL.Path {
		case "/gmail/v1/users/me/messages":
			if req.URL.Query().Get("maxResults") != "10" || !strings.Contains(req.URL.Query().Get("q"), "from:sbb.ch") {
				t.Fatal("broad query")
			}
			body = `{"messages":[{"id":"one"},{"id":"two"}]}`
		case "/gmail/v1/users/me/messages/one", "/gmail/v1/users/me/messages/two":
			email := "receipt@sbb.ch"
			name := "Bern"
			if strings.HasSuffix(req.URL.Path, "two") {
				email = "receipt@sbb.ch.invalid"
				name = "Luzern"
			}
			data := base64.RawURLEncoding.EncodeToString([]byte("Fictional Person\nStreckenbillett\n" + name + "\nThun\n2. Klasse\nCHF 10.00\nGültig: 11.01.2027 00:00"))
			body = `{"id":"` + path.Base(req.URL.Path) + `","labelIds":["INBOX"],"payload":{"mimeType":"text/plain","headers":[{"name":"From","value":"` + email + `"}],"body":{"data":"` + data + `"}}}`
		default:
			t.Fatal("unexpected read")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	check := func(want bool, n int) {
		t.Helper()
		_, p, _ := c.lookup(rail)
		data, e := c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: p.Rev}, turn.ToolQuery{Action: "call_mcp_tool", Account: rail, Tool: "check_journeys", Arguments: "{}"})
		if e != nil || strings.Contains(data, "Bern") != want || strings.Contains(data, "Luzern") || strings.Contains(data, "Person") || calls != n {
			t.Fatal("unexpected mailbox result", calls, e, data)
		}
	}
	check(false, 0)
	set(mailID, "get_message", "allow")
	check(true, 3)
	check(true, 3)
	set(mailID, "get_message", "blocked")
	check(false, 3)
}
