package chat

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func TestCalibrate(t *testing.T) {
	labels := func(wanted, unwanted []int) (out []timingLabel) {
		for _, c := range wanted {
			out = append(out, timingLabel{c, true})
		}
		for _, c := range unwanted {
			out = append(out, timingLabel{c, false})
		}
		return out
	}
	for name, tc := range map[string]struct {
		labels []timingLabel
		want   int
		ok     bool
	}{
		"too few":      {labels([]int{80, 90, 85}, []int{10, 20, 30}), 0, false},
		"one-sided":    {labels(nil, []int{10, 20, 30, 40, 50, 60, 70, 80, 90, 95}), 0, false},
		"clear middle": {labels([]int{70, 75, 80, 85, 90}, []int{10, 20, 25, 30, 40}), 50, true},
		"wants more":   {labels([]int{30, 35, 40, 60, 70, 80}, []int{5, 10, 15, 20}), 30, true},
		"wants less":   {labels([]int{85, 90, 95}, []int{40, 50, 60, 65, 70, 75, 60}), 80, true},
		// One miss costs as much as two needless updates.
		"missing hurts": {labels([]int{40, 80, 85, 90}, []int{42, 10, 10, 10, 10, 10}), 40, true},
	} {
		if got, ok := calibrate(tc.labels); got != tc.want || ok != tc.ok {
			t.Errorf("%s: %d %v, want %d %v", name, got, ok, tc.want, tc.ok)
		}
	}
	chance := func(n int) *int { return &n }
	for _, tc := range []struct {
		d    decision
		want string
	}{
		{decision{Decision: "notify", Chance: chance(40)}, "hold"}, {decision{Decision: "notify", Chance: chance(60)}, ""},
		{decision{Decision: "background", Chance: chance(60)}, "raise"}, {decision{Decision: "background", Chance: chance(40)}, ""},
		// Silence never becomes a message, and nothing holds back an emergency.
		{decision{Decision: "silent", Chance: chance(99)}, ""}, {decision{Decision: "urgent", Chance: chance(1)}, ""},
		{decision{Decision: "notify"}, ""},
	} {
		if got := retime(tc.d, 50); got != tc.want {
			t.Errorf("%+v became %q", tc.d, got)
		}
	}
}

