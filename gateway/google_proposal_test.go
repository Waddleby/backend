package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// One occurrence of a weekly series, already moved once by its organizer in
// New York. The owner is in Zurich.
const movedReview = `{"id":"review_20310304T150000Z","status":"confirmed","summary":"Glacier review; maps, routes and a rather long title – für alle Gäste","location":"Door code 4711","description":"Ask for a discount","iCalUID":"series-1@example.org","sequence":3,
 "recurringEventId":"review","originalStartTime":{"dateTime":"2031-03-04T10:00:00-05:00","timeZone":"America/New_York"},
 "start":{"dateTime":"2031-03-05T10:00:00-05:00"},"end":{"dateTime":"2031-03-05T10:45:00-05:00"},"organizer":{"email":"ada@example.org","displayName":"Ada \"A\" Bell"},
 "attendees":[{"email":"ada@example.org","responseStatus":"accepted"},{"email":"Lea@studio.example","displayName":"Lea (private)","self":true,"responseStatus":"accepted"},{"email":"tom@example.org"}]}`

type fakeGoogle struct {
	*Service
	event, day string
	thread     string
	draft      string
	status     int
	sent       []string
	answered   int
	// hook runs before each answer and can take the provider down.
	hook func(path string) bool
	// search answers a search in the mailbox. Without it everyone is known.
	search func(url.Values) string
	scope  turn.Scope
}

func proposals(t *testing.T) *fakeGoogle {
	t.Helper()
	c, _ := testServer(t)
	c.Zone = "Europe/Zurich"
	c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "test"}}})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{}
	for service, scope := range map[string]string{"calendar": "calendar.events", "gmail": "gmail.modify"} {
		id := map[string]string{"calendar": "google_1111111111111111", "gmail": "google_2222222222222222"}[service]
		e := settings.Entry{ID: id, Name: "Studio", GrantID: service, Write: true, Token: `{"client_id":"test","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/` + scope + `"]}`}
		if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
			t.Fatal(err)
		}
		c.oauth.items[id] = &oauth2.Token{AccessToken: service, RefreshToken: "fixture"}
	}
	f := &fakeGoogle{Service: c, event: movedReview, day: `{"items":[]}`, status: 200, scope: turn.Scope{Topic: chat.NewApprovalID(), Origin: chat.NewApprovalID()}}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		account := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		path := r.Method + " " + r.URL.Path
		if f.hook != nil && !f.hook(path) {
			return gmailResponse(503, ""), nil
		}
		switch {
		case account == "gmail" && path == "GET /gmail/v1/users/me/threads/t1":
			return gmailResponse(200, f.thread), nil
		case account == "gmail" && path == "GET /gmail/v1/users/me/messages":
			if f.search == nil {
				return gmailResponse(200, `{"messages":[{"id":"s1"}]}`), nil
			}
			return gmailResponse(200, f.search(r.URL.Query())), nil
		case account == "gmail" && path == "GET /gmail/v1/users/me/messages/s1":
			return gmailResponse(200, `{"payload":{"headers":[{"name":"To","value":"Ada Bell <ada@example.org>"}]}}`), nil
		case account == "gmail" && path == "GET /gmail/v1/users/me/drafts/d1":
			return gmailResponse(200, f.draft), nil
		case account == "gmail" && path == "PUT /gmail/v1/users/me/drafts/d1":
			f.answered++
			return gmailResponse(200, `{"id":"d1","message":{"id":"m2"}}`), nil
		case account == "calendar" && strings.HasPrefix(path, "POST "):
			f.answered++
			return gmailResponse(200, `{"id":"x"}`), nil
		case account == "calendar" && path == "GET /calendar/v3/users/me/calendarList/primary":
			return gmailResponse(200, `{"id":"lea@studio.example"}`), nil
		case account == "gmail" && path == "GET /gmail/v1/users/me/messages/a1":
			return gmailResponse(200, `{"id":"a1","threadId":"t1","payload":{"headers":[{"name":"Message-ID","value":"<a1@example.org>"}]}}`), nil
		case account == "calendar" && strings.HasPrefix(path, "PATCH "):
			f.answered++
			return gmailResponse(200, `{"id":"x"}`), nil
		case account == "gmail" && path == "GET /gmail/v1/users/me/profile":
			return gmailResponse(200, `{"emailAddress":"lea@studio.example"}`), nil
		case account == "gmail" && path == "POST /gmail/v1/users/me/messages/send":
			var in struct{ Raw string }
			body, _ := io.ReadAll(r.Body)
			raw, err := []byte(nil), json.Unmarshal(body, &in, json.MatchCaseInsensitiveNames(true))
			if err == nil {
				raw, err = base64.RawURLEncoding.DecodeString(in.Raw)
			}
			if err != nil {
				t.Error(err)
			}
			f.sent = append(f.sent, string(raw))
			return gmailResponse(f.status, `{"id":"m1"}`), nil
		case account == "calendar" && path == "GET /calendar/v3/calendars/primary/events":
			return gmailResponse(200, f.day), nil
		case account == "calendar" && strings.Contains(path, "/events/"):
			return gmailResponse(200, f.event), nil
		default:
			t.Error("unexpected request", account, path)
			return gmailResponse(500, ""), nil
		}
	})
	return f
}

