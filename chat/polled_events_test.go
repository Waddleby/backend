package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

// Gateway accounts are read on a schedule and never send a heartbeat. Follow
// real polled observations through screening, routing, evidence and delivery.
func TestPolledEventsDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: 2 * time.Minute, Decide: func(context.Context, triage.Batch) (triage.Result, error) {
		return triage.Result{}, ErrWorkInvalid
	}}); err != nil {
		t.Fatal(err)
	}

	const google, rail = "google_0123456789abcdef", "sbb_0123456789abcdef"
	mail := turn.ToolAccount{ID: google + ".gmail", Principal: "owner", Revision: "r1", Name: "Personal", Service: "gmail", Read: []string{"search_threads"}, Poll: true}
	calendar := turn.ToolAccount{ID: google + ".calendar", Principal: "owner", Revision: "r1", Name: "Personal", Service: "calendar", Read: []string{"list_events"}, Poll: true}
	train := turn.ToolAccount{ID: rail, Principal: "rail", Revision: "r1", Name: "SBB", Service: "sbb", Read: []string{turn.PollTool("sbb")}, Poll: true}
	sources := []turn.ToolAccount{mail, calendar, train}
	start := now.Add(20 * time.Hour).Truncate(time.Hour)
	messages, history := `[]`, 100
	s.Gateway = func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		switch {
		case q.Action == "list_mcp_tools":
			raw, err := json.Marshal(sources)
			return string(raw), err
		case q.Account == mail.ID:
			return fmt.Sprintf(`{"cursor":{"historyId":"%d"},"messages":%s}`, history, messages), nil
		case q.Account == calendar.ID:
			return fmt.Sprintf(`{"events":[{"id":"review","summary":"Zurich design review","start":{"dateTime":%q},"end":{"dateTime":%q}}]}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)), nil
		case q.Account == rail:
			return `{"source":"fixture","facts":[{"key":"journey:one","text":"IC 1 Bern → Zurich HB · platform 7 · arrives 10:28","signal":"normal"}]}`, nil
		}
		return "", ErrWorkInvalid
	}
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Reach the end of the batching window. The inventory keeps the age that
	// it would have in a running installation.
	wait := func(d time.Duration) {
		t.Helper()
		seconds := d.Seconds()
		exec("UPDATE connector_accounts SET seen_at=seen_at-make_interval(secs=>$1),read_at=read_at-make_interval(secs=>$1)", seconds)
		exec("UPDATE connector_events SET received_at=received_at-make_interval(secs=>$1) WHERE state='queued'", seconds)
		exec("UPDATE mcp_polls SET next_check=next_check-make_interval(secs=>$1),last_success=last_success-make_interval(secs=>$1)", seconds)
		if err := s.screen(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	take := func(stage turn.ConnectorStage) *Job {
		t.Helper()
		var j *Job
		err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			var err error
			j, err = s.claimEvent(ctx, tx, s.schedule, now, false)
			return j != nil, err
		})
		if err != nil || j == nil || j.stage != stage || len(j.events) != 1 {
			t.Fatal("no matching batch", stage, j, err)
		}
		return j
	}
	decide := func(j *Job, d decision) {
		t.Helper()
		s.Process(ctx, j, "", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
	}
	expect := func(id, state, reason string) {
		t.Helper()
		var got, why string
		if err := db.QueryRow(ctx, "SELECT state,coalesce(reason,'') FROM connector_events WHERE id=$1", id).Scan(&got, &why); err != nil || got != state || why != reason {
			t.Fatalf("event is %s/%s, want %s/%s (%v)", got, why, state, reason, err)
		}
	}
	current := func(id string) string {
		t.Helper()
		var reason string
		if err := db.QueryRow(ctx, "SELECT reason FROM wake_status WHERE id=$1", id).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		return reason
	}
	poll()

	t.Run("useful mail survives batching", func(t *testing.T) {
		now = now.Add(6 * time.Minute)
		history++
		messages = `[{"id":"offer","thread":"t1","from":"jo@example.org","subject":"Contract expires tomorrow"}]`
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		decide(j, decision{Decision: "notify", Summary: "The contract expires tomorrow."})
		expect(j.id, "delivered", "timely")
		// Mail is immutable. A later inbox check must not retract the notice.
		now = now.Add(6 * time.Minute)
		history++
		messages = `[]`
		poll()
		if why := current(j.id); why != "" {
			t.Fatal("delivered mail became", why)
		}
	})

	t.Run("a login code goes only to the owner", func(t *testing.T) {
		var main string
		if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
			t.Fatal(err)
		}
		f := workspaceFixture{t, ctx, s, main}
		choose := func(mode string, want error) {
			t.Helper()
			var rev int64
			if err := db.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&rev); err != nil {
				t.Fatal(err)
			}
			f.do(WorkChange{Action: "login_codes", Rev: rev, Status: mode}, want)
		}
		receive := func(id string) {
			t.Helper()
			now = now.Add(6 * time.Minute)
			history++
			messages = fmt.Sprintf(`[{"id":%q,"thread":%q,"from":"no-reply@example.org","subject":"Your login code","code":"482913"}]`, id, id)
			poll()
		}
		shown := func() []Message {
			t.Helper()
			page, err := s.History(ctx, Window{Workspace: true, Limit: 50, Cursor: 1 << 60})
			if err != nil {
				t.Fatal(err)
			}
			var found []Message
			for _, m := range page.Messages {
				if m.LoginCode != nil {
					found = append(found, m)
				}
			}
			return found
		}
		// A code from a gateway that has not seen the change yet is dropped.
		receive("28c2f0a9b7d3e410")
		if len(shown()) != 0 {
			t.Fatal("hidden code shown")
		}
		exec("UPDATE connector_events SET state='silent' WHERE resource_id='mail:28c2f0a9b7d3e410'")
		choose("forward", ErrWorkInvalid)
		choose("notify", nil)
		if mode, err := s.LoginCodes(ctx); err != nil || mode != "notify" {
			t.Fatal(mode, err)
		}
		exec(`INSERT INTO push_devices(id,token,quiet,zone) VALUES('5d5b1f0e-3c57-4c0e-9d7c-0f6d1c1b7a10',repeat('ab',32),true,'UTC')`)
		defer exec("DELETE FROM push_devices")
		now = time.Date(now.Year(), now.Month(), now.Day()+1, 3, 0, 0, 0, time.UTC)
		receive("28c2f0a9b7d3e411")
		got := shown()
		if len(got) != 1 || got[0].LoginCode.Code != "482913" || !strings.Contains(got[0].Body, "no-reply@example.org") || !strings.Contains(got[0].Body, "mail.google.com") {
			t.Fatal("code not shown", got)
		}
		var event string
		if err := db.QueryRow(ctx, "SELECT id::text FROM connector_events WHERE message_id=$1", got[0].ID).Scan(&event); err != nil {
			t.Fatal(err)
		}
		expect(event, "delivered", "login_code")
		var leaked int
		if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM messages WHERE body LIKE '%482913%')+(SELECT count(*) FROM connector_events e WHERE e::text LIKE '%482913%')
 +(SELECT count(*) FROM connector_accounts a WHERE a::text LIKE '%482913%')+(SELECT count(*) FROM mcp_polls p WHERE p::text LIKE '%482913%')`).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatal("code stored elsewhere", leaked, err)
		}
		// Reading the same mail again sends nothing new.
		history++
		poll()
		if len(shown()) != 1 {
			t.Fatal("repeated")
		}
		var alerts []push.Alert
		if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { alerts = append(alerts, a); return push.Sent }); err != nil || len(alerts) != 1 || alerts[0].Kind != "code" || alerts[0].MessageID != got[0].ID {
			t.Fatal("push at night", alerts, err)
		}
		receive("28c2f0a9b7d3e412")
		exec("DELETE FROM login_codes")
		exec("INSERT INTO login_codes(message_id,code,expires_at) SELECT message_id,'482913',now() FROM connector_events WHERE reason='login_code'")
		if len(shown()) != 0 {
			t.Fatal("expired code shown")
		}
		if err := s.expireCodes(ctx); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM login_codes)+(SELECT count(*) FROM chat_push)").Scan(&left); err != nil || left != 0 {
			t.Fatal("expired code or alert kept", left, err)
		}
		receive("28c2f0a9b7d3e413")
		choose("hide", nil)
		if len(shown()) != 0 {
			t.Fatal("code kept after hiding")
		}
	})

	t.Run("sign-in mail becomes a question", func(t *testing.T) {
		type row struct{ Event, Message, Request, Detail, Body, State string }
		ask := func(id string) row {
			t.Helper()
			now = now.Add(6 * time.Minute)
			history++
			messages = fmt.Sprintf(`[{"id":%q,"thread":%q,"from":"no-reply@example.org","subject":"New sign-in to your account https://evil.example"}]`, id, id)
			poll() // The question must not wait for the batching window.
			var r row
			if err := db.QueryRow(ctx, `SELECT e.id::text,m.id::text,r.id::text,r.proposal->>'detail',m.body,r.state FROM connector_events e JOIN messages m ON m.id=e.message_id JOIN chat_requests r ON r.message_id=m.id
 WHERE e.resource_id='mail:'||$1`, id).Scan(&r.Event, &r.Message, &r.Request, &r.Detail, &r.Body, &r.State); err != nil {
				t.Fatal("no question", err)
			}
			expect(r.Event, "delivered", "sign_in")
			if r.Detail != "no-reply@example.org reported a new sign-in. Was this you?" || strings.Contains(r.Body, "evil") || !strings.Contains(r.Body, "mail.google.com") {
				t.Fatal("question", r)
			}
			return r
		}
		var main string
		if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
			t.Fatal(err)
		}
		f := workspaceFixture{t, ctx, s, main}
		answer := func(r row, choice string) (last string) {
			t.Helper()
			f.do(WorkChange{Action: "answer", Target: r.Request, Selections: []string{choice}}, nil)
			if j, err := s.NextJob(ctx, false); err != nil || j != nil {
				t.Fatal("answer started a model turn", j, err)
			}
			if err := db.QueryRow(ctx, "SELECT body FROM messages WHERE topic_id=$1 ORDER BY created_at DESC LIMIT 1", main).Scan(&last); err != nil {
				t.Fatal(err)
			}
			return last
		}
		first, second := ask("18c2f0a9b7d3e415"), ask("18c2f0a9b7d3e416")
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			busy, err := conversationBusy(ctx, tx, main)
			if busy {
				t.Error("an open sign-in question holds other updates")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if last := answer(first, "1"); last != second.Body {
			t.Fatal("confirming a sign-in needs no reply", last)
		}
		if last := answer(second, "2"); !strings.Contains(last, "change your password") {
			t.Fatal("missing advice", last)
		}
		messages = `[]`
	})

	t.Run("a moved meeting is compared with the watched train", func(t *testing.T) {
		now = now.Add(20 * time.Minute)
		start = start.Add(-2 * time.Hour)
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		if previous := j.events[0].Previous; !strings.Contains(previous, start.Add(2*time.Hour).Format(time.RFC3339)) {
			t.Fatal("router cannot see the earlier time", previous)
		}
		if body := j.history[len(j.history)-1].Body; !strings.Contains(body, `"sources":["`+google+`","`+rail+`"]`) {
			t.Fatal("router cannot see what an investigation could check", body)
		}
		decide(j, decision{Decision: "investigate"})
		j = take(turn.Investigate)
		if body := j.history[len(j.history)-1].Body; !strings.Contains(body, rail) || !strings.Contains(body, google) {
			t.Fatal("connected sources are not offered", body)
		}
		s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Lookup(turn.SnapshotQuery{Source: rail, Query: "Zurich"})
			if err != nil || len(page.Entities) != 1 || page.Entities[0].Citation == "" {
				t.Fatal("journey lookup", page, err)
			}
			if page, err = r.Lookup(turn.SnapshotQuery{Source: google, Query: "contract"}); err != nil || len(page.Entities) != 1 {
				t.Fatal("recent mail is not searchable after an empty check", page, err)
			}
			if page, err = r.Lookup(turn.SnapshotQuery{Source: rail, Query: "Zurich"}); err != nil {
				t.Fatal(err)
			}
			return answerFor(t, j.id, decision{Decision: "notify", Summary: "Your train arrives after the review starts.", Finding: "conflict", Citations: []string{page.Entities[0].Citation}}), nil
		}, nil)
		expect(j.id, "delivered", "timely")
		var retained string
		if err := db.QueryRow(ctx, "SELECT prior_state FROM connector_events WHERE id=$1", j.id).Scan(&retained); err != nil || retained != "" {
			t.Fatal("assessed event keeps its earlier state", retained, err)
		}
	})

	t.Run("a revision, an outage and withdrawn access still count", func(t *testing.T) {
		now = now.Add(20 * time.Minute)
		start = start.Add(-time.Hour)
		poll()
		wait(124 * time.Second)
		j := take(turn.Route)
		if why := current(j.id); why != "" {
			t.Fatal("fresh change is", why)
		}
		exec("UPDATE mcp_polls SET failures=3 WHERE route=$1", calendar.ID)
		if why := current(j.id); why != "unverified" {
			t.Fatal("failing source is", why)
		}
		exec("UPDATE mcp_polls SET failures=0,next_check=now()-interval '3 minutes' WHERE route=$1", calendar.ID)
		if why := current(j.id); why != "unverified" {
			t.Fatal("overdue source is", why)
		}
		exec("UPDATE mcp_polls SET next_check=now()+interval '3 minutes' WHERE route=$1", calendar.ID)
		start = start.Add(-time.Hour)
		now = now.Add(20 * time.Minute)
		poll()
		if why := current(j.id); why != "superseded" {
			t.Fatal("moved again but event is", why)
		}
		sources = []turn.ToolAccount{mail, train}
		poll()
		if why := current(j.id); why != "unverified" {
			t.Fatal("disabled calendar is", why)
		}
		decide(j, decision{Decision: "notify", Summary: "The review moved."})
		expect(j.id, "silent", "unverified")
	})

	t.Run("sign-in questions follow the owner's setting", func(t *testing.T) {
		exec("INSERT INTO push_devices(id,token,quiet,zone) VALUES($1,$2,false,'UTC')", newID(), strings.Repeat("ab", 32))
		minute := now.Hour()*60 + now.Minute()
		s.schedule.start, s.schedule.end = (minute+1430)%1440, (minute+300)%1440
		var rev int64
		for i, tc := range []struct {
			mode, state   string
			shown, pushes int
		}{{"", "delivered", 1, 1}, {"sign_in_morning", "delivered", 0, 0}, {"sign_in_off", "queued", 0, 0}} {
			if tc.mode != "" {
				if err := db.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&rev); err != nil {
					t.Fatal(err)
				}
				if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
					return changeAttention(ctx, tx, rev, agenttools.AttentionEdit{Mode: tc.mode})
				}); err != nil {
					t.Fatal(err)
				}
			}
			now = now.Add(35 * time.Minute) // The inbox is checked every 30 minutes at night.
			history++
			id := fmt.Sprintf("night%d", i)
			messages = fmt.Sprintf(`[{"id":%q,"thread":%q,"from":"no-reply@example.org","subject":"New login from Chrome"}]`, id, id)
			poll()
			var state string
			var shown, pushes int
			if err := db.QueryRow(ctx, `SELECT e.state,(SELECT count(*) FROM chat_requests r WHERE r.message_id=e.message_id AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id)),
 (SELECT count(*) FROM chat_push p WHERE p.message_id=e.message_id) FROM connector_events e WHERE e.resource_id='mail:'||$1`, id).Scan(&state, &shown, &pushes); err != nil || state != tc.state || shown != tc.shown || pushes != tc.pushes {
				t.Fatalf("%+v: %s shown=%d pushes=%d %v", tc, state, shown, pushes, err)
			}
			if tc.mode == "" {
				if err := s.deliverOne(ctx, func(context.Context, push.Alert) push.Outcome { t.Error("push during quiet hours"); return push.Sent }); err != nil {
					t.Fatal(err)
				}
			}
		}
		s.schedule.start, s.schedule.end = 0, 0
		if err := s.releaseQuestions(ctx, now); err != nil {
			t.Fatal(err)
		}
		var held int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM attention_waiting").Scan(&held); err != nil || held != 0 {
			t.Fatal("question never arrived", held, err)
		}
	})
}

