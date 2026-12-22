package chat

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The model judges the next interruption by what the owner already received.
// It must not learn what a private conversation produced, and recovery must
// rebuild the same view even after more updates went out.
func TestUpdatesTodayDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	policy := SchedulePolicy{zone: zone, scheduledAI: true, connectorChecks: true}
	now := time.Date(2031, 5, 6, 15, 0, 0, 0, zone)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	message := func(body string) string {
		id := newID()
		exec("INSERT INTO messages(id,topic_id,author,body) VALUES($1,(SELECT id FROM topics WHERE is_chat),'assistant',$2)", id, body)
		return id
	}
	app := func(at time.Time, id string) {
		exec(`INSERT INTO connector_events(id,connector,account,remote_id,body,state,finished_at,notice_at,message_id) VALUES($1,'linear','fixture',$2,'','delivered',$3,$3,$4)`, newID(), newID(), at, id)
	}
	view := func(at time.Time) *sentUpdates {
		t.Helper()
		var out *sentUpdates
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			out, err = policy.updatesToday(ctx, tx, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	exec("INSERT INTO connector_accounts(id,account,operations,read_at) VALUES('linear','fixture','{}',now())")
	app(now.Add(-16*time.Hour), message("Yesterday's update"))
	if got := view(now); got != nil {
		t.Fatal("counted another day", got)
	}
	shared := message("Two tickets\nneed your answer today.")
	app(now.Add(-5*time.Hour), shared)
	app(now.Add(-5*time.Hour), shared)
	exec("INSERT INTO connection_notices(incident,source,message_id,created_at) VALUES($1,'github',$2,$3)", newID(), message("Private connection text"), now.Add(-time.Hour))
	exec("INSERT INTO connection_notices(incident,source,created_at) VALUES($1,'github',$2)", newID(), now.Add(-time.Minute))
	want := []sentUpdate{{At: "10:00", Kind: "app", Text: "Two tickets need your answer today."}, {At: "14:00", Kind: "connection"}}
	if got := view(now); got == nil || got.Count != 2 || !slices.Equal(got.Recent, want) {
		t.Fatal("wrong view", got)
	}
	for i := range 10 {
		app(now.Add(time.Duration(i+1)*time.Minute), message("Later update"))
	}
	if got := view(now); got.Count != 2 {
		t.Fatal("recovery saw a later update", got)
	}
	if got := view(now.Add(time.Hour)); got.Count != 12 || len(got.Recent) != 8 {
		t.Fatal("unbounded prompt", got)
	}
}
