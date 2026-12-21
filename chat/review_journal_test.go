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
	cfg, _ := NewSchedulePolicy("UTC", "00:00-00:00", 8, -1)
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
	if _, e := db.Exec(ctx, "INSERT INTO gateway_receipts VALUES($1,'pending','fresh',$2)", newID(), time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	if rows, e := s.LoadReviews(ctx); e != nil || len(rows) != 1 {
		t.Fatal("current review lost", e)
	}
}