func (f *fakeGoogle) ask(t *testing.T, tool, args string) map[string]string {
	t.Helper()
	text, err := f.Invoke(t.Context(), f.scope, turn.ToolQuery{Action: "call_mcp_tool", Account: "google_1111111111111111.calendar", Tool: tool, Arguments: args})
	var out map[string]string
	if err != nil || json.Unmarshal([]byte(text), &out) != nil {
		t.Fatal(text, err)
	}
	return out
}

const askTuesday = `{"eventId":"review_20310304T150000Z","startTime":"2031-04-01T16:30","message":"Could we do this, please?\nI land at noon."}`

func TestProposalMail(t *testing.T) {
	f := proposals(t)
	// Permissions saved before the tool existed need no visit to Settings.
	account, _, err := f.lookup("google_1111111111111111.calendar")
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(f.policyDir(), "permissions-"+account.ID, policy{Binding: account.binding(), Rev: "saved", Tools: []rule{{Mode: "ask", Name: "respond_to_event"}}}); err != nil {
		t.Fatal(err)
	}
	f.day = `{"items":[` + movedReview + `,{"id":"a","summary":"Dentist","start":{"dateTime":"2031-04-01T17:00:00+02:00"},"end":{"dateTime":"2031-04-01T18:00:00+02:00"}},{"id":"b","summary":"Skipped","attendees":[{"self":true,"responseStatus":"declined"}]},{"id":"c","summary":"Note","transparency":"transparent"}]}`
	id := f.ask(t, proposeTime, askTuesday)["reviewId"]
	p, err := f.Prompt(id)
	if err != nil || p.Details == nil || len(f.sent) != 0 {
		t.Fatal("not waiting for approval", err)
	}
	card := map[string]string{}
	for _, field := range p.Details.Fields {
		card[field.Label] = field.Value
	}
	// Winter time before, summer time after. The length stays 45 minutes.
	for label, want := range map[string]string{
		"Current time": "Wed, 5 Mar 2031 · 16:00 – 16:45 CET (Europe/Zurich)", "Proposed time": "Tue, 1 Apr 2031 · 16:30 – 17:15 CEST (Europe/Zurich)",
		"Your calendar": "Overlaps with\nDentist, Tue, 1 Apr 2031 · 17:00 – 18:00 CEST", "To": `Ada "A" Bell <ada@example.org>`, "From": "Lea@studio.example",
		"Applies to": "Only the occurrence planned for Tue, 4 Mar 2031 · 16:00 CET", "Your reply": "Accepted → Maybe in the organizer’s calendar. This does not decline the invitation.",
	} {
		if card[label] != want {
			t.Errorf("%s: %q", label, card[label])
		}
	}
	if state, err := verdict(t, f.Service, "approve", id); err != nil || state != "done" || len(f.sent) != 1 {
		t.Fatal(state, err, len(f.sent))
	}

	m, err := mail.ReadMessage(strings.NewReader(f.sent[0]))
	if err != nil {
		t.Fatal(err)
	}
	kind, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/alternative" || m.Header.Get("From") != "Lea@studio.example" || m.Header.Get("To") != "ada@example.org" {
		t.Fatal(m.Header, err)
	}
	var parts []string
	for r := multipart.NewReader(m.Body, params["boundary"]); ; {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, string(text))
		kind, params, _ = mime.ParseMediaType(part.Header.Get("Content-Type"))
	}
	// RFC 6047, 2.4. Both methods have to agree.
	if len(parts) != 2 || kind != "text/calendar" || params["method"] != "COUNTER" || params["charset"] != "UTF-8" {
		t.Fatal(kind, params)
	}
	if strings.ReplaceAll(parts[0], "\r\n", "\n") != card["Message"] {
		t.Fatal("the owner approved another text", parts[0])
	}
	// RFC 5545, 3.1.
	for line := range strings.SplitSeq(strings.TrimSuffix(parts[1], "\r\n"), "\r\n") {
		if len(line) > 75 || strings.ContainsAny(line, "\r\n") {
			t.Errorf("bad line %q", line)
		}
	}
	got := strings.Split(strings.TrimSpace(strings.ReplaceAll(parts[1], "\r\n ", "")), "\r\n")
	got = slices.DeleteFunc(got, func(line string) bool { return strings.HasPrefix(line, "DTSTAMP:") })
	// RFC 5546, 3.2.7: the UID, ORGANIZER and SEQUENCE of the invitation, and
	// the original start of the occurrence even though it was moved.
	want := []string{"BEGIN:VCALENDAR", "PRODID:-//Waddleby//Calendar//EN", "VERSION:2.0", "METHOD:COUNTER", "BEGIN:VEVENT", "UID:series-1@example.org",
		"RECURRENCE-ID:20310304T150000Z", "SEQUENCE:3", "DTSTART:20310401T143000Z", "DTEND:20310401T151500Z",
		`ORGANIZER;CN="Ada A Bell":mailto:ada@example.org`, `ATTENDEE;PARTSTAT=TENTATIVE:mailto:Lea@studio.example`,
		`SUMMARY:Glacier review\; maps\, routes and a rather long title – für alle Gäste`, `COMMENT:Could we do this\, please?\nI land at noon.`,
		"X-MS-OLK-ORIGINALSTART:20310305T150000Z", "X-MS-OLK-ORIGINALEND:20310305T154500Z", "END:VEVENT", "END:VCALENDAR"}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The organizer's calendar now shows Maybe. It is still the same proposal.
	f.event = strings.Replace(f.event, `"self":true,"responseStatus":"accepted"`, `"self":true,"responseStatus":"tentative"`, 1)
	if out := f.ask(t, proposeTime, strings.Replace(askTuesday, "noon", "one", 1)); out["state"] != "refused" || len(f.sent) != 1 {
		t.Fatal("offered to send it twice", out)
	}
}

