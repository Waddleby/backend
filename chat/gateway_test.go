package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func observations(service, raw string) ([]connector.Resource, bool) {
	rows, _, ok := pollPage(service, raw, 1)
	return rows, ok
}
func pollPage(service, raw string, page int) ([]connector.Resource, string, bool) {
	return (&pollCursor{}).readPage(service, raw, page)
}

func TestPollShapes(t *testing.T) {
	files, ok := observations("drive", `{"files":[{"id":"abc","title":"Plan","modifiedTime":"2027-01-12T09:00:00Z","contentSnippet":"not for alerts"}]}`)
	if !ok || len(files) != 1 || files[0].ID != "drive:abc" || files[0].State != "Plan" {
		t.Fatal("unexpected drive metadata")
	}
	events, ok := observations("calendar", `{"events":[{"id":"1","summary":"Review","start":{"dateTime":"2026-02-02T12:00:00Z"},"end":{"dateTime":"2026-02-02T13:00:00Z"}}]}`)
	if !ok || len(events) != 1 {
		t.Fatal(events)
	}
	if v, ok := parseAppointment(events[0].State, time.UTC); !ok || !v.busy || v.title != "Review" {
		t.Fatal(v)
	}
	if empty, ok := observations("calendar", `{"timeZone":"Europe/Zurich","accessRole":"reader"}`); !ok || len(empty) != 0 {
		t.Fatal("empty calendar treated as a failure")
	}
	for _, test := range []struct{ service, data, token string }{
		{"calendar", `{"events":[],"nextPageToken":"third"}`, "third"},
		{"linear", `{"page":{"offset":25,"count":1,"hasMore":true},"issues":[{"id":"i","identifier":"OPS-1","title":"Plan","updatedAt":"2027-01-12T09:00:00Z"}]}`, "26"},
	} {
		_, next, ok := pollPage(test.service, test.data, 1)
		if !ok || next != test.token {
			t.Fatal(test.service, next, ok)
		}
		c := pollCursor{Page: 2, Next: next, Started: time.Now(), Since: time.Now()}
		if !strings.Contains(c.arguments(test.service), test.token) {
			t.Fatal("lost continuation")
		}
	}
}