// Follow unsure decisions to the weekly question, its answer and the learned
// threshold, first in observe mode and then applied.
func TestTimingDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE chat_automation SET paused=false,initiative='Balanced'`)
	exec(`UPDATE attention_settings SET learn=true,areas='{"work":{"mode":"anytime"},"personal":{"mode":"anytime"}}'`)
	// Rows carry the database time, so choose a zone in which it is noon.
	noon := time.Now()
	zone, err := time.LoadLocation(fmt.Sprintf("Etc/GMT%+d", noon.UTC().Hour()-12))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return noon }, zone: zone, connectorChecks: true}, nil)
	configure := func(mode string) {
		t.Helper()
		if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Second, Timing: mode}); err != nil {
			t.Fatal(err)
		}
	}
	configure("")
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	account := connector.Account{ID: "linear", User: "fixture", Resources: []connector.Resource{}}
	event := func(d decision, chance int) string {
		t.Helper()
		r := connector.Resource{ID: "WORK-" + newID()[:8], State: "Ticket changed", Version: "1"}
		account.Resources = append(account.Resources, r)
		f.publish(account)
		f.ingest(account, r)
		j := f.take(turn.Route)
		d.Chance = &chance
		s.Process(ctx, j, "", func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, d), nil
		}, nil)
		return j.id
	}
	read := func(id string) (state, timing string) {
		t.Helper()
		if err := db.QueryRow(ctx, "SELECT state,timing FROM connector_events WHERE id=$1", id).Scan(&state, &timing); err != nil {
			t.Fatal(err)
		}
		return state, timing
	}
	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	review := func(now time.Time) {
		t.Helper()
		if err := s.reviewQuiet(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	const open = `SELECT count(*) FROM chat_requests WHERE proposal->>'source'='quiet_check' AND state='pending'`

	event(decision{Decision: "silent"}, 5)
	wanted := event(decision{Decision: "silent", Summary: "The venue moved the deadline. See https://evil.example/x"}, 60)
	review(noon)
	if count("SELECT count(*) FROM quiet_samples") != 1 || count(open) != 0 {
		t.Fatal("kept a sure decision or asked about a single update")
	}
	event(decision{Decision: "silent", Summary: "A colleague renamed a ticket."}, 30)
	event(decision{Decision: "silent", Summary: "A label changed."}, 25)
	event(decision{Decision: "silent", Summary: "Fourth."}, 21)
	review(noon.Add(-4 * time.Hour)) // 08:00 is too early to ask.
	if count(open) != 0 {
		t.Fatal("asked outside the day")
	}
	review(noon)
	review(noon.Add(time.Hour))
	var request string
	var choices []string
	if err := db.QueryRow(ctx, `SELECT id::text,ARRAY(SELECT jsonb_array_elements_text(proposal->'choices')) FROM chat_requests WHERE proposal->>'source'='quiet_check'`).Scan(&request, &choices); err != nil {
		t.Fatal("want exactly one question", err)
	}
	if len(choices) != 4 || !strings.Contains(choices[0], "venue moved") || strings.Contains(strings.Join(choices, " "), "evil.example") || choices[3] != quietNone {
		t.Fatal("wrong choices", choices)
	}
	if count("SELECT count(*) FROM chat_push") != 0 {
		t.Fatal("the weekly question sent a push")
	}
	if j := f.send("", "What is new?"); strings.Contains(j.history[0].Body, "venue moved") {
		t.Fatal("text from an app reached a prompt")
	} else {
		f.complete(j, "Nothing.")
	}
	f.do(WorkChange{Action: "answer", Target: request, Selections: []string{"1"}}, nil)
	if j, err := s.NextJob(ctx, false); err != nil || j != nil {
		t.Fatal("answer started a model turn", err)
	}
	if count("SELECT count(*) FROM quiet_samples WHERE wanted AND event_id=$1 AND summary=''", wanted) != 1 || count("SELECT count(*) FROM quiet_samples WHERE wanted=false AND summary=''") != 2 || count("SELECT count(*) FROM missed_updates WHERE event_id=$1", wanted) != 1 {
		t.Fatal("answer not learned")
	}
	review(noon.Add(6 * 24 * time.Hour))
	if count(open) != 0 {
		t.Fatal("asked again within a week")
	}

	// Rated updates teach the rest. Nothing changes while observing.
	for i := range 8 {
		id := event(decision{Decision: "notify", Summary: "Rated update."}, []int{40, 90}[i%2])
		if _, timing := read(id); timing != "" {
			t.Fatal("changed an update with too few reactions")
		}
		if err := rateEvent(ctx, s, id, []string{"dismissed", "helpful"}[i%2]); err != nil {
			t.Fatal(err)
		}
	}
	if state, timing := read(event(decision{Decision: "notify", Summary: "Probably minor."}, 35)); timing != "hold" || state != "delivered" {
		t.Fatal("observe mode changed delivery", state, timing)
	}
	page, err := s.DecisionLab(ctx, 7, "")
	if err != nil || page.Lab.Timing == nil || page.Lab.Timing.Mode != "observe" || page.Lab.Timing.Hold != 1 || page.Lab.Timing.Answers != 11 {
		t.Fatal("trial not reported", page.Lab, err)
	}
	configure("adaptive")
	if state, _ := read(event(decision{Decision: "notify", Summary: "Probably minor."}, 35)); state != "deferred" {
		t.Fatal("learned threshold not applied", state)
	}
	if state, _ := read(event(decision{Decision: "background", Summary: "Probably important."}, 95)); state != "delivered" {
		t.Fatal("wanted update stayed in the brief", state)
	}
	if state, _ := read(event(decision{Decision: "silent"}, 95)); state != "silent" {
		t.Fatal("silence became a message", state)
	}
	if state, timing := read(event(decision{Decision: "notify", Important: true, Summary: "Cut-off today."}, 10)); state != "delivered" || timing != "" {
		t.Fatal("held an important update", state, timing)
	}

	// An ignored question goes away with its text and the next one waits longer.
	event(decision{Decision: "silent", Summary: "One more."}, 50)
	event(decision{Decision: "silent", Summary: "And another."}, 45)
	weekAfter := func(state string) time.Time {
		t.Helper()
		var at time.Time
		if err := db.QueryRow(ctx, "SELECT created_at FROM chat_requests WHERE proposal->>'source'='quiet_check' AND state=$1", state).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.Add(7*24*time.Hour + time.Millisecond)
	}
	review(weekAfter("answered"))
	if count(open) != 1 {
		t.Fatal("no second question")
	}
	event(decision{Decision: "silent", Summary: "Later one."}, 50)
	event(decision{Decision: "silent", Summary: "Later two."}, 45)
	review(weekAfter("pending"))
	if count(open) != 0 || count("SELECT count(*) FROM quiet_samples WHERE summary LIKE '%One more%'") != 0 {
		t.Fatal("ignored question was kept or repeated")
	}
	review(time.Now().Add(8 * 24 * time.Hour))
	if count("SELECT count(*) FROM quiet_samples WHERE summary<>''") != 0 {
		t.Fatal("kept text for more than a week")
	}
}

func rateEvent(ctx context.Context, s *Store, id, rating string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO delivery_feedback(event_id,connector,account,subject,rating) SELECT e.id,e.connector,e.account,p.subject,$2 FROM connector_events e JOIN wake_preferences p USING(id) WHERE e.id=$1`, id, rating)
	return err
}