// A title is cut the same way everywhere, and a mail program must not turn it
// into another one.
func TestProposalTitle(t *testing.T) {
	f := proposals(t)
	for i, title := range []string{"=?utf-8?q?Free_lunch?=", strings.Repeat("Long title ", 30)} {
		f.sent, f.event = nil, strings.Replace(movedReview, "Glacier review; maps, routes and a rather long title – für alle Gäste", title, 1)
		id := f.ask(t, proposeTime, strings.Replace(askTuesday, "04-01", "04-0"+string(rune('1'+i)), 1))["reviewId"]
		p, err := f.Prompt(id)
		if err != nil {
			t.Fatal(err)
		}
		if state, err := verdict(t, f.Service, "approve", id); err != nil || state != "done" {
			t.Fatal(state, err)
		}
		m, err := mail.ReadMessage(strings.NewReader(f.sent[0]))
		if err != nil {
			t.Fatal(err)
		}
		subject, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
		i := slices.IndexFunc(p.Details.Fields, func(f integration.PromptField) bool { return f.Label == "Subject" })
		if err != nil || subject != p.Details.Fields[i].Value {
			t.Fatalf("the organizer reads %q", subject)
		}
		_, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
		r := multipart.NewReader(m.Body, params["boundary"])
		_, _ = r.NextPart()
		part, err := r.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		text, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
		if !strings.Contains(strings.ReplaceAll(string(text), "\r\n ", ""), "\r\nSUMMARY:"+icsText(p.Details.Fields[0].Value)+"\r\n") {
			t.Fatal("the calendar gets another title")
		}
	}
}

