package gateway

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func gmailResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func TestGmailRESTGrant(t *testing.T) {
	c, _ := testServer(t)
	c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "fixture"}}})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{}
	var f settings.File
	for i, name := range []string{"Work", "Personal"} {
		e := settings.Entry{ID: fmt.Sprintf("google_%016d", i), Name: name, GrantID: name, Token: fmt.Sprintf(`{"client_id":"fixture","refresh_token":"%s","scopes":["https://www.googleapis.com/auth/gmail.readonly"]}`, name)}
		f.Entries = append(f.Entries, e)
		c.oauth.items[e.ID] = &oauth2.Token{AccessToken: "access-" + name, RefreshToken: name}
	}
	if err := settings.Save(c.accountDir("gmail"), "config", f); err != nil {
		t.Fatal(err)
	}
	id := f.Entries[0].ID + ".gmail"
	target, _, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	p := policy{Binding: target.binding(), Rev: "A", Poll: true, Automation: true, Tools: []rule{{Mode: "allow", Name: "search_threads", Read: true}}}
	save := func() {
		t.Helper()
		if err := settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
			t.Fatal(err)
		}
	}
	save()
	var reads, addressReads atomic.Int32
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		reads.Add(1)
		if r.Method != "GET" || r.URL.Host != "gmail.googleapis.com" || r.Header.Get("Authorization") != "Bearer access-Work" || r.Body != nil {
			t.Error("unscoped request")
			return nil, io.EOF
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/gmail/v1/users/me/profile":
			if q.Get("fields") == "emailAddress" {
				reads.Add(-1)
				addressReads.Add(1)
				return gmailResponse(200, `{"emailAddress":"work@example.org"}`), nil
			}
			if q.Get("fields") != "historyId" {
				t.Error("requested unnecessary profile data")
			}
			return gmailResponse(200, `{"historyId":"100"}`), nil
		case "/gmail/v1/users/me/history":
			if q.Get("historyTypes") != "messageAdded" || q.Get("startHistoryId") != "100" || q.Get("labelId") != "INBOX" {
				t.Error("history query")
			}
			if q.Get("pageToken") == "next" {
				return gmailResponse(200, `{"historyId":"139"}`), nil
			}
			return gmailResponse(200, `{"historyId":"130","nextPageToken":"next","history":[{"messagesAdded":[{"message":{"id":"one"}},{"message":{"id":"archived"}},{"message":{"id":"gone"}}]}]}`), nil
		case "/gmail/v1/users/me/messages/one":
			if q.Get("format") != "metadata" || strings.Join(q["metadataHeaders"], ",") != "From,Subject,List-Id,List-Unsubscribe,Precedence,Auto-Submitted" || q.Get("fields") != "id,threadId,labelIds,payload(headers(name,value))" {
				t.Error("excess message access")
			}
			return gmailResponse(200, `{"id":"one","threadId":"group","labelIds":["INBOX"],"snippet":"not allowed","payload":{"headers":[{"name":"From","value":"Sender <sender@example.org>"},{"name":"subject","value":"New\r\nmessage"}]}}`), nil
		case "/gmail/v1/users/me/messages/archived":
			return gmailResponse(200, `{"id":"archived","threadId":"group","labelIds":["ALL"]}`), nil
		case "/gmail/v1/users/me/messages/gone":
			return gmailResponse(404, ""), nil
		default:
			t.Error("unexpected call")
			return nil, io.EOF
		}
	})
	scope := turn.Scope{Scheduled: true, PollRevision: "A"}
	q := turn.ToolQuery{Action: turn.GmailPoll, Account: id, Tool: "search_threads", Arguments: "{}"}
	for _, bad := range []turn.Scope{{Topic: "chat"}, {Scheduled: true, Topic: "task", PollRevision: "A"}, {Scheduled: true, PollRevision: "old"}} {
		if _, err := c.Invoke(t.Context(), bad, q); err == nil {
			t.Fatal("wrong caller")
		}
	}
	if _, err := c.Invoke(t.Context(), turn.Scope{Topic: "chat"}, turn.ToolQuery{Action: turn.GmailSenderCheck, Account: id, Tool: q.Tool, Arguments: "one"}); err == nil {
		t.Fatal("a conversation looked up a sender")
	}
	for _, other := range []turn.ToolQuery{{Action: q.Action, Account: f.Entries[1].ID + ".gmail", Tool: q.Tool, Arguments: "{}"}, {Action: q.Action, Account: id, Tool: q.Tool, Arguments: `{"query":"in:anywhere"}`}} {
		if _, err := c.Invoke(t.Context(), scope, other); err == nil {
			t.Fatal("unapproved read")
		}
	}
	if reads.Load() != 0 {
		t.Fatal("rejection after provider call")
	}
	run := func(req turn.GmailRequest) turn.GmailPage {
		t.Helper()
		q.Arguments, _ = encode(req)
		raw, err := c.Invoke(t.Context(), scope, q)
		var page turn.GmailPage
		if err != nil || json.Unmarshal([]byte(raw), &page) != nil || strings.Contains(raw, "not allowed") {
			t.Fatal("poll failed or leaked content", err)
		}
		return page
	}
	baseline := run(turn.GmailRequest{})
	if baseline.Cursor.HistoryID != "100" || len(baseline.Messages) != 0 || reads.Load() != 1 {
		t.Fatal("initialization should be silent")
	}
	page := run(turn.GmailRequest{Cursor: baseline.Cursor})
	if page.Cursor.HistoryID != "100" || page.Cursor.PageToken != "next" || len(page.Messages) != 1 || page.Messages[0].Subject != "New message" || page.Messages[0].From != "sender@example.org" {
		t.Fatal("incorrect page", page)
	}
	end := run(turn.GmailRequest{Cursor: page.Cursor})
	if end.Cursor.HistoryID != "139" || end.Cursor.More() {
		t.Fatal("missed checkpoint")
	}
	// The worker's checks learn the address once. No conversation does.
	for _, tc := range []struct {
		scope turn.Scope
		want  bool
	}{{turn.Scope{Scheduled: true}, true}, {turn.Scope{Topic: "chat"}, false}, {turn.Scope{Scheduled: true, Topic: "job"}, false}} {
		list, err := c.Invoke(t.Context(), tc.scope, turn.ToolQuery{Action: "list_mcp_tools"})
		if err != nil || strings.Contains(list, "work@example.org") != tc.want || addressReads.Load() != 1 {
			t.Fatal("account address", tc.scope, err)
		}
	}
	p.Poll = false
	save()
	if _, err = c.Invoke(t.Context(), scope, q); err == nil {
		t.Fatal("disabled polling")
	}
}
func TestGmailExpiryAndRetry(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	since := time.Unix(1700000120, 0)
	var profileCalls atomic.Int32
	var limited atomic.Bool
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/gmail/v1/users/me/history":
			return gmailResponse(404, "expired"), nil
		case "/gmail/v1/users/me/profile":
			profileCalls.Add(1)
			return gmailResponse(200, `{"historyId":"200"}`), nil
		case "/gmail/v1/users/me/messages":
			if q.Get("labelIds") != "INBOX" || q.Get("q") != "after:1700000000" || profileCalls.Load() != 1 {
				t.Error("recovery window changed")
			}
			if q.Get("pageToken") == "p" {
				return gmailResponse(200, `{"messages":[{"id":"recovered"}]}`), nil
			}
			return gmailResponse(200, `{"nextPageToken":"p"}`), nil
		case "/gmail/v1/users/me/messages/recovered":
			if !limited.Swap(true) {
				r := gmailResponse(429, "sensitive provider detail")
				r.Header.Set("Retry-After", "360")
				return r, nil
			}
			return gmailResponse(200, `{"id":"recovered","threadId":"thread","labelIds":["INBOX"]}`), nil
		default:
			return nil, io.EOF
		}
	})
	reader := googleReader{token: "fixture", current: func() bool { return true }}
	first, err := reader.page(t.Context(), turn.GmailRequest{Since: since, Cursor: turn.GmailCursor{HistoryID: "1"}})
	if err != nil || !first.Cursor.Recovery || first.Cursor.PageToken != "p" || first.Cursor.HistoryID != "200" {
		t.Fatal(first, err)
	}
	req := turn.GmailRequest{Since: since, Cursor: first.Cursor}
	failed, err := reader.page(t.Context(), req)
	if delay, ok := errors.AsType[turn.GatewayDelay](err); !ok || time.Until(delay.Until) < 5*time.Minute || failed.Cursor.HistoryID != "" {
		t.Fatal("lost rate limit or promoted failed cursor", err)
	}
	last, err := reader.page(t.Context(), req)
	if err != nil || last.Cursor.Recovery || last.Cursor.More() || last.Cursor.HistoryID != "200" || len(last.Messages) != 1 {
		t.Fatal(last, err)
	}
	reader.current = func() bool { return false }
	if _, err := reader.page(t.Context(), req); !errors.Is(err, errDenied) {
		t.Fatal("revoked grant", err)
	}
	if _, err := reader.page(t.Context(), turn.GmailRequest{Cursor: turn.GmailCursor{HistoryID: "../invalid"}}); !errors.Is(err, errDenied) {
		t.Fatal("malformed id")
	}
}

