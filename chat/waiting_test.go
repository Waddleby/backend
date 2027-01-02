package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// Someone who writes to the owner is not held up by news, and news still
// arrives, once, even if the worker restarts while it waits.
func TestWaitingDatabase(t *testing.T) {
	f := newOutageFixture(t)
	// The next brief is far away or close, whatever time the test runs at.
	brief := func(in time.Duration) {
		at := time.Now().UTC().Add(in)
		policy, err := NewSchedulePolicy("UTC", at.Add(-time.Hour).Format("15:04")+"-"+at.Format("15:04"), true, true)
		if err != nil {
			t.Fatal(err)
		}
		f.store.schedule = policy
	}
	brief(12 * time.Hour)
	restart := func() {
		fresh := NewStore(f.store.db, f.store.schedule, nil)
		fresh.Metrics = f.store.Metrics
		fresh.pushEnabled.Store(true)
		if err := fresh.ConfigureTriage(TriageConfig{Mode: "local"}); err != nil {
			t.Fatal(err)
		}
		f.store = fresh
	}
	restart()
	slack := connector.Account{ID: "slack_0123456789abcdef", User: "mcp:owner"}
	say := func(channel, text, audience string) {
		t.Helper()
		if err := f.store.Webhook(f.ctx, slack, newID(), text, channel, connector.Origin{Audience: audience}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// check returns the size of every group that is sorted now.
	check := func(want ...int) {
		t.Helper()
		if err := f.store.screen(f.ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		f.exec("UPDATE connector_accounts SET seen_at=now(),read_at=now()")
		var got []int
		for {
			j, err := f.store.dispatch(f.ctx, time.Now(), false)
			if err != nil {
				t.Fatal(err)
			}
			if j == nil {
				break
			}
			got = append(got, len(j.events))
			f.store.Process(f.ctx, j, turn.Runner(judge), nil)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("groups %v, want %v\n%s", got, want, f.trail())
		}
	}

	f.arrive("linear", "1", false, map[string]string{"issue:1": "OPS-1 was edited"})
	f.exec("UPDATE connector_events SET check_by=received_at+interval '15 minutes' WHERE connector='linear'")
	say("C1", "reply in a thread", connector.AudienceThread)
	f.pass(2 * time.Minute)
	check()
	say("D1", "direct message · Are you there?", connector.AudienceDirect)
	f.pass(10 * time.Second)
	say("D1", "direct message · The client is waiting", connector.AudienceDirect)
	f.pass(12 * time.Second)
	check() // Still typing.
	restart()
	f.pass(10 * time.Second)
	check(3) // Both messages, and the thread of the same account.
	f.pass(10 * time.Minute)
	check()
	restart()
	f.pass(3 * time.Minute)
	check(1)
	f.pass(time.Hour)
	check()

	// A conversation without a pause does not wait for one.
	for range 7 {
		say("D1", "direct message · and another thing", connector.AudienceDirect)
		f.pass(10 * time.Second)
	}
	check(7)

	// What misses the brief would arrive a day later.
	say("C1", "reply in a thread", connector.AudienceThread)
	f.pass(time.Minute)
	check()
	brief(4 * time.Minute)
	check(1)
}

// Later reads list only newer changes, or another service of the same account.
// An update that waits meanwhile still reaches the owner, but a cancelled
// appointment does not.
func TestWaitingAcrossReadsDatabase(t *testing.T) {
	f := newOutageFixture(t)
	if err := f.store.ConfigureTriage(TriageConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.store.schedule.clock = func() time.Time { return now }
	day := func(id, title string) string {
		at := now.Add(40 * time.Hour).UTC()
		return fmt.Sprintf(`{"id":%q,"status":"confirmed","summary":%q,"start":{"dateTime":%q},"end":{"dateTime":%q}}`, id, title, at.Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339))
	}
	const google = "google_0123456789abcdef"
	pages := map[string]string{}
	empty := func() {
		pages = map[string]string{"github": `[]`, "drive": `{"files":[]}`, "tasks": `{"items":[]}`, "calendar": `{"events":[]}`}
	}
	empty()
	var accounts []turn.ToolAccount
	for id, service := range map[string]string{"github_0123456789abcdef": "github", google + ".drive": "drive", google + ".tasks": "tasks", google + ".calendar": "calendar"} {
		accounts = append(accounts, turn.ToolAccount{ID: id, Principal: "owner", Revision: "r1", Name: "Work", Service: service, Read: []string{turn.PollTool(service)}, Poll: true})
	}
	f.store.Gateway = textGateway(func(_ context.Context, _ turn.Scope, q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			raw, err := json.Marshal(accounts)
			return string(raw), err
		}
		for _, a := range accounts {
			if a.ID == q.Account {
				return pages[a.Service], nil
			}
		}
		return "", ErrWorkInvalid
	})
	poll := func() {
		t.Helper()
		if err := f.store.pollOnce(f.ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(6 * time.Minute)
	}
	poll()
	pages["github"] = `[{"id":"1","updated_at":"a","reason":"ci_activity","unread":true,"repository":{"full_name":"acme/site"},"subject":{"title":"Build failed","type":"CheckSuite"}}]`
	pages["drive"] = `{"files":[{"id":"f1","name":"Budget 2027","modifiedTime":"a"}]}`
	pages["calendar"] = `{"events":[` + day("kept", "Review") + "," + day("gone", "Cancelled lunch") + `]}`
	poll()
	empty()
	pages["calendar"] = `{"events":[` + day("kept", "Review") + `]}`
	poll()
	poll()
	if err := f.store.screen(f.ctx, now); err != nil {
		t.Fatal(err)
	}
	f.work(judge)
	for text, want := range map[string]int{"Build failed": 1, "Budget 2027": 1, "Review": 1, "Cancelled lunch": 0} {
		if got := f.messages(text); got != want {
			t.Errorf("%s arrived %d times\n%s", text, got, f.trail())
		}
	}
}

// A door keeps its short wait. What a fixed rule settles never waits, and never
// starts a check for the others. What the owner asked about is always looked at.
func TestPatienceDatabase(t *testing.T) {
	f := newOutageFixture(t)
	if err := f.store.ConfigureTriage(TriageConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	home, github := connector.Account{ID: "homeassistant", User: "home"}, connector.Account{ID: "github_0123456789abcdef", User: "mcp:owner"}
	home.Resources = []connector.Resource{{ID: "binary_sensor.front", State: "on", DeviceClass: "door"}, {ID: "light.desk", State: "on"}}
	for _, a := range []connector.Account{home, github} {
		if err := f.store.withClock(f.ctx, "test", func(tx pgx.Tx) error {
			_, err := updateInventory(f.ctx, tx, connector.Call{Account: a})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	record := func(a connector.Account, item connector.Observation) {
		t.Helper()
		item.Version = item.ID
		if err := f.store.withClock(f.ctx, "test", func(tx pgx.Tx) error {
			_, err := f.store.recordEvent(f.ctx, tx, a, connector.Event{ID: item.ID, Text: item.Text, Items: []connector.Observation{item}}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []struct {
		account connector.Account
		item    connector.Observation
	}{
		{github, connector.Observation{ID: "own", Resource: "notification:1", Text: "acme/site#7 · Fix the menu", Later: true, Settled: true}},
		{github, connector.Observation{ID: "commented", Resource: "notification:2", Text: "acme/site#8 · Fix the footer", Later: true}},
		{github, connector.Observation{ID: "asked", Resource: "notification:3", Text: "acme/site#9 · Please review"}},
		{home, connector.Observation{ID: "door", Resource: "binary_sensor.front", Text: "Front door opened"}},
		{home, connector.Observation{ID: "dishwasher", Resource: "switch.dishwasher", Text: "Dishwasher off"}},
		{home, connector.Observation{ID: "light", Resource: "light.desk", Text: "Desk light on", Sample: &connector.Sample{Kind: "light-on", Changes: 1}}},
	} {
		record(e.account, e.item)
	}
	waits := func(want map[string]string) {
		t.Helper()
		for id, want := range want {
			var got string
			if err := f.store.db.QueryRow(f.ctx, "SELECT CASE WHEN state='silent' THEN reason ELSE coalesce((check_by-received_at)::text,'') END FROM connector_events WHERE remote_id=$1", id).Scan(&got); err != nil || got != want {
				t.Errorf("%s waits %q, want %q: %v", id, got, want, err)
			}
		}
	}
	waits(map[string]string{"own": "triage_noise", "commented": "00:15:00", "asked": "", "door": "00:03:00", "dishwasher": "00:15:00", "light": "triage_noise"})

	// An empty home makes the lamp worth a look, and a rule of the owner the merge.
	f.exec(`UPDATE connector_accounts SET resources=resources||'[{"id":"zone.home","state":"0"}]' WHERE id='homeassistant'`)
	f.exec("INSERT INTO delivery_rules(connector,account,scope,delivery) VALUES('github_0123456789abcdef','mcp:owner','all','brief')")
	record(home, connector.Observation{ID: "burglar", Resource: "light.desk", Text: "Desk light on", Sample: &connector.Sample{Kind: "light-on", Changes: 1}})
	record(github, connector.Observation{ID: "ruled", Resource: "notification:4", Text: "acme/site#10 · Fix the logo", Later: true, Settled: true})
	waits(map[string]string{"burglar": "00:15:00", "ruled": "00:15:00"})
}

// A connector says what kind of change it is. Similar ones differ in who waits.
func TestWhoWaits(t *testing.T) {
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string {
		return now.Add(d).Format(time.RFC3339) + " – " + now.Add(d+time.Hour).Format(time.RFC3339) + " busy · Review"
	}
	var github pollCursor
	rows, _, ok := github.readPage("github", `[{"id":"1","updated_at":"a","reason":"review_requested","subject":{"title":"Please review"}},{"id":"2","updated_at":"a","reason":"ci_activity","subject":{"title":"Build failed"}},{"id":"3","updated_at":"a","reason":"new_reason","subject":{"title":"Unknown"}}]`, 1)
	if !ok || len(rows) != 3 {
		t.Fatal("notifications")
	}
	for _, tc := range []struct {
		service string
		row     connector.Resource
		want    bool
	}{
		{"github", rows[0], false},
		{"github", rows[1], true},
		{"github", rows[2], false},
		{"calendar", connector.Resource{ID: "calendar:1", State: at(20 * time.Minute)}, false},
		{"calendar", connector.Resource{ID: "calendar:1", State: at(40 * time.Hour)}, true},
		{"calendar", connector.Resource{ID: "calendar:1", State: "unreadable"}, false},
		{"weather", connector.Resource{ID: "weather:warning:storm"}, false},
		{"weather", connector.Resource{ID: "weather:forecast:2026-12-29"}, true},
		{"sbb", connector.Resource{ID: "sbb:journey:1"}, false},
		{"something new", connector.Resource{ID: "x"}, false},
	} {
		c := pollClaim{cursor: github}
		c.source.Service = tc.service
		if got := c.canWait(tc.row, now, time.UTC); got != tc.want {
			t.Errorf("%s %s: can wait %v", tc.service, tc.row.ID, got)
		}
	}
}