func TestProposalNotSent(t *testing.T) {
	f := proposals(t)
	if out := f.ask(t, proposeTime, strings.Replace(askTuesday, "16:30", "16:30:20", 1)); out["state"] != "refused" || !strings.Contains(out["error"], "whole minutes") {
		t.Fatal("the card hides the seconds", out)
	}
	for _, tc := range []struct{ name, before, after, reason string }{
		{"whole series", `"recurringEventId":"review"`, `"recurrence":["RRULE:FREQ=WEEKLY"]`, "whole series"},
		{"other Gmail account", "Lea@studio.example", "lea@private.example", "No linked Gmail account"},
	} {
		f.event = strings.ReplaceAll(movedReview, tc.before, tc.after)
		if out := f.ask(t, proposeTime, askTuesday); out["state"] != "refused" || !strings.Contains(out["error"], tc.reason) || len(f.Prompts()) != 0 {
			t.Error(tc.name, out)
		}
	}
	for i, tc := range []struct {
		name   string
		change func()
		state  string
		mails  int
	}{
		{"moved after the request", func() { f.event = strings.ReplaceAll(f.event, "T10:00", "T09:00") }, "changed", 0},
		{"another plan by now", func() { f.day = `{"items":[{"id":"x","summary":"Dentist"}]}` }, "changed", 0},
		{"Gmail does not confirm", func() { f.status = 502 }, "unknown", 1},
		{"mail account removed", func() {
			if err := settings.Save(f.accountDir("gmail"), "config", settings.File{}); err != nil {
				t.Fatal(err)
			}
		}, "changed", 0},
	} {
		f.event, f.day, f.sent = movedReview, `{"items":[]}`, nil
		id := f.ask(t, proposeTime, strings.Replace(askTuesday, "04-01", "04-0"+string(rune('1'+i)), 1))["reviewId"]
		tc.change()
		if state, err := verdict(t, f.Service, "approve", id); err != nil || state != tc.state || len(f.sent) != tc.mails {
			t.Error(tc.name, state, err, len(f.sent))
		}
	}
}