func TestCalendarRESTGrant(t *testing.T) {
	c, _ := testServer(t)
	c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "calendar-fixture"}}})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	e := settings.Entry{ID: "google_0123456789abcdef", Name: "Calendar", GrantID: "calendar", Token: `{"client_id":"calendar-fixture","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/calendar.events.readonly"]}`}
	c.oauth.items = map[string]*oauth2.Token{e.ID: {AccessToken: "calendar-token", RefreshToken: "fixture"}}
	if err := settings.Save(c.accountDir("calendar"), "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
		t.Fatal(err)
	}
	id := e.ID + ".calendar"
	account, _, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	p := policy{Binding: account.binding(), Rev: "a", Poll: true, Automation: true, Tools: []rule{{Mode: "allow", Name: "list_events", Read: true}}}
	if err := settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var reads int
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/calendar/v3/users/me/calendarList/primary" {
			return gmailResponse(503, ""), nil // The check itself still succeeds.
		}
		reads++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Host != "www.googleapis.com" || r.URL.Path != "/calendar/v3/calendars/primary/events" || r.Header.Get("Authorization") != "Bearer calendar-token" || q.Get("pageToken") != "next" || q.Get("singleEvents") != "true" || strings.Contains(q.Get("fields"), "description") || strings.Contains(q.Get("fields"), "email") {
			t.Error("incorrect calendar request")
		}
		return gmailResponse(200, `{"items":[{"id":"sample"}],"nextPageToken":"more"}`), nil
	})
	q := turn.ToolQuery{Account: id, Action: turn.CalendarPoll, Tool: "list_events", Arguments: `{"startTime":"2026-11-10T12:00:00Z","endTime":"2026-11-12T12:00:00Z","pageToken":"next","orderBy":"startTime","pageSize":15}`}
	scope := turn.Scope{Scheduled: true, PollRevision: "a"}
	for _, bad := range []turn.Scope{{}, {Scheduled: true, PollRevision: "old"}, {Scheduled: true, Topic: "job", PollRevision: "a"}} {
		if _, err := c.Invoke(t.Context(), bad, q); err == nil {
			t.Fatal("unscoped calendar read")
		}
	}
	data, err := c.Invoke(t.Context(), scope, q)
	if err != nil || !strings.Contains(data, `"events":[`) || !strings.Contains(data, "more") {
		t.Fatal("calendar result", err)
	}
	original := q.Arguments
	q.Arguments = strings.Replace(q.Arguments, "11-12", "11-14", 1)
	if _, err := c.Invoke(t.Context(), scope, q); err == nil || reads != 1 {
		t.Fatal("calendar window extended")
	}
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Query().Get("fields"), "email") {
			t.Fatal("explicit lookup missing")
		}
		return gmailResponse(200, `{"items":[{"attendees":[{"email":"Ada@example.org"},{"email":"unknown@example.org"},{"email":"skip@example.org","responseStatus":"declined"}]}]}`), nil
	})
	g := googleReader{token: "fixture", current: func() bool { return true }}
	guest, err := g.calendar(t.Context(), original, false, false, map[string]string{"ada@example.org": digest("one"), "skip@example.org": digest("two")})
	if err != nil || strings.Contains(guest, "example.org") || !strings.Contains(guest, digest("one")) || strings.Contains(guest, digest("two")) {
		t.Fatal("guest matching or address leakage", err)
	}

}

