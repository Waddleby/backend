package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
)

type changeFixture struct {
	eventFixture
	changed []string
	down    bool
}

func (f *changeFixture) GoogleChanged(_ context.Context, route, principal string) error {
	if f.down {
		return errors.New("worker restarting")
	}
	f.changed = append(f.changed, route+" "+principal)
	return nil
}

// Follow each product from registration to the check it brings forward.
func TestGoogleEvents(t *testing.T) {
	ctx := t.Context()
	c, mux := testServer(t)
	f := &changeFixture{}
	c.Store = f
	c.Google = &oauth2.Config{ClientID: "client", RedirectURL: "https://pip.example.com/oauth/google/callback"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	const account, topic, subscription = "google_1111111111111111", "projects/example/topics/events", "projects/example/subscriptions/events"
	if err := c.ConfigureMeetEvents(topic, subscription, `{"type":"service_account","client_email":"fixture@example.org","private_key":"unused"}`); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{account: {RefreshToken: "offline", AccessToken: "account"}}
	tools := map[string]string{"gmail": "search_threads", "calendar": "list_events", "drive": "list_recent_files", "tasks": "list_tasks"}
	enable := func(service string, on bool) {
		t.Helper()
		target, p, err := c.lookup(account + "." + service)
		if err != nil {
			t.Fatal(err)
		}
		p.Binding, p.Rev, p.Automation, p.Poll = target.binding(), service+strconv.FormatBool(on), on, on
		for i := range p.Tools {
			if p.Tools[i].Name == tools[service] {
				p.Tools[i].Mode = "allow"
			}
		}
		if err := settings.Save(c.policyDir(), "permissions-"+target.ID, p); err != nil {
			t.Fatal(err)
		}
	}
	scope := "https://www.googleapis.com/auth/"
	entry := settings.Entry{ID: account, Name: "Studio", GrantID: "studio", Token: `{"client_id":"client","refresh_token":"offline","scopes":["` + scope + `gmail.readonly","` + scope + `calendar.events.readonly","` + scope + `drive.readonly","` + scope + `tasks.readonly"]}`}
	for service := range tools {
		if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
			t.Fatal(err)
		}
		enable(service, true)
	}

	type channel struct{ ID, Type, Address, Token string }
	open := map[string]channel{}
	var calls, stopped []string
	var refuse bool
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer account" {
			t.Error("wrong account")
		}
		var data []byte
		if r.Body != nil {
			data, _ = io.ReadAll(r.Body)
		}
		op := r.Method + " " + r.URL.Path
		calls = append(calls, op)
		expires := strconv.FormatInt(time.Now().Add(6*24*time.Hour).UnixMilli(), 10)
		register := func(service string) string {
			var in channel
			if json.Unmarshal(data, &in, json.MatchCaseInsensitiveNames(true)) != nil || in.Type != "web_hook" {
				t.Error("channel", string(data))
			}
			open[service] = in
			return `{"id":"` + in.ID + `","resourceId":"` + service + `-resource","expiration":"` + expires + `"}`
		}
		out, status := "{}", 200
		switch op {
		case "GET /gmail/v1/users/me/profile":
			out = `{"emailAddress":"Mia@example.org"}`
		case "POST /gmail/v1/users/me/watch":
			if !strings.Contains(string(data), topic) || !strings.Contains(string(data), `"INBOX"`) {
				t.Error("wrong mailbox watch", string(data))
			}
			out = `{"historyId":"1","expiration":"` + expires + `"}`
			if refuse {
				status = 403
			}
		case "POST /calendar/v3/calendars/primary/events/watch":
			out = register("calendar")
		case "GET /drive/v3/changes/startPageToken":
			out = `{"startPageToken":"7"}`
		case "POST /drive/v3/changes/watch":
			if r.URL.Query().Get("pageToken") != "7" {
				t.Error("missing start token")
			}
			out = register("drive")
		case "POST /calendar/v3/channels/stop", "POST /drive/v3/channels/stop":
			stopped = append(stopped, string(data))
			status = 204
		default:
			t.Error("unexpected call", op)
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out))}, nil
	})
	sync := func() {
		t.Helper()
		if err := c.syncGoogleWatches(ctx); err != nil {
			t.Fatal(err)
		}
	}
	status := func(service string) string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.watches[account+"."+service].status()
	}
	call := func(service, state string, edit func(http.Header)) int {
		t.Helper()
		in := open[service]
		r := httptest.NewRequest("POST", strings.TrimPrefix(in.Address, "https://pip.example.com"), nil)
		r.Header.Set("X-Goog-Channel-ID", in.ID)
		r.Header.Set("X-Goog-Channel-Token", in.Token)
		r.Header.Set("X-Goog-Resource-ID", service+"-resource")
		r.Header.Set("X-Goog-Resource-State", state)
		if edit != nil {
			edit(r.Header)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}

	sync()
	if len(open) != 2 || !strings.HasPrefix(open["calendar"].Address, "https://pip.example.com/v1/hooks/"+account+".calendar/") || status("gmail") != "live" || status("calendar") != "pending" {
		t.Fatal("registration", open, status("gmail"), status("calendar"))
	}
	if slices.ContainsFunc(calls, func(s string) bool { return strings.Contains(s, "tasks") }) {
		t.Fatal("Tasks has no events")
	}
	before := len(calls)
	c.mu.Lock()
	c.watches = nil // A restart reads the saved registrations.
	c.mu.Unlock()
	sync()
	if len(calls) != before {
		t.Fatal("registered again", calls[before:])
	}

	// Google's first call confirms the address. Later ones bring a check forward.
	for _, service := range []string{"calendar", "drive"} {
		if code := call(service, "sync", nil); code != 200 || status(service) != "live" || len(f.changed) != 0 {
			t.Fatal("confirmation", service, code, f.changed)
		}
	}
	for _, header := range []string{"X-Goog-Channel-Id", "X-Goog-Channel-Token", "X-Goog-Resource-Id"} {
		if code := call("drive", "change", func(h http.Header) { h.Set(header, "guess") }); code != 404 {
			t.Fatal("accepted a forged call", header, code)
		}
	}
	if len(f.changed) != 0 {
		t.Fatal("forged call started a check")
	}
	f.down = true
	if code := call("calendar", "exists", nil); code != 503 {
		t.Fatal("Google would not retry", code)
	}
	f.down = false
	if call("calendar", "exists", nil) != 200 || call("drive", "change", nil) != 200 || !slices.Equal(f.changed, []string{account + ".calendar mcp:studio", account + ".drive mcp:studio"}) {
		t.Fatal("changes", f.changed)
	}

	// Gmail names a mailbox. Someone else's or an unreadable one is ignored.
	f.changed = nil
	for _, data := range []string{`{"emailAddress":"other@example.org","historyId":9}`, `nonsense`, `{"emailAddress":"mia@example.org","historyId":9}`} {
		var item meetMessage
		item.Message.Data = []byte(data)
		if err := c.receiveMail(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(f.changed, []string{account + ".gmail mcp:studio"}) {
		t.Fatal("mailbox", f.changed)
	}

	age := func(service string, by time.Duration, live bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		w := c.watches[account+"."+service]
		w.Created, w.Expires, w.Live = w.Created.Add(-by), w.Expires.Add(-by), live
		c.watches[account+"."+service] = w
	}
	// A registration near its end is replaced, and the old one is stopped.
	previous := open["drive"]
	age("drive", 6*24*time.Hour, true)
	sync()
	if open["drive"].ID == previous.ID || len(stopped) != 1 || !strings.Contains(stopped[0], previous.ID) {
		t.Fatal("renewal", stopped)
	}
	// An address Google cannot reach is given up for a while.
	age("drive", 5*time.Minute, false)
	sync()
	before = len(calls)
	sync()
	if status("drive") != "unavailable" || len(stopped) != 2 || len(calls) != before || call("drive", "change", nil) != 404 {
		t.Fatal("unreachable address", status("drive"), stopped)
	}
	// A refused mailbox keeps its regular check.
	refuse = true
	age("gmail", 25*time.Hour, true)
	sync()
	if status("gmail") != "live" {
		t.Fatal("a failed renewal dropped a working registration")
	}
	age("gmail", 6*24*time.Hour, true)
	c.mu.Lock()
	w := c.watches[account+".gmail"]
	w.Retry = time.Time{}
	c.watches[account+".gmail"] = w
	c.mu.Unlock()
	sync()
	if status("gmail") != "unavailable" || c.mailWatched() {
		t.Fatal("refused mailbox", status("gmail"))
	}

	// Turning automatic checks off ends the registration at once.
	enable("calendar", false)
	if code := call("calendar", "exists", nil); code != 404 {
		t.Fatal("accepted without consent", code)
	}
	sync()
	if len(stopped) != 3 {
		t.Fatal("still registered", stopped)
	}
}
