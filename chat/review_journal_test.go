package chat

import (
	"testing"
	"time"
)

// No provider is present. A restart with an expired ticket may settle the
// exact step once, but never re-open it or return its raw arguments.
func TestExpiredWorkflowDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", true, true)
	s := NewStore(db, cfg, nil)
	f := workspaceFixture{t, ctx, s, main}
	for _, tc := range []struct {
		state, want string
		held        bool
	}{
		{"pending", "expired", false}, {"running", "unconfirmed", false}, {"completed", "completed", false}, {"denied", "denied", false}, {"", "unconfirmed", false}, {"pending", "active", true},
	} {
		topic, wid, review := newID(), newID(), newID()
		f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Workshop " + wid[:6]}, nil)
		j := f.send(topic, "Draft agenda")
		f.complete(j, "Review once")
		if _, e := db.Exec(ctx, `INSERT INTO workflows(id,topic,steps,current_step,held) VALUES($1,$2,'[{},{}]',1,$3)`, wid, topic, tc.held); e != nil {
			t.Fatal(e)
		}
		if _, e := db.Exec(ctx, `INSERT INTO workflow_turns(workflow,origin,review,step) VALUES($1,$2,$3,1)`, wid, j.id, review); e != nil {
			t.Fatal(e)
		}
		if tc.state != "" {
			if _, e := db.Exec(ctx, `INSERT INTO gateway_receipts(id,state,payload,expires) VALUES($1,$2,'example private arguments',now()-interval '1 hour')`, review, tc.state); e != nil {
				t.Fatal(e)
			}
		}
		before := len(f.history(topic))
		for range 2 {
			restarted := NewStore(db, cfg, nil)
			if rows, e := restarted.LoadReviews(ctx); e != nil || len(rows) > 0 {
				t.Fatal("expired data was restored", e)
			}
		}
		var state string
		if e := db.QueryRow(ctx, "SELECT state FROM workflows WHERE id=$1", wid).Scan(&state); e != nil || state != tc.want {
			t.Fatal(tc.state, state, e)
		}
		expected := 1
		if tc.held {
			expected = 0
		}
		if n := len(f.history(topic)) - before; n != expected {
			t.Fatal("missing or repeated return", tc.state, n)
		}
	}
	// A dump restored into another database brings back what was sent since.
	sent := ReviewRecord{ID: newID(), State: "pending", Payload: []byte("draft"), Expires: time.Now().Add(time.Hour)}
	if _, e := db.Exec(ctx, "INSERT INTO gateway_receipts(id,state,payload,expires,place) VALUES($1,'pending','draft',$2,'another/database')", sent.ID, sent.Expires); e != nil {
		t.Fatal(e)
	}
	sent.State = "running"
	if e := s.RecordReviews(ctx, "pending", []ReviewRecord{sent}); e != ErrWorkChanged {
		t.Fatal("approved a request from a backup", e)
	}
	if rows, e := s.LoadReviews(ctx); e != nil || len(rows) != 0 {
		t.Fatal("offered a request from a backup", rows, e)
	}
	// The gateway was away at the deadline. The owner can still ask again, for
	// a day and not longer, and nobody can approve the old request.
	late, old := ReviewRecord{ID: newID(), State: "pending", Payload: []byte("draft"), Expires: time.Now().Add(-time.Hour)}, newID()
	if _, e := db.Exec(ctx, "INSERT INTO gateway_receipts(id,state,payload,expires) VALUES($1,'pending','draft',$2),($3,'pending','draft',$4)", late.ID, late.Expires, old, time.Now().Add(-25*time.Hour)); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		rows, e := s.LoadReviews(ctx)
		if e != nil || len(rows) != 1 || rows[0].ID != late.ID || rows[0].State != "expired" || string(rows[0].Payload) != "draft" || time.Until(rows[0].Expires) > 23*time.Hour {
			t.Fatal("wrong requests to ask again", rows, e)
		}
	}
	late.State = "running"
	if e := s.RecordReviews(ctx, "pending", []ReviewRecord{late}); e != ErrWorkChanged {
		t.Fatal("approved after the deadline", e)
	}
	if e := s.RecordReviews(ctx, "expired", []ReviewRecord{{ID: late.ID, State: "replaced", Payload: []byte("{}"), Expires: late.Expires}}); e != nil {
		t.Fatal(e)
	}
	// Keep a live sibling and an unrelated approval through two restarts.
	// A pre-migration receipt cannot prove its group was complete.
	legacy := newID()
	if _, e := db.Exec(ctx, "INSERT INTO gateway_receipts(id,state,payload,expires) VALUES($1,'pending','fresh',$2)", legacy, time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	origin, stale, live, other := newID(), newID(), newID(), newID()
	if _, err := db.Exec(ctx, `INSERT INTO gateway_receipts(id,state,payload,expires,origin) VALUES
 ($1,'denied','expired',now()-interval '1 minute',$2),
 ($3,'completed','active',now()+interval '1 minute',$2),
 ($4,'completed','independent',now()+interval '1 minute',$5)`, stale, origin, live, other, newID()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, err := s.LoadReviews(ctx)
		if err != nil || len(rows) != 3 {
			t.Fatal("unexpected group after cleanup", err)
		}
		for _, r := range rows {
			if r.Incomplete != (r.ID == live || r.ID == legacy) || r.ID == stale {
				t.Fatal("lost or misapplied group expiry")
			}
		}
	}
	var size int
	if err := db.QueryRow(ctx, "SELECT octet_length(payload) FROM gateway_receipts WHERE id=$1", stale).Scan(&size); err != nil || size != 0 {
		t.Fatal("expired payload survived", err)
	}
}