func TestAdaptiveIntervals(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		plan           pollPlan
		quiet, minutes int
	}{
		{pollPlan{work: true}, 0, 3}, {pollPlan{}, 0, 5}, {pollPlan{source: turn.ToolAccount{Service: "calendar"}}, 1, 10},
		{pollPlan{}, 3, 15}, {pollPlan{offHours: true}, 0, 15}, {pollPlan{night: true}, 3, 30},
		{pollPlan{night: true, source: turn.ToolAccount{FastUntil: now.Add(time.Minute)}}, 3, 1},
		{pollPlan{work: true, source: turn.ToolAccount{FastUntil: now}}, 0, 3},
	} {
		if d, why := test.plan.interval(now, test.quiet); d != time.Duration(test.minutes)*time.Minute {
			t.Fatal(why, d)
		}
	}
}
func TestPollDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	if _, err := db.Exec(ctx, "update chat_automation set paused=false"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	policy := SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC}
	s := NewStore(db, policy, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	const id = "google_0123456789abcdef"
	mail := turn.ToolAccount{ID: id + ".gmail", Principal: "work-account", Revision: "first", Name: "Office", Service: "gmail", Read: []string{"search_threads"}, Poll: true}
	cal := turn.ToolAccount{ID: id + ".calendar", Principal: mail.Principal, Revision: "cal", Name: mail.Name, Service: "calendar", Read: []string{"list_events"}, Poll: true}
	sources := []turn.ToolAccount{mail}
	calls, calendarCalls := 0, 0
	retry := now.Add(30 * time.Minute)
	data := `{"cursor":{"historyId":"100"}}`
	s.Gateway = textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if !scope.Scheduled {
			return "", errors.New("interactive poll")
		}
		if q.Action == "list_mcp_tools" {
			b, _ := json.Marshal(sources)
			return string(b), nil
		}
		if q.Account == cal.ID {
			calendarCalls++
			if calendarCalls == 1 {
				return "", turn.GatewayDelay{Until: retry}
			}
			return `{"events":[{"id":"ev","summary":"Workshop","start":{"dateTime":"2026-02-02T12:00:00Z"},"end":{"dateTime":"2026-02-02T13:00:00Z"}}]}`, nil
		}
		if q.Action != turn.GmailPoll || q.Tool != "search_threads" || q.Account != mail.ID || scope.PollRevision != sources[0].Revision {
			return "", ErrWorkInvalid
		}
		calls++
		var req turn.GmailRequest
		if json.Unmarshal([]byte(q.Arguments), &req) != nil {
			return "", ErrWorkInvalid
		}
		if calls == 1 && (req.Cursor.HistoryID != "" || !req.Since.IsZero()) {
			return "", ErrWorkInvalid
		}
		if calls >= 2 && calls <= 5 && req.Cursor.HistoryID != "100" {
			return "", ErrWorkInvalid
		}
		if calls > 5 && req.Cursor.HistoryID != "104" {
			return "", ErrWorkInvalid
		}
		switch calls {
		case 2:
			return `{"cursor":{"historyId":"100","pageToken":"a"}}`, nil
		case 3:
			return `{"cursor":{"historyId":"100","pageToken":"b"}}`, nil
		case 4:
			return `{"cursor":{"historyId":"100","pageToken":"c"}}`, nil
		case 5:
			if !strings.Contains(q.Arguments, `"pageToken":"c"`) {
				return "", ErrWorkInvalid
			}
		}
		return data, nil
	})
	poll := func(fail bool, count int) {
		t.Helper()
		if err := s.pollOnce(ctx); (err != nil) != fail {
			t.Fatalf("fail=%t err=%v", fail, err)
		}
		var n int
		if err := db.QueryRow(ctx, "select count(*) from connector_events where connector=$1", id).Scan(&n); err != nil || n != count {
			t.Fatal(n, err)
		}
	}
	poll(false, 0)
	poll(false, 0)
	if calls != 1 {
		t.Fatal("early poll")
	}
	data = `{"cursor":{"historyId":"104"},"messages":[{"id":"one","thread":"abc","from":"test@example.org","subject":"Meeting changed"},{"id":"two","thread":"abc","from":"test@example.org","subject":"Follow-up"}]}`
	now = now.Add(5 * time.Minute)
	sources = append(sources, cal)
	poll(true, 0)
	out := httptest.NewRecorder()
	s.Metrics.Handler().ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	prefix := "waddleby_operations_total{operation=\"poll\",outcome="
	for _, result := range []string{"error", "timeout"} {
		if !strings.Contains(out.Body.String(), prefix+"\""+result+"\"} 0\n") {
			t.Errorf("rate limit was counted again as %s", result)
		}
	}
	for _, result := range []string{"ok", "deferred", "rate_limit"} {
		if !strings.Contains(out.Body.String(), prefix+"\""+result+"\"} 1\n") {
			t.Errorf("expected one %s poll", result)
		}
	}
	status, err := s.PollStatuses(ctx)
	if err != nil || status[mail.ID].Reason != "catch_up" || !status[cal.ID].NextCheck.Equal(retry) || status[cal.ID].LastSuccess != nil {
		t.Fatal(status, err)
	}
	next := NewStore(db, policy, nil)
	next.Gateway = s.Gateway
	s = next
	now = now.Add(time.Minute)
	poll(false, 2)
	if calls != 5 || calendarCalls != 1 {
		t.Fatal("checkpoint or backoff lost", calls, calendarCalls)
	}
	for range 3 {
		now = now.Add(5 * time.Minute)
		poll(false, 2)
	}
	status, err = s.PollStatuses(ctx)
	if err != nil || status[mail.ID].Reason != "low_activity" {
		t.Fatal(status, err)
	}
	sources[0].FastUntil = now.Add(time.Hour)
	now = now.Add(time.Minute)
	poll(false, 2)
	if calls != 9 {
		t.Fatal("urgent check missed", calls)
	}
	address := func(want string) {
		t.Helper()
		var got string
		if err := db.QueryRow(ctx, "SELECT coalesce((SELECT c->>'address' FROM jsonb_array_elements("+visibleConnections+") c WHERE c->>'id'=$1),'missing')", id).Scan(&got); err != nil || got != want {
			t.Fatalf("connection address %q, want %q (%v)", got, want, err)
		}
	}
	address("")
	sources[0].Address = "office@example.org"
	now = retry
	poll(false, 2)
	address("office@example.org")
	if calendarCalls != 2 {
		t.Fatal("no recovery")
	}
	// A restarted gateway has not read the address again yet.
	sources[0].Address = ""
	now = now.Add(time.Minute)
	poll(false, 2)
	address("office@example.org")
	var kept bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM connector_accounts a,jsonb_array_elements(a.resources) r WHERE a.id=$1 AND r->>'id'='calendar:ev')`, id).Scan(&kept); err != nil || !kept {
		t.Fatal("mail replaced calendar", err)
	}
	welcome := &Job{check: &assistantCheck{Slot: "welcome", Routes: map[string]string{cal.ID: cal.Revision}}}
	raw, _ := json.Marshal([]turn.ToolAccount{cal})
	catalog, err := s.accountCatalog(ctx, welcome, string(raw))
	if err != nil || !welcome.check.read.Load() || !strings.Contains(catalog, "Workshop") || strings.Contains(catalog, "Meeting changed") || strings.Contains(catalog, cal.Principal) {
		t.Fatal("welcome evidence scope", err)
	}
	welcome.check.Routes[cal.ID] = "old"
	welcome.check.read.Store(false)
	catalog, err = s.accountCatalog(ctx, welcome, string(raw))
	if err != nil || welcome.check.read.Load() || strings.Contains(catalog, "Workshop") {
		t.Fatal("stale revisions supplied welcome evidence", err)
	}
	sources[0].Poll = false
	sources[1].Poll = false
	poll(false, 2)
	status, err = s.PollStatuses(ctx)
	if err != nil || len(status) != 0 {
		t.Fatal("stale monitoring", err)
	}

	if _, err := db.Exec(ctx, "UPDATE attention_settings SET learn=true"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO notification_areas(connector,account,subject,area) VALUES($1,$2,'first','studio'),($1,$2,'second','studio')", id, "mcp:"+mail.Principal); err != nil {
		t.Fatal(err)
	}
	job := &Job{main: true}
	check := func(area string) {
		raw, _ := json.Marshal([]turn.ToolAccount{mail})
		out, err := s.accountCatalog(ctx, job, string(raw))
		var results []turn.ToolAccount
		if err != nil || json.Unmarshal([]byte(out), &results) != nil || len(results) != 1 || results[0].Principal != "" || results[0].Area != area {
			t.Fatalf("area mismatch, expected %s, error %v", area, err)
		}
	}
	check("studio")
	if err := db.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&job.attentionRev); err != nil {
		t.Fatal(err)
	}
	change := func(label string) error {
		return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			return job.changeAccountArea(ctx, tx, agenttools.Proposal{Detail: label, Attention: &agenttools.AttentionEdit{Mode: "account", Account: mail.ID, Area: "garden"}})
		})
	}
	if change("Use garden for a different account") == nil {
		t.Fatal("accepted ungrounded change")
	}
	if err := change("Office belongs to garden"); err != nil {
		t.Fatal(err)
	}
	check("garden")
	mail.Principal = "new-grant"
	check("")
	checkRecapPoll(t, s, &now)
	checkWebhookPoll(t, s, now)
	checkGoogleEvents(t, s, now)
	checkMeetEvents(t, s, &now)
}

func TestMeetingSignals(t *testing.T) {
	rows, ok := observations("calendar", `{"events":[
 {"id":"one","summary":"Launch","conferenceData":{"conferenceId":"abc-defg-hij","conferenceSolution":{"key":{"type":"hangoutsMeet"}}},"organizer":{"self":true},"attendees":[{"email":"someone@example.org"}],"start":{"dateTime":"2030-06-11T11:00:00Z"},"end":{"dateTime":"2030-06-11T11:30:00Z"}},
 {"id":"two","summary":"Declined","attendees":[{"self":true,"responseStatus":"declined"},{}],"start":{"dateTime":"2030-06-11T11:00:00Z"},"end":{"dateTime":"2030-06-11T11:30:00Z"}},
 {"id":"three","summary":"Holiday","attendees":[{}],"start":{"date":"2030-06-11"},"end":{"date":"2030-06-12"}}]}`)
	data, _ := json.Marshal(rows)
	if !ok || len(rows) != 3 || rows[0].Meeting == nil || !rows[0].Meeting.Host || rows[0].Meeting.Join != "https://meet.google.com/abc-defg-hij" || rows[1].Meeting != nil || rows[2].Meeting != nil || strings.Contains(string(data), "example.org") {
		t.Fatal("incorrect eligibility or private attendee detail")
	}
}

func checkRecapPoll(t *testing.T, s *Store, now *time.Time) {
	ctx := t.Context()
	s.schedule.scheduledAI = true
	*now = time.Now().UTC().Truncate(time.Second)
	start := now.Add(8 * time.Minute)
	end := start.Add(12 * time.Minute)
	id := "google_4343434343434343.calendar"
	drive := "google_4545454545454545.drive"
	account := turn.ToolAccount{ID: id, Name: "Studio", Revision: "calendar-rule", Service: "calendar", Read: []string{"list_events"}, Principal: "synthetic", Poll: true, Notes: drive, NotesRev: "drive-rule"}
	canceled := false
	s.Gateway = textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if !scope.Scheduled {
			return "", ErrWorkInvalid
		}
		if q.Action == "list_mcp_tools" {
			b, _ := json.Marshal([]turn.ToolAccount{account})
			return string(b), nil
		}
		if q.Tool != "list_events" || q.Account != id {
			return "", ErrWorkInvalid
		}
		status := "confirmed"
		if canceled {
			status = "cancelled"
		}
		return `{"events":[{"id":"meet","recurringEventId":"weekly","attendees":[{}],"organizer":{"self":true},"summary":"Alpine launch","start":{"dateTime":"` + start.Format(time.RFC3339) + `"},"end":{"dateTime":"` + end.Format(time.RFC3339) + `"}},{"id":"canceled","status":"` + status + `","attendees":[{}],"summary":"Canceled","start":{"dateTime":"` + start.Format(time.RFC3339) + `"},"end":{"dateTime":"` + end.Format(time.RFC3339) + `"}}]}`, nil
	})
	if _, err := s.db.Exec(ctx, "UPDATE chat_automation SET initiative='Balanced',paused=false"); err != nil {
		t.Fatal(err)
	}
	if err := s.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		items, seen, err := meetingWindow(ctx, tx, *now, nil, "")
		if err != nil {
			return err
		}
		if len(items) != 2 || !strings.Contains(items[0].body+items[1].body, "hosting") {
			t.Fatalf("expected prep for two meetings: %v", items)
		}
		again, _, err := meetingWindow(ctx, tx, *now, seen, "")
		if len(again) != 0 {
			t.Fatal("duplicate reminder")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	canceled = true
	*now = end.Add(time.Minute)
	if err := s.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(15 * time.Minute)
	if err := s.pollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM chat_schedules WHERE assistant_check->>'calendar'=$1", id).Scan(&n); err != nil || n != 1 {
		t.Fatal("expected exactly one recap", n, err)
	}
	*now = end.Add(22 * time.Minute)
	job, err := s.dispatch(ctx, *now, false)
	if err != nil || job == nil || job.check == nil || job.check.Calendar != id || job.check.Routes[drive] != "drive-rule" || !strings.Contains(job.history[0].Body, "Alpine launch") {
		t.Fatal("missing scoped recap", err)
	}
	if text, _ := job.check.render(`{"summary":"invented"}`); text != "NO_UPDATE" {
		t.Fatal("recap without evidence")
	}
	job.check.observe("search_files", `{"files":[{"id":"note1"},{"id":"note2","trashed":true}]}`)
	if !job.check.discovered(`{"fileId":"note1"}`) || job.check.discovered(`{"fileId":"note2"}`) || job.check.discovered(`{"fileId":"private"}`) {
		t.Fatal("Drive discovery scope")
	}
	job.check.observe("read_file_content", `{"fileContent":""}`)
	if job.check.read.Load() {
		t.Fatal("empty transcript")
	}
	job.check.observe("read_file_content", `{"fileContent":"We decided on blue. Should we use printed labels? I will send the proofs."}`)
	if err = s.finish(ctx, job, `{"summary":"Decided on blue. Unsent draft for Jo.","decisions":[{"text":"Use blue","quote":"We decided on blue."},{"text":"Invented","quote":"We decided on red."}],"agenda":[{"text":"Review printed labels","quote":"Should we use printed labels?"}],"promises":[{"title":"Send the proofs","who":"owner","quote":"I will send the proofs."}],"suggestions":["Review the draft","Prepare minutes"]}`); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(ctx, "SELECT count(*) FROM chat_requests q JOIN messages m ON m.id=q.message_id WHERE m.body LIKE '%Unsent draft for Jo%' AND q.state='pending'").Scan(&n); err != nil || n != 1 {
		t.Fatal("missing recap review", n, err)
	}
	if job.check.Series == "" || job.check.Series == "weekly" {
		t.Fatal("unscoped series")
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		next := &meetingPlan{title: "Alpine launch", start: start.AddDate(0, 0, 7), source: connector.Resource{Meeting: &connector.Meeting{Series: job.check.Series}}}
		render := func() string {
			b := newBrief("Next", *now)
			if e := b.continueSeries(ctx, tx, job.topic, next, *now); e != nil {
				t.Fatal(e)
			}
			return b.text()
		}
		got := render()
		if !strings.Contains(got, "Use blue") || !strings.Contains(got, "Review printed labels") || !strings.Contains(got, "Send the proofs") || strings.Contains(got, "Invented") {
			t.Fatal("missing continuity", got)
		}
		c := assistantCheck{Series: job.check.Series, Calendar: id}
		c.Event = start.AddDate(0, 0, 7).Format(time.RFC3339) + " – " + end.AddDate(0, 0, 7).Format(time.RFC3339) + " busy · Alpine launch"
		decisions, e := c.earlierDecisions(ctx, tx, job.topic, s.schedule.zone)
		if e != nil || len(decisions) != 1 || decisions[0] != "Use blue" {
			t.Fatal("prior decisions", decisions, e)
		}
		c.prior = decisions
		c.observe("read_file_content", `{"fileContent":"We switched to green."}`)
		text, _ := c.render(`{"summary":"Updated","decisions":[{"text":"Use green","quote":"We switched to green.","replaces":"Use blue"},{"text":"Invented","quote":"We chose red.","replaces":"Use blue"}]}`)
		if !strings.Contains(text, "Earlier · Use blue") || strings.Contains(text, "Invented") {
			t.Fatal("unverified reversal", text)
		}
		next.source.Meeting.Series = "same-title-different-account"
		if strings.Contains(render(), "Use blue") {
			t.Fatal("wrong meeting")
		}
		next.source.Meeting.Series = job.check.Series
		if _, e := tx.Exec(ctx, "UPDATE chat_commitments SET state='done',updated_at=$1 WHERE title='Send the proofs'", end.Add(time.Hour)); e != nil {
			return e
		}
		if got := render(); strings.Contains(got, "Still open") || !strings.Contains(got, "Completed since then") {
			t.Fatal(got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Linear takes calendar dates and an explicit field selection. Follow the
// request and one page of its current response format.
func TestLinearAssignments(t *testing.T) {
	since := time.Date(2027, 1, 12, 0, 1, 0, 0, time.UTC)
	var args struct {
		View   struct{ Type string }
		Filter struct {
			Assignee map[string]string `json:"assignee"`
			Updated  map[string]string `json:"updatedAt"`
		}
		Select map[string]bool
		Skip   *int
	}
	if err := json.Unmarshal([]byte(pollCursor{Since: since, Page: 1}.arguments("linear")), &args, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if args.View.Type != "All" || args.Filter.Assignee["$is"] != "current" || args.Filter.Updated["$after"] != "2027-01-10" || !args.Select["statusType"] || args.Select["description"] || args.Skip != nil {
		t.Fatal("request", args)
	}
	var p pollCursor
	rows, next, ok := p.readPage("linear", `{"generatedFilter":"{}","page":{"offset":0,"count":2,"hasMore":false},"issues":[
 {"id":"one","identifier":"OPS-7","title":"Book the hall","url":"https://linear.app/studio/issue/OPS-7/book-the-hall","status":"In Progress","statusType":"started","dueDate":"2027-01-20","updatedAt":"2027-01-12T09:00:00Z","completedAt":null,"canceledAt":null},
 {"id":"two","identifier":"OPS-8","title":"Print tickets","url":"https://linear.app/studio/issue/OPS-8/print-tickets","status":"Shipped","statusType":"completed","dueDate":null,"updatedAt":"2027-01-12T08:00:00Z","completedAt":"2027-01-12T08:00:00Z","canceledAt":null}]}`, 1)
	if !ok || next != "" || len(rows) != 2 || !strings.Contains(rows[0].State, "OPS-7 · Book the hall") {
		t.Fatal("page", rows, next, ok)
	}
	if open := p.Work[rows[0].ID]; open.Closed || open.Due != "2027-01-20" || !p.Work[rows[1].ID].Closed {
		t.Fatal("assignments", p.Work)
	}
	if _, _, ok := p.readPage("linear", `{"page":{"offset":0,"count":0,"hasMore":true},"issues":[]}`, 1); ok {
		t.Fatal("accepted an endless empty page")
	}
}

func checkWebhookPoll(t *testing.T, s *Store, now time.Time) {
	ctx := t.Context()
	for _, service := range []string{"github", "linear"} {
		id := service + "_0123456789abcdef"
		a := connector.Account{ID: id, Label: "Work", User: "mcp:work"}
		route := turn.ToolAccount{ID: id, Service: service, Principal: "work", Poll: true, Revision: "v", Name: "Work", Read: []string{turn.PollTool(service)}}
		plan := pollPlan{source: route}
		claim := func(want bool) *pollClaim {
			t.Helper()
			c, err := s.claimPoll(ctx, plan)
			if err != nil || (c != nil) != want {
				t.Fatal("unexpected claim", service, err)
			}
			return c
		}
		finish := func(c *pollClaim) {
			t.Helper()
			if err := s.completePoll(ctx, c); err != nil {
				t.Fatal(err)
			}
			// Step past the gap that collects a burst.
			if _, err := s.db.Exec(ctx, "UPDATE mcp_polls SET last_success=last_success-interval '10 seconds' WHERE route=$1", a.ID); err != nil {
				t.Fatal(err)
			}
		}
		signal := func(id string) {
			t.Helper()
			if err := s.Webhook(ctx, a, id, "", "", connector.Origin{}, now); err != nil {
				t.Fatal(err)
			}
		}
		finish(claim(true))
		claim(false)
		signal("one")
		c := claim(true)
		signal("two")
		finish(c)
		finish(claim(true))
		signal("one")
		claim(false)
		a.User = "mcp:other"
		signal("three")
		claim(false)
		a.User = "mcp:work"
		signal("four")
		c = claim(true)
		if err := s.delayPoll(ctx, c, turn.GatewayDelay{Until: now.Add(time.Hour)}); err == nil {
			t.Fatal("lost retry")
		}
		signal("five")
		claim(false)
	}
	a := connector.Account{ID: "notion_0123456789abcdef", Label: "Home", User: "mcp:home"}
	event, page := newID(), newID()
	for range 2 {
		if err := s.Webhook(ctx, a, event, "page.content_updated", page, connector.Origin{}, now); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.db.QueryRow(ctx, "select count(*) from connector_events where connector=$1 and account=$2 and resource_id=$3", a.ID, a.User, "notion:"+page).Scan(&n); err != nil || n != 1 {
		t.Fatal("Notion delivery", n, err)
	}

	a = connector.Account{ID: "slack_0123456789abcdef", Label: "Work", User: "mcp:work"}
	for range 2 {
		if err := s.Webhook(ctx, a, "Ev123", "mention from U123 at 1234567890.123456 · Proposal approved?", "C123", connector.Origin{}, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM connector_events WHERE connector=$1 AND account=$2 AND resource_id='slack:C123' AND body LIKE '%Proposal approved?%'", a.ID, a.User).Scan(&n); err != nil || n != 1 {
		t.Fatal("Slack delivery", n, err)
	}
}

// A Google announcement starts the permitted check at once, at any hour.
// A burst becomes one more check after a short gap.
func checkGoogleEvents(t *testing.T, base *Store, now time.Time) {
	ctx := t.Context()
	s := NewStore(base.db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, start: 0, end: 24*60 - 1}, nil)
	s.Metrics = base.Metrics
	const account = "google_fedcba9876543210"
	for service, gap := range map[string]time.Duration{"calendar": 10 * time.Second, "drive": 2 * time.Minute} {
		route := account + "." + service
		plan := pollPlan{night: true, source: turn.ToolAccount{ID: route, Service: service, Principal: "home", Poll: true, Revision: "v", Name: "Home", Read: []string{turn.PollTool(service)}}}
		claim := func(want bool) *pollClaim {
			t.Helper()
			c, err := s.claimPoll(ctx, plan)
			if err != nil || (c != nil) != want {
				t.Fatal("unexpected claim", service, err)
			}
			return c
		}
		signal := func(principal string, woken bool) {
			t.Helper()
			if err := s.SourceChanged(ctx, route, principal); err != nil {
				t.Fatal(err)
			}
			select {
			case <-s.pollNow:
				if !woken {
					t.Fatal("woke for nothing")
				}
			default:
				if woken {
					t.Fatal("waits for the next tick")
				}
			}
		}
		if err := s.completePoll(ctx, claim(true)); err != nil {
			t.Fatal(err)
		}
		signal("mcp:someone-else", false)
		now = now.Add(gap)
		claim(false)
		signal("mcp:home", true)
		signal("mcp:home", false)
		c := claim(true)
		signal("mcp:home", true) // Arrives while the check is running.
		if err := s.completePoll(ctx, c); err != nil {
			t.Fatal(err)
		}
		claim(false)
		now = now.Add(gap)
		if err := s.completePoll(ctx, claim(true)); err != nil {
			t.Fatal(err)
		}
		now = now.Add(gap)
		claim(false)
	}
	if err := s.SourceChanged(ctx, "github_fedcba9876543210", "mcp:home"); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"linear_fedcba9876543210", account + ".tasks", account, ""} {
		if err := s.SourceChanged(ctx, route, "mcp:home"); !errors.Is(err, ErrWorkInvalid) {
			t.Fatal("accepted", route, err)
		}
	}
}

func TestWelcomeInboxBoundToReview(t *testing.T) {
	calls := 0
	s := Store{Gateway: textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		calls++
		if !scope.Scheduled || scope.Topic != "main" || scope.Routes[q.Account] != "grant-a" || q.Action != turn.WelcomeInbox || q.Tool != "search_threads" || q.Arguments != "" {
			t.Fatal("wrong welcome scope")
		}
		return `{"messages":[{"from":"sender@example.org","subject":"Meeting brief","body":"hidden body"}]}`, nil
	})}
	j := Job{topic: "main", check: &assistantCheck{Slot: "welcome", Routes: map[string]string{"work": "grant-a"}}}
	for range 2 {
		output, err := s.accountCatalog(t.Context(), &j, `[{"account":"work","service":"gmail","principal":"hidden principal","poll":true,"read":["search_threads","get_message"]},{"account":"personal","service":"gmail","principal":"hidden other","poll":true,"read":["search_threads"]}]`)
		if err != nil || !strings.Contains(output, "Meeting brief") || strings.Contains(output, "hidden") || strings.Contains(output, "search_threads") || strings.Contains(output, "get_message") {
			t.Fatal("scope leak or missing evidence", output, err)
		}
	}
	if calls != 1 || !j.check.read.Load() {
		t.Fatal("expected only one bounded read per review")
	}
}

func TestMeetOccurrenceRead(t *testing.T) {
	ctx := t.Context()
	const catalog = `[{"account":"account.meet","service":"meet","principal":"grant","read":["read_meet_transcript"]}]`
	for _, state := range []string{"processing", "ready"} {
		reads := 0
		var s Store
		s.Gateway = textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
			if q.Action == "list_mcp_tools" {
				return catalog, nil
			}
			var args map[string]string
			if !scope.Scheduled || scope.Calendar != "cal" || scope.Routes["account.meet"] != "chosen" || q.Tool != "read_meet_transcript" || q.Account != "account.meet" || json.Unmarshal([]byte(q.Arguments), &args) != nil || args["at"] != "2026-12-01T11:30:00Z" || args["meetingCode"] != "abc-defg-hij" {
				t.Fatal("incorrect grant or occurrence")
			}
			reads++
			return `{"state":"` + state + `","text":"[00:03] Lee · Review the mockup."}`, nil
		})
		j := &Job{topic: "main", scheduled: true, check: &assistantCheck{Calendar: "cal", Routes: map[string]string{"cal": "cal-rev", "account.meet": "chosen"}, Meet: &meetOccurrence{Account: "account.meet", Code: "abc-defg-hij", At: time.Date(2026, 12, 1, 11, 30, 0, 0, time.UTC)}}}
		if err := s.checkJobAccess(ctx, j); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			out, err := s.accountCatalog(ctx, j, catalog)
			if err != nil || strings.Contains(out, "grant") || strings.Contains(out, "abc-defg-hij") || strings.Contains(out, "mockup") != (state == "ready") || j.check.read.Load() != (state == "ready") {
				t.Fatal("wrong evidence", out, err)
			}
		}
		if reads != 1 {
			t.Fatal("expected one transcript request per turn")
		}
	}
}
func TestGitHubRepositories(t *testing.T) {
	const api = "https://api.github.com/repos/lake/ferry"
	for want, raw := range map[string]string{
		"lake/ferry#7 · Fix login": `"subject":{"type":"PullRequest","title":"Fix login","url":"` + api + `/pulls/7"}`,
		"lake/ferry#8 · Crash":     `"subject":{"type":"Issue","title":"Crash","url":"` + api + `/issues/8"}`,
		"lake/ferry · v2.0":        `"subject":{"type":"Release","title":"v2.0","url":"` + api + `/releases/9"}`,
		"lake/ferry · Ideas":       `"repository":{"full_name":"lake/ferry"},"subject":{"type":"Discussion","title":"Ideas","url":null}`,
		"No repository":            `"subject":{"type":"Discussion","title":"No repository"}`,
	} {
		rows, ok := observations("github", `[{"id":"a",`+raw+`}]`)
		if !ok || len(rows) != 1 || rows[0].State != want {
			t.Fatal("got", rows, "want", want)
		}
	}
}

func TestExternalAssignments(t *testing.T) {
	for _, tc := range []struct {
		service, raw, key string
		closed            bool
	}{
		{"linear", `{"issues":[{"id":"a","title":"Assigned","status":"In Progress"}]}`, "issue:a", false},
		{"linear", `{"issues":[{"id":"a","title":"Assigned","statusType":"completed"}]}`, "issue:a", true},
		{"github", `[{"id":"a","reason":"review_requested","unread":true,"subject":{"type":"PullRequest","title":"Review"}}]`, "notification:a", false},
		{"github", `[{"id":"a","reason":"subscribed","unread":true,"subject":{"type":"Issue","title":"Ignore"}}]`, "notification:a", true},
	} {
		p := pollCursor{Started: time.Now()}
		_, _, ok := p.readPage(tc.service, tc.raw, 1)
		w, found := p.Work[tc.key]
		if !ok || !found || w.Closed != tc.closed {
			t.Fatal(tc.service, tc.key, w)
		}
	}
}

func TestIssueEvidenceOrder(t *testing.T) {
	accounts := []connector.Account{
		{ID: "linear", Resources: []connector.Resource{{ID: "APP-7", Version: "1"}}},
		{ID: "github", Resources: []connector.Resource{
			{ID: "ambiguous", State: "APP-7 and APP-8", Version: "1"},
			{ID: "first", State: "APP-7 fixes APP-7", Version: "1"},
			{ID: "second", State: "APP-7", Version: "1"},
		}},
		{ID: "notion", Resources: []connector.Resource{{ID: "third", State: "APP-7", Version: "1"}}},
	}
	items := []wakeItem{{Resource: "APP-7", version: "1"}, {Resource: "APP-7", version: "old"}, {Resource: "APP-7", version: "1"}}
	if err := matchEvidence(accounts, "linear", items); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 2} {
		if len(items[i].refs) != 1 || items[i].refs[0].key != "first" {
			t.Fatalf("wrong citation for item %d: %v", i, items[i].refs)
		}
	}
	if items[1].Related != "" {
		t.Fatal("stale revision linked")
	}
}

func TestLocalDataDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	now := time.Now().UTC().Truncate(time.Second)
	if _, e := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); e != nil {
		t.Fatal(e)
	}
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var accounts []turn.ToolAccount
	for _, id := range []string{"weather", "maps", "sbb", "holidays"} {
		accounts = append(accounts, turn.ToolAccount{Service: id, ID: id + "_0123456789abcdef", Name: "Station", Principal: "sample", Revision: "r1", Read: []string{turn.PollTool(id)}, Poll: true})
	}
	signal := "initial"
	origin := now
	s.Gateway = textGateway(func(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			raw, _ := json.Marshal(accounts)
			return string(raw), nil
		}
		if !scope.Scheduled || scope.PollRevision != "r1" || q.Arguments != "{}" {
			return "", ErrWorkInvalid
		}
		return `{"source":"fixture","facts":[{"key":"dayoff:` + origin.Format(time.DateOnly) + `:holiday","text":"Updated local data","signal":"` + signal + `"}]}`, nil
	})
	poll := func(count int) {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM connector_events").Scan(&n); err != nil || n != count {
			t.Fatal(n, count, err)
		}
	}
	poll(0)
	var mode string
	if err := db.QueryRow(ctx, "SELECT day_mode($1::text::timestamp)", wall(origin)).Scan(&mode); err != nil || mode != "off" {
		t.Fatal(mode, err)
	}
	now = now.Add(7 * time.Hour)
	signal = "changed"
	poll(4)
	now = now.Add(7 * time.Hour)
	poll(4)
	for _, a := range accounts {
		if err := s.WithdrawReports(ctx, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM mcp_polls").Scan(&n); err != nil || n != 0 {
		t.Fatal("revoked polling", n, err)
	}
}