// The same invitation can appear in two connected calendars. Prepare it once,
// with evidence from its own account, and stop when the invitation is gone.
func TestPolledMeetingsDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	s.triage.Investigations = "sources"

	const work, home = "google_0123456789abcdef", "google_fedcba9876543210"
	account := func(id, service, tool string) turn.ToolAccount {
		return turn.ToolAccount{ID: id + "." + service, Principal: "owner-" + id, Revision: "r1", Name: "Calendar", Service: service, Read: []string{tool}, Poll: true}
	}
	sources := []turn.ToolAccount{account(work, "calendar", "list_events"), account(work, "gmail", "search_threads"), account(home, "calendar", "list_events"), account(home, "gmail", "search_threads")}
	exec("INSERT INTO mcp_area_choices(route,principal,area) VALUES($1,$2,'work')", sources[0].ID, "mcp:"+sources[0].Principal)
	exec(`UPDATE attention_settings SET areas=areas||'{"work":{"mode":"anytime"}}'`)
	start := now.Add(59 * time.Minute)
	invited := true
	s.Gateway = func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		switch {
		case q.Action == "list_mcp_tools":
			raw, err := json.Marshal(sources)
			return string(raw), err
		case strings.HasSuffix(q.Account, ".gmail"):
			subject := "Harbour timetable revision"
			if strings.HasPrefix(q.Account, home) {
				subject = "Private dentist reminder"
			}
			return fmt.Sprintf(`{"cursor":{"historyId":"1"},"messages":[{"id":%q,"thread":"t","from":"desk@example.org","subject":%q}]}`, q.Account[7:12], subject), nil
		case !invited:
			return `{"events":[]}`, nil
		}
		return fmt.Sprintf(`{"events":[{"id":"shared-invite","summary":"Harbour timetable","start":{"dateTime":%q},"end":{"dateTime":%q},"attendees":[{"self":true},{"responseStatus":"accepted"}],"conferenceData":{"conferenceId":"abc-defg-hij","conferenceSolution":{"key":{"type":"hangoutsMeet"}}}}]}`,
			start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)), nil
	}
	poll := func() {
		t.Helper()
		if err := s.pollOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(at time.Time) {
		t.Helper()
		if err := s.planMeetings(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, query).Scan(&n); err != nil || n != want {
			t.Fatalf("got %d, want %d for %s (%v)", n, want, query, err)
		}
	}
	joins := func() int {
		t.Helper()
		p, err := s.History(ctx, Window{Forward: true, Limit: 10, Workspace: true})
		if err != nil || p.Workspace == nil {
			t.Fatal(err)
		}
		n := 0
		for _, h := range p.Workspace.Highlights {
			if h.Kind == "meeting" && h.Join == "https://meet.google.com/abc-defg-hij" {
				n++
			}
		}
		return n
	}
	poll()
	plan(now)
	count("SELECT count(*) FROM agent_jobs WHERE kind='preparation' AND state='queued'", 1)
	var inputs string
	if err := db.QueryRow(ctx, "SELECT inputs::text FROM agent_jobs WHERE kind='preparation'").Scan(&inputs); err != nil || !strings.Contains(inputs, "Harbour timetable revision") || strings.Contains(inputs, "dentist") || strings.Contains(inputs, "@") {
		t.Fatal("preparation mixes accounts or lacks evidence", inputs, err)
	}

	digest := newID()
	exec(`INSERT INTO brief_plans(id,topic_id,title,at_local,days,sections,tomorrow,next_at,trigger_kind)
 SELECT $1,id,'My meetings','08:00','{mon}','{calendar}',false,now()+interval '1 hour','meeting' FROM topics WHERE is_chat`, digest)
	plan(start.Add(-9 * time.Minute))
	count("SELECT count(*) FROM meeting_notices", 0)
	exec("UPDATE brief_plans SET next_at=NULL WHERE id=$1", digest)

	plan(start.Add(-9 * time.Minute))
	plan(start.Add(-8 * time.Minute))
	count("SELECT count(*) FROM meeting_notices", 1)
	count("SELECT count(*) FROM chat_briefs WHERE content->>'area'='work'", 1)
	if n := joins(); n != 1 {
		t.Fatal("join action", n)
	}
	now = now.Add(20 * time.Minute)
	invited = false
	poll()
	if n := joins(); n != 0 {
		t.Fatal("withdrawn invitation still offers a join action", n)
	}

	// Mail and calendar share an account record. Each keeps its own area.
	now = now.Add(20 * time.Minute)
	start, invited = start.Add(3*time.Hour), true
	poll()
	areas := map[string]string{}
	for range 2 {
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			j, err := s.claimEvent(ctx, tx, s.schedule, now, false)
			if err == nil {
				areas[j.source] = j.events[0].AccountArea
				planned, e := areaAppointments(ctx, tx, now, start.Add(time.Hour), now, "work")
				if e != nil || len(planned) != 1 {
					t.Error("work agenda depends on poll order", planned, e)
				}
			}
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(areas) != 2 || areas[work] != "work" || areas[home] != "" {
		t.Fatal("event areas", areas)
	}
}
