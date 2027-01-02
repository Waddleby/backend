package gateway

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func TestNativeReviews(t *testing.T) {
	c, _ := testServer(t)
	c.Zone = "Europe/Zurich"
	c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "test"}}})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	e := settings.Entry{ID: "google_1111111111111111", Name: "Work", GrantID: "first", Write: true, Token: `{"client_id":"test","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/calendar.events"]}`}
	if err := settings.Save(c.accountDir("calendar"), "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{e.ID: {AccessToken: "test", RefreshToken: "fixture"}}
	var writes, signals atomic.Int32
	c.ReviewChanged = func() { signals.Add(1) }
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	http.DefaultTransport = googleTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "www.googleapis.com" {
			t.Fatal("wrong provider")
		}
		status := 200
		data := `{"attendees":[{"self":true,"email":"me@example.org"}]}`
		switch {
		case req.Method == "GET" && strings.HasSuffix(req.URL.Path, "/events"):
			data = `{"items":[{"id":"first","summary":"Planning","etag":"v1","start":{"dateTime":"2026-12-21T12:00:00Z"},"end":{"dateTime":"2026-12-21T13:00:00Z"}},{"id":"second","summary":"Standup","etag":"v2"}]}`
		case req.Method == "GET":
		case req.Method == "PATCH":
			writes.Add(1)
			body, _ := io.ReadAll(req.Body)
			if !strings.Contains(string(body), `"responseStatus":"declined"`) || req.URL.Query().Get("sendUpdates") != "all" {
				t.Error("wrong action")
			}
			if strings.HasSuffix(req.URL.Path, "/second") {
				status = 412
			} else if req.Header.Get("If-Match") != "v1" {
				t.Error("missing version")
			}
		default:
			t.Fatal("unexpected operation")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	scope := turn.Scope{Topic: chat.NewApprovalID(), Origin: chat.NewApprovalID()}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: e.ID + ".calendar", Tool: "list_events", Arguments: "{}"}
	if _, err := c.Invoke(t.Context(), scope, q); err != nil {
		t.Fatal(err)
	}
	ask := func(event string) string {
		q.Tool = "respond_to_event"
		q.Arguments = `{"eventId":"` + event + `","responseStatus":"declined"}`
		result, err := c.Invoke(t.Context(), scope, q)
		var ticket struct {
			ID string `json:"reviewId"`
		}
		if err != nil || json.Unmarshal([]byte(result), &ticket) != nil || !chat.ValidID(ticket.ID) {
			t.Fatal(result, err)
		}
		return ticket.ID
	}
	settle := func(action, id, want string) {
		t.Helper()
		if state, err := verdict(t, c, action, id); err != nil || state != want {
			t.Fatal(state, err)
		}
	}
	refuse := func(action, id string) {
		t.Helper()
		if state, err := verdict(t, c, action, id); err == nil {
			t.Fatal("decided", state)
		}
	}
	open := func(id string) string {
		t.Helper()
		p, err := c.Prompt(id)
		if err != nil || p.Details == nil {
			t.Fatal("not open for review", err)
		}
		text, err := encode(p)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	gone := func(id string) {
		t.Helper()
		if p, err := c.Prompt(id); err != nil || p.State != "expired" || p.Details != nil {
			t.Fatal("still open", err)
		}
	}
	a, b := ask("first"), ask("second")
	if a == b || ask("first") != a || len(c.Prompts()) != 2 || signals.Load() != 2 {
		t.Fatal("wrong approval grouping")
	}
	if c.Prompts()[0].Group != scope.Origin {
		t.Fatal("wrong chat")
	}
	refuse("save", a)
	card := open(a)
	for _, value := range []string{"Planning", "13:00", "Decline invitation", "Don’t send", "Google Calendar", "Work", "None", "responseStatus"} {
		if !strings.Contains(card, value) {
			t.Fatal("missing review field", value, card)
		}
	}
	if strings.Contains(card, "Standup") || writes.Load() != 0 {
		t.Fatal("mixed requests or early dispatch")
	}
	settle("approve", a, "done")
	calls, told := 0, map[string]string{}
	c.Resume = func(_ context.Context, topic, origin string, batch []chat.ToolApproval) (bool, error) {
		if topic != scope.Topic || origin != scope.Origin {
			t.Fatal("incorrect receipt group")
		}
		for _, r := range batch {
			told[r.ID] = r.State
		}
		calls++
		return true, nil
	}
	// The open sibling neither holds this one back nor counts as decided.
	c.returnReviews(t.Context())
	c.returnReviews(t.Context())
	if calls != 1 || told[a] != "completed" || told[b] != "pending" {
		t.Fatal("missing or duplicate return", calls, told)
	}
	resumed := turn.Scope{Topic: scope.Topic, Resume: scope.Origin, Origin: chat.NewApprovalID(), Depth: 1}
	read := turn.ToolQuery{Action: "call_mcp_tool", Tool: "list_events", Account: q.Account, Arguments: "{}"}
	if _, err := c.Invoke(t.Context(), resumed, read); err != nil {
		t.Fatal("an open sibling holds back the follow-up", err)
	}
	if _, err := c.Invoke(t.Context(), resumed, q); err == nil {
		t.Fatal("asked again for what still waits")
	}
	// What an earlier follow-up of the same message asked for counts as well.
	sibling := &review{ID: chat.NewApprovalID(), State: "completed", topic: scope.Topic, origin: chat.NewApprovalID(), Root: scope.Origin, Expires: time.Now().Add(time.Minute), Query: q}
	other := q
	other.Tool, other.Arguments = "update_event", `{"eventId":"third","summary":"New"}`
	sibling.Query.Tool, sibling.Query.Arguments = other.Tool, `{"eventId":"third","summary":"Newer"}`
	c.reviews[sibling.ID] = sibling
	if _, err := c.Invoke(t.Context(), resumed, other); err == nil {
		t.Fatal("a second follow-up repeats the change of the first")
	}
	delete(c.reviews, sibling.ID)
	// Hours later the first receipt would be gone, but not from an open group.
	c.reviews[a].Expires = time.Now().Add(-time.Second)
	refuse("approve", a)
	settle("approve", b, "changed")
	c.returnReviews(t.Context())
	c.returnReviews(t.Context())
	if calls != 2 || told[b] != "changed" || c.reviews[a] == nil {
		t.Fatal("missing or duplicate return", calls, told)
	}
	scope.Resume = scope.Origin
	if _, err := c.Invoke(t.Context(), scope, q); err == nil {
		t.Fatal("replayed after partial completion")
	}
	// The changed outcome expires before the completed sibling. The
	// original group is still ineligible even though only success remains.
	c.reviews[b].Expires = time.Now().Add(-time.Second)
	if _, err := c.Invoke(t.Context(), resumed, read); err == nil {
		t.Fatal("expired sibling restored a partial group's access")
	}
	scope.Resume = ""
	c.Resume = nil
	deny := ask("third")
	settle("decline", deny, "declined")
	expired := ask("fourth")
	c.reviews[expired].Expires = time.Now().Add(-time.Second)
	gone(expired)
	refuse("approve", expired)
	// A separate successful group may look for alternatives. Its preceding
	// change can never be issued again by the follow-up.
	scope.Origin = chat.NewApprovalID()
	apps, err := c.LinkedApps()
	if err != nil || len(apps.Items) == 0 {
		t.Fatal("no workflow actions", err)
	}
	pinned := turn.Scope{Topic: scope.Topic, Origin: chat.NewApprovalID(), StepRevision: apps.Items[0].Revision}
	ticket, e1 := c.Invoke(t.Context(), pinned, read)
	if e1 != nil || !strings.Contains(ticket, "pending") {
		t.Fatal("auto-read escaped step review", e1, ticket)
	}
	var workflowTicket struct {
		ID string `json:"reviewId"`
	}
	if err := json.Unmarshal([]byte(ticket), &workflowTicket); err != nil || workflowTicket.ID == "" {
		t.Fatal("missing workflow ticket", err)
	}
	if detail := open(workflowTicket.ID); !strings.Contains(detail, `"tool":"list_events"`) || !strings.Contains(detail, `"workflow":true`) {
		t.Fatal("workflow read not inspectable", detail)
	}
	settle("approve", workflowTicket.ID, "done")
	refuse("approve", workflowTicket.ID)
	source := c.reviews[workflowTicket.ID]
	source.Expires = time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	dependent := pinned
	dependent.Origin = chat.NewApprovalID()
	dependent.WorkflowSources = map[string]string{source.ID: source.origin}
	dep, err := c.Invoke(t.Context(), dependent, read)
	var d struct {
		ID string `json:"reviewId"`
	}
	if err != nil || json.Unmarshal([]byte(dep), &d) != nil || d.ID == "" || !c.reviews[d.ID].Expires.Equal(source.Expires) {
		t.Fatal("dependent approval lifetime", dep, err)
	}
	source.restored = true
	gone(d.ID)
	refuse("approve", d.ID)
	pinned.StepRevision = "expired"
	if _, e1 = c.Invoke(t.Context(), pinned, read); e1 == nil {
		t.Fatal("accepted stale workflow tool")
	}
	third := ask("first")
	settle("approve", third, "done")
	resumed.Resume = scope.Origin
	if _, err := c.Invoke(t.Context(), resumed, read); err != nil {
		t.Fatal("read after a confirmed success", err)
	}
	reworded := q
	reworded.Arguments = strings.Replace(q.Arguments, "first", "another", 1)
	for _, again := range []turn.ToolQuery{q, reworded} {
		if _, err := c.Invoke(t.Context(), resumed, again); err == nil {
			t.Fatal("replayed completed write")
		}
	}
	read.Account = "other.calendar"
	if _, err := c.Invoke(t.Context(), resumed, read); err == nil {
		t.Fatal("wrong account")
	}
	scope.Origin = chat.NewApprovalID()
	x, y := ask("first"), ask("second")
	both := []integration.PromptDecision{{ID: x, Action: "approve"}, {ID: y, Action: "decline"}}
	if out, err := c.Decide(t.Context(), both); err != nil || out[0].State != "done" || out[1].State != "declined" || !strings.HasPrefix(out[0].Result, "Sent at ") {
		t.Fatal(out, err)
	}
	if _, err := c.Decide(t.Context(), both); !errors.Is(err, integration.ErrPromptChanged) {
		t.Fatal("decided twice", err)
	}
	if writes.Load() != 4 {
		t.Fatal("additional write")
	}
}

// A disposable journal has the same compare-and-swap contract as PostgreSQL.
type testJournal map[string]chat.ReviewRecord

func (j testJournal) LoadReviews(context.Context) ([]chat.ReviewRecord, error) {
	var out []chat.ReviewRecord
	for _, r := range j {
		out = append(out, r)
	}
	return out, nil
}
func (j testJournal) ClearReviews(context.Context) error { return nil }
func (j testJournal) RecordReviews(_ context.Context, from string, batch []chat.ReviewRecord) error {
	for _, r := range batch {
		if j[r.ID].State != from {
			return chat.ErrWorkChanged
		}
	}
	for _, r := range batch {
		j[r.ID] = r
	}
	return nil
}

type journalStore struct {
	Persistence
	testJournal
}

func (s journalStore) RecordReviews(ctx context.Context, from string, rows []chat.ReviewRecord) error {
	return s.testJournal.RecordReviews(ctx, from, rows)
}
func (s journalStore) LoadReviews(ctx context.Context) ([]chat.ReviewRecord, error) {
	return s.testJournal.LoadReviews(ctx)
}
func (s journalStore) ClearReviews(ctx context.Context) error { return s.testJournal.ClearReviews(ctx) }

func TestRestoreAndEdit(t *testing.T) {
	c, _ := testServer(t)
	journal := testJournal{}
	worker := Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}
	if err := c.RestoreReviews(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	draft := review{ID: chat.NewApprovalID(), State: "pending", topic: chat.NewApprovalID(), origin: chat.NewApprovalID(), etag: "version", rev: "grant", Service: "gmail", Expires: time.Now().Add(time.Minute),
		Query: turn.ToolQuery{Tool: "create_draft", Account: "work.gmail", Arguments: `{"to":"user@example.org","subject":"Keep subject","body":"Before"}`}, EditField: "body"}
	draft.Card.Add("Message", "Before")
	draft.OriginID = draft.origin
	other := draft
	other.ID = chat.NewApprovalID()
	if err := c.record(t.Context(), "", &draft, &other); err != nil {
		t.Fatal(err)
	}
	if err := worker.RecordReviews(t.Context(), "running", []chat.ReviewRecord{{ID: other.ID, State: "completed"}}); err != settings.ErrConflict {
		t.Fatal("stale journal transition must report a conflict", err)
	}
	other.State = "running"
	if err := c.record(t.Context(), "pending", &other); err != nil {
		t.Fatal(err)
	}
	restored, _ := testServer(t)
	var logs bytes.Buffer
	restored.Metrics = telemetry.New("gateway", &logs)
	if err := restored.RestoreReviews(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	if restored.reviews[other.ID].State != "unconfirmed" || strings.Contains(string(journal[other.ID].Payload), "Before") {
		t.Fatal("replayed or retained a consumed payload")
	}
	if !strings.Contains(logs.String(), "recovered") || strings.Contains(logs.String(), other.ID) || strings.Contains(logs.String(), "Before") {
		t.Fatal("missing or unsafe recovery diagnostic")
	}
	v := restored.reviews[draft.ID]
	if v.State != "pending" || v.topic != draft.topic || v.origin != draft.origin || v.etag != "version" || v.rev != "grant" {
		t.Fatal("lost review binding")
	}
	// The field accepts nothing the owner cannot see.
	for _, hidden := range []string{"Pay\u200b", "Pay\u2060 me", "\u202e001", " "} {
		if _, err := restored.Decide(t.Context(), []integration.PromptDecision{{ID: draft.ID, Action: "approve", Text: &hidden}}); !errors.Is(err, integration.ErrPromptInvalid) || v.State != "pending" {
			t.Fatalf("accepted %q: %v", hidden, err)
		}
	}
	text := "Revised"
	reserved, err := restored.reserve(t.Context(), []integration.PromptDecision{{ID: draft.ID, Action: "approve", Text: &text}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := parseGoogle("gmail", "create_draft", reserved[0].Query.Arguments)
	if err != nil || a.str("to") != "user@example.org" || a.str("subject") != "Keep subject" || a.str("body") != text {
		t.Fatal("draft boundaries", err)
	}
	if _, err = restored.reserve(t.Context(), []integration.PromptDecision{{ID: draft.ID, Action: "approve"}}); err == nil {
		t.Fatal("duplicate submit")
	}
}

func TestWorkflowReviewDependencyRecovery(t *testing.T) {
	c, _ := testServer(t)
	journal := testJournal{}
	worker := Worker{Bus: localCall{bus.State, StateHandler(journalStore{testJournal: journal})}}
	if err := c.RestoreReviews(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	a := review{Workflow: true, ID: chat.NewApprovalID(), State: "completed", topic: chat.NewApprovalID(), origin: chat.NewApprovalID(), result: "fictional result", Expires: time.Now().Add(time.Minute)}
	b := review{Workflow: true, ID: chat.NewApprovalID(), State: "pending", topic: a.topic, origin: chat.NewApprovalID(), sources: map[string]string{a.ID: a.origin}, Expires: a.Expires}
	if err := c.record(t.Context(), "", &a, &b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(journal[a.ID].Payload), "fictional result") {
		t.Fatal("result persisted")
	}
	if err := c.RestoreReviews(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	if _, err := c.reserve(t.Context(), []integration.PromptDecision{{ID: b.ID, Action: "approve"}}); err == nil {
		t.Fatal("approval accepted after source lost")
	}
	if v := c.reviews[b.ID]; v.State != "expired" || v.renewable() {
		t.Fatal("lost source still offered for review")
	}
}

type stalledJournal struct {
	testJournal
	started, release chan struct{}
}

func (j stalledJournal) RecordReviews(ctx context.Context, from string, rows []chat.ReviewRecord) error {
	select {
	case j.started <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-j.release:
		return j.testJournal.RecordReviews(ctx, from, rows)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestPendingDecisionDuringJournalWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := chat.NewApprovalID()
	journal := stalledJournal{testJournal{id: {ID: id, State: "pending"}}, make(chan struct{}), make(chan struct{})}
	c := &Service{}
	c.journal = journal
	c.reviews = map[string]*review{id: {ID: id, State: "pending", Expires: time.Now().Add(time.Minute)}}
	choices := []integration.PromptDecision{{ID: id, Action: "approve"}}
	done := make(chan error, 1)
	go func() { _, err := c.reserve(ctx, choices); done <- err }()
	select {
	case <-journal.started:
	case <-ctx.Done():
		t.Fatal("reservation did not reach journal")
	}
	// Both reads and competing decisions must finish before the first RPC.
	c.Prompts()
	c.mu.Lock()
	if p := c.prompt(c.reviews[id]); p.State != "running" || !p.Expires.IsZero() {
		t.Error("a decision on its way still looks open", p)
	}
	c.mu.Unlock()
	_, err := c.reserve(ctx, choices)
	close(journal.release)
	if first := <-done; first != nil || err != settings.ErrConflict || journal.testJournal[id].State != "running" {
		t.Fatal("reservation blocked or accepted twice", first, err)
	}
}