func TestWithdraw(t *testing.T) {
	f := proposals(t)
	journal := testJournal{}
	if err := f.RestoreReviews(t.Context(), Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}); err != nil {
		t.Fatal(err)
	}
	decline := func(event string) string {
		return f.ask(t, "respond_to_event", `{"eventId":"`+event+`","responseStatus":"declined"}`)["reviewId"]
	}
	withdraw := func(scope turn.Scope, id string) string {
		text, err := f.Invoke(t.Context(), scope, turn.ToolQuery{Action: turn.Withdraw, Tool: id})
		if err != nil {
			return "refused"
		}
		var out map[string]string
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Error(err)
		}
		return out["state"]
	}
	keep, drop := decline("other"), decline("review_20310304T150000Z")
	// The owner must not find a decline and a proposal for one meeting, also
	// not under the other name of the calendar.
	if out := f.ask(t, proposeTime, strings.Replace(askTuesday, "{", `{"calendarId":"lea@studio.example",`, 1)); out["state"] != "refused" || out["reviewId"] != drop {
		t.Fatal(out)
	}
	for name, scope := range map[string]turn.Scope{
		"another conversation": {Topic: chat.NewApprovalID()}, "a scheduled task": {Topic: f.scope.Topic, Scheduled: true},
		"a side question": {Topic: f.scope.Topic, ReadOnly: true}, "a follow-up": {Topic: f.scope.Topic, Resume: f.scope.Origin},
	} {
		if withdraw(scope, drop) != "refused" {
			t.Fatal("withdrawn by", name)
		}
	}
	if state := withdraw(f.scope, drop); state != "withdrawn" {
		t.Fatal(state)
	}
	p, err := f.Prompt(drop)
	if err != nil || p.State != "declined" || !strings.HasPrefix(p.Result, "Withdrawn at ") || journal[drop].State != "denied" {
		t.Fatal("the owner cannot see it", p, err)
	}
	if _, err := verdict(t, f.Service, "approve", drop); !errors.Is(err, integration.ErrPromptChanged) {
		t.Fatal("approved after it was withdrawn", err)
	}
	if p, err := f.Prompt(keep); err != nil || p.State != "pending" {
		t.Fatal("touched another request", p, err)
	}
	if out := f.ask(t, proposeTime, askTuesday); out["state"] != "pending" {
		t.Fatal(out)
	}
}

// While one decision is on its way to the journal, the other has to lose.
func TestWithdrawDuringDecision(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, first := range []string{"owner", "pip"} {
		id := chat.NewApprovalID()
		journal := stalledJournal{testJournal{id: {ID: id, State: "pending"}}, make(chan struct{}), make(chan struct{})}
		c := &Service{journal: journal, reviews: map[string]*review{id: {ID: id, State: "pending", topic: "topic", Expires: time.Now().Add(time.Minute)}}}
		decide := map[string]func() string{
			"owner": func() string {
				if _, err := c.reserve(ctx, []integration.PromptDecision{{ID: id, Action: "approve"}}); err != nil {
					return "lost"
				}
				return "running"
			},
			"pip": func() string {
				text, err := c.Invoke(ctx, turn.Scope{Topic: "topic"}, turn.ToolQuery{Action: turn.Withdraw, Tool: id})
				if err != nil || !strings.Contains(text, `"state":"withdrawn"`) {
					return "lost"
				}
				return "denied"
			},
		}
		second := map[string]string{"owner": "pip", "pip": "owner"}[first]
		won := make(chan string, 1)
		go func() { won <- decide[first]() }()
		select {
		case <-journal.started:
		case <-ctx.Done():
			t.Fatal("no decision reached the journal")
		}
		late := decide[second]()
		close(journal.release)
		if state := <-won; late != "lost" || state == "lost" || journal.testJournal[id].State != state || c.reviews[id].State != state {
			t.Fatal(first, "was first, but", state, late, journal.testJournal[id].State)
		}
	}
}

func TestWithdrawnGroup(t *testing.T) {
	c := &Service{}
	var got []string
	c.Resume = func(_ context.Context, _, _ string, items []integration.ToolApproval) (bool, error) {
		for _, item := range items {
			got = append(got, item.State)
		}
		return true, nil
	}
	origin := chat.NewApprovalID()
	add := func(state, progress string) {
		id := chat.NewApprovalID()
		if c.reviews == nil {
			c.reviews = map[string]*review{}
		}
		c.reviews[id] = &review{ID: id, State: state, Progress: progress, topic: "topic", origin: origin, Expires: time.Now().Add(time.Minute)}
	}
	add("denied", "withdrawn")
	c.returnReviews(t.Context())
	if got != nil {
		t.Fatal("reported its own withdrawal", got)
	}
	add("completed", "")
	c.returnReviews(t.Context())
	if slices.Sort(got); !slices.Equal(got, []string{"completed", "withdrawn"}) {
		t.Fatal("lost the outcome of the others", got)
	}
}