// A person's mail must not wait with the newsletters.
func TestAutomatedMail(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	for _, tc := range []struct {
		name, from, extra string
		want              bool
	}{
		{"person", "Mia Keller <mia@example.org>", "", false},
		{"person whose program says so", "mia@example.org", `,{"name":"Auto-Submitted","value":"no"}`, false},
		{"person named after a role", "noreen@example.org", "", false},
		{"newsletter", "Shop <hello@shop.example>", `,{"name":"List-Unsubscribe","value":"<https://shop.example/u>"}`, true},
		{"mailing list", "mia@example.org", `,{"name":"List-Id","value":"<club.example.org>"}`, true},
		{"out of office", "mia@example.org", `,{"name":"auto-submitted","value":"auto-replied"}`, true},
		{"receipt", "Shop <no-reply@shop.example>", "", true},
	} {
		http.DefaultTransport = googleTransport(func(*http.Request) (*http.Response, error) {
			return gmailResponse(200, `{"id":"one","threadId":"t","labelIds":["INBOX"],"payload":{"headers":[{"name":"From","value":"`+tc.from+`"},{"name":"Subject","value":"Hello"}`+tc.extra+`]}}`), nil
		})
		item, err := googleReader{token: "t", current: func() bool { return true }}.metadata(t.Context(), "one")
		if err != nil || item.ID == "" || item.Automated != tc.want {
			t.Errorf("%s: automated %v, %v", tc.name, item.Automated, err)
		}
	}
}
