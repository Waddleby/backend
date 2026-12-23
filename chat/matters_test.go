package chat

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func TestSourceBoundaries(t *testing.T) {
	if issueRef("PAY-218 vs PAY-219") != "" || issueRef("https://linear.app/acme/issue/PAY-218 https://linear.app/other/issue/PAY-218") != "" || issueRef("https://linear.app/acme/issue/PAY-218/title") != "acme/PAY-218" {
		t.Fatal("ambiguous or missing project")
	}
	if authorRef("slack", "Slack C8 · direct message from U29 at 123.4 · from U50 at 123.9 · hello", "") != "U29" || authorRef("github", "Slack C8 · direct message from U29 at 123.4 · hello", "") != "" || authorRef("discord", "Discord message · message 123 · from 456\nreport", "") != "456" {
		t.Fatal("wrong author")
	}
}
func TestMattersDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Proactive';UPDATE attention_settings SET learn=true"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	if err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute}); err != nil {
		t.Fatal(err)
	}
	f := investigationFixture{workspaceFixture{t, ctx, s, main}}
	run := func(phase, summary string) {
		j := f.take(turn.Route)
		s.Process(ctx, j, "fast", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			return answerFor(t, j.id, decision{Decision: "background", Phase: phase, Summary: summary}), nil
		}, nil)
	}
	const key = "https://linear.app/team/issue/PAY-218"
	send := func(source, ref, phase, summary string) {
		r := connector.Resource{ID: "issue:1", Version: newID(), State: ref + " · " + summary}
		a := connector.Account{ID: source, User: "team", Resources: []connector.Resource{r}}
		f.publish(a)
		f.ingest(a, r)
		run(phase, summary)
	}
	send("linear", key, "merged", "Fix merged")
	send("github", key, "merged", "Fix merged")
	w := f.snapshot()
	if len(w.Nodes) != 2 || len(w.Reports) != 2 || !w.Reports[0].Duplicate || w.Nodes[0].Cluster != w.Nodes[1].Cluster {
		t.Fatalf("grouping %+v %+v", w.Nodes, w.Reports)
	}
	send("linear", key, "deployed", "Rollout reported")
	send("github", "PAY-218", "verified", "Checkout tested")
	w = f.snapshot()
	if len(w.Nodes) != 3 || len(w.Reports) != 4 || w.Reports[0].Duplicate || w.Reports[1].Duplicate {
		t.Fatal("missing state change")
	}
	var bare, full MatterNode
	for _, n := range w.Nodes {
		if n.Ref == "PAY-218" {
			bare = n
		} else {
			full = n
		}
	}
	if bare.Cluster == full.Cluster {
		t.Fatal("tenant inference")
	}
	link := WorkChange{Action: "matter_node", Status: "link", Target: bare.ID, Rev: bare.Rev, Answer: full.ID}
	w = f.do(link, nil)
	f.do(link, ErrWorkChanged)
	for _, n := range w.Nodes {
		if n.Cluster != full.Cluster {
			t.Fatal("link failed")
		}
	}
	w = f.do(WorkChange{Action: "matter_node", Status: "separate", Target: bare.ID, Rev: bare.Rev + 1}, nil)
	for _, n := range w.Nodes {
		if n.ID == bare.ID && n.Cluster == full.Cluster {
			t.Fatal("undo failed")
		}
	}
	if len(w.Reports) != 4 {
		t.Fatal("lost evidence")
	}
	slack := connector.Account{ID: "slack_1234567890abcdef", User: "mcp:team", Label: "Studio"}
	for i, who := range []string{"U29", "U30"} {
		if err := s.Webhook(ctx, slack, newID(), "direct message from "+who+" at 123.4 · "+key+" checkout still fails", "C87", connector.Origin{}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := s.screen(ctx, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		run("reopened", "Customer still blocked")
		if i == 0 && len(f.snapshot().Reports) != 5 {
			t.Fatal("missing streamed report")
		}
	}
	page, err := s.Today(ctx)
	if err != nil || page.Today == nil || len(page.Today.Suggestions) == 0 || page.Today.Suggestions[0].Kind != "overlap" {
		t.Fatal("missing parallel work", err, page.Today)
	}
	var people []MatterNode
	for _, n := range f.snapshot().Nodes {
		if n.Kind == "person" {
			people = append(people, n)
		}
	}
	if len(people) != 2 || people[0].Cluster == people[1].Cluster {
		t.Fatal("wrong person boundary", people)
	}
	if err := s.ReplacePeople(ctx, []PersonAlias{
		{Connector: slack.ID, Principal: slack.User, Reference: "u29", Person: "same", Label: "Pat", Organization: "Studio"},
		{Connector: slack.ID, Principal: slack.User, Reference: "u30", Person: "same", Label: "Pat", Organization: "Studio"},
	}); err != nil {
		t.Fatal(err)
	}
	profiles := f.snapshot().People
	if len(profiles) != 1 || len(profiles[0].Identities) != 2 || len(profiles[0].Activity) == 0 {
		t.Fatal("profile did not consolidate confirmed sources", profiles)
	}
	// A visible project source must also clear the Main Chat history cutoff.
	topic := newID()
	f.do(WorkChange{CommandID: topic, Action: "create_topic", Title: "Handoff"}, nil)
	pledge := f.send(topic, "Confirm the handoff")
	f.complete(pledge, "Okay.")
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollback(ctx, tx)
	if _, err = tx.Exec(ctx, `INSERT INTO chat_commitments(topic_id,origin,title,due_at,source,account,cue)
 VALUES($1,$2,'Confirm the handoff',now(),$3,$4,'u29')`, topic, pledge.id, slack.ID, slack.User); err != nil {
		t.Fatal(err)
	}
	activity := func() []PersonFact {
		var rows []PersonProfile
		if e := tx.QueryRow(ctx, personLookup, "Pat", true).Scan(&rows); e != nil || len(rows) != 1 {
			t.Fatal("expected one scoped profile", e)
		}
		return rows[0].Activity
	}
	if !slices.ContainsFunc(activity(), func(x PersonFact) bool { return strings.Contains(x.Detail, "Confirm the handoff") }) {
		t.Fatal("missing current project commitment")
	}
	if _, err = tx.Exec(ctx, "UPDATE chat_memory SET context_floor=(SELECT head FROM sync_clock) WHERE chat_id=$1", main); err != nil {
		t.Fatal(err)
	}
	if related := activity(); len(related) != 0 {
		t.Fatal("withdrawn contact activity", related)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	note := WorkChange{Action: "contact_note", Target: profiles[0].ID, Rev: 1, Answer: "Prefers morning calls."}
	f.do(note, nil)
	f.do(note, ErrWorkChanged)
	ask := f.send("", "Catch me up with Pat")
	if strings.Contains(ask.history[0].Body, note.Answer) {
		t.Fatal("private note was sent before the lookup")
	}
	f.perform(ask, turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		page, e := r.Lookup(turn.SnapshotQuery{Source: "context/people", Query: "Pat"})
		if e != nil || len(page.Hits) != 1 || !strings.Contains(page.Hits[0].Excerpt, note.Answer) || strings.Contains(page.Hits[0].Excerpt, "u29") {
			t.Fatal("scoped profile lookup", page, e)
		}
		if _, e := r.Lookup(turn.SnapshotQuery{Source: "context/people", Query: "Jo"}); e != ErrWorkInvalid {
			t.Fatal("unrequested lookup", e)
		}
		return turn.Answer{Final: "Check in with Pat"}
	})
	if f.snapshot().People[0].Note != note.Answer {
		t.Fatal("profile note")
	}
	var combined []MatterNode
	for _, n := range f.snapshot().Nodes {
		if n.Kind == "person" {
			combined = append(combined, n)
		}
	}
	if len(combined) != 2 || combined[0].Label != "Pat" || combined[0].Cluster != combined[1].Cluster || !combined[0].Linked {
		t.Fatal("missing projection", combined)
	}
	if err := s.ReplacePeople(ctx, []PersonAlias{
		{Connector: slack.ID, Principal: slack.User, Reference: "u29", Person: "same", Label: "Pat Thi", Organization: "Studio"},
		{Connector: slack.ID, Principal: slack.User, Reference: "u30", Person: "other", Label: "Pat Hall", Organization: "North"},
	}); err != nil {
		t.Fatal(err)
	}
	f.perform(f.send("", "Catch me up with Pat Thi"), turn.Pip, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if v, e := r.Lookup(turn.SnapshotQuery{Source: "context/people", Query: "Pat"}); e != nil || len(v.Hits) != 0 {
			t.Fatal("ambiguous lookup", v, e)
		}
		if v, e := r.Lookup(turn.SnapshotQuery{Source: "context/people", Query: "Pat Thi"}); e != nil || len(v.Hits) != 1 || !strings.Contains(v.Hits[0].Excerpt, note.Answer) {
			t.Fatal("full name resolution", v, e)
		}
		if e := s.ReplacePeople(ctx, []PersonAlias{}); e != nil {
			t.Fatal(e)
		}
		return turn.Answer{Final: "Obsolete answer"}
	})
	retry, e := s.claim(ctx)
	if e != nil || retry == nil || !retry.interactive {
		t.Fatal("unlinked profile still informed the answer", e)
	}
	f.complete(retry, "No linked contact")
	if err := s.ReplacePeople(ctx, []PersonAlias{}); err != nil {
		t.Fatal(err)
	}
	if len(f.snapshot().People) > 0 {
		t.Fatal("unlinked person still visible")
	}
	for i, n := range people {
		f.do(WorkChange{Action: "matter_node", Target: n.ID, Rev: n.Rev, Status: "label", Title: "Alex"}, nil)
		people[i].Rev++
	}
	w = f.do(WorkChange{Action: "matter_node", Target: people[0].ID, Rev: people[0].Rev, Status: "link", Answer: people[1].ID}, nil)
	if len(w.Reports) != 6 || !w.Reports[0].Duplicate {
		t.Fatal("wrong report count", w.Reports)
	}
	var snapshot Job
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		snapshot.topic = main
		var err error
		snapshot.matterSnapshot, err = matterContext(ctx, tx, main)
		if err != nil {
			return err
		}
		if !strings.Contains(strings.Join(snapshot.matterSnapshot, " "), "Alex") {
			t.Fatal("missing sourced alias")
		}
		j := Job{topic: main, source: slack.ID, account: slack.User}
		item := wakeItem{ID: w.Reports[0].ID, Text: "Slack C87 · direct message from U29 at 123.4 · Please check again"}
		if err := j.matterHints(ctx, tx, &item, nil); err != nil {
			return err
		}
		if len(item.Links) != 1 || item.Links[0].Title != "Alex" {
			t.Fatal("missing confirmed name", item.Links)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawReports(ctx, slack.ID); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return snapshot.checkReads(ctx, tx) }); err != errNewInput {
		t.Fatal("withdrawn report still usable", err)
	}
	if w = f.snapshot(); len(w.Nodes) != 3 || len(w.Reports) != 4 {
		t.Fatal("withdrawn source survived", w.Nodes)
	}
	a := newID()
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,created_at) VALUES($1,$2,'owner','Prepare my weekly list of unpaid invoices.',now()-interval '7 days')`, a, main); err != nil {
			return err
		}
		seq, err := publish(ctx, tx, a, nil)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO chat_entries(message_id,seq,state) VALUES($1,$2,'completed')", a, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b := f.send("", "List the invoices still outstanding this week.")
	f.complete(b, "Prepared the list.")
	if err := s.queueMemoryReviews(ctx, time.Now().Add(49*time.Hour)); err != nil {
		t.Fatal(err)
	}
	dream := f.private("reflection")
	f.perform(dream, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
		if !strings.Contains(r.History[0].Body, b.id) {
			t.Fatal("missing evidence")
		}
		return turn.Answer{Final: `{"candidates":[{"kind":"opportunity","category":"routines","fact":"List unpaid invoices","sources":["` + a + `","` + b.id + `"],"cadence":"weekly"}]}`}
	})
	f.assertJob(dream.id, "done")
	w = f.snapshot()
	if len(w.Ideas) != 1 || len(w.Ideas[0].Examples) != 2 || !strings.Contains(w.Ideas[0].Examples[0].Request, "weekly") || len(w.Schedules) != 0 {
		t.Fatal("review required", w.Ideas)
	}
	idea := w.Ideas[0]
	accept := WorkChange{Action: "routine_idea", CommandID: newID(), Target: idea.ID, Rev: idea.Rev, Status: "weekly", At: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), Answer: "Prepare an unsent invoice summary"}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=true"); err != nil {
		t.Fatal(err)
	}
	f.do(accept, ErrWorkBusy)
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false"); err != nil {
		t.Fatal(err)
	}
	f.do(accept, nil)
	f.do(accept, nil)
	w = f.snapshot()
	if len(w.Ideas) != 0 || len(w.Schedules) != 1 || w.Schedules[0].Detail != accept.Answer {
		t.Fatal("failed acceptance")
	}
	accept.CommandID = newID()
	f.do(accept, ErrWorkChanged)
	job := w.Schedules[0]
	f.do(WorkChange{Action: "cancel_schedule", Target: job.ID, Rev: job.Rev}, nil)
	if len(f.snapshot().Schedules) != 0 {
		t.Fatal("routine survived cancellation")
	}
	// A different suggestion can be dismissed. Reusing its evidence cannot
	// resurrect it or enable a schedule from another device's stale view.
	var pending string
	if err := db.QueryRow(ctx, `INSERT INTO routine_ideas(topic_id,detail,cadence,sources) VALUES($1,'Prepare another draft','daily',$2) RETURNING id::text`, main, []string{a, b.id}).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	f.do(WorkChange{Action: "routine_idea", Status: "dismiss", Target: pending, Rev: 1}, nil)
	accept.Target = pending
	f.do(accept, ErrWorkChanged)
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return offerRoutine(ctx, tx, "Prepare another draft", "daily", []string{a, b.id})
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.snapshot(); len(got.Ideas) != 0 || len(got.Schedules) != 0 {
		t.Fatal("dismissal ignored")
	}
}
