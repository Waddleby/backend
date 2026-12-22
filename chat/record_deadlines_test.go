package chat

import (
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestRecordDeadlineWindows(t *testing.T) {
	policy, err := NewSchedulePolicy("Europe/Zurich", "21:00-07:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	initial := time.Date(2027, 1, 1, 0, 0, 0, 0, policy.zone)
	for _, tc := range []struct{ lead, stamp, want string }{
		{"", "2027-03-29", "2027-03-28 09:00"},
		{"24h", "2027-05-04T02:00", "2027-05-02 20:45"},
		{"168h", "2027-05-04", "2027-04-27 09:00"},
		{"2h", "2027-05-04T12:00:00+09:00", "2027-05-03 20:45"},
		{"", "2027-05-04T12:00", "2027-05-03 12:00"},
	} {
		d := agenttools.Deadline{Kind: "permit filing", Lead: tc.lead, When: tc.stamp}
		due, until := deadlineWindow(d, initial, policy)
		if !due.Before(until) || policy.quiet(due) || due.Format("2006-01-02 15:04") != tc.want {
			t.Fatal(tc, due, until)
		}
		d.Lead = "off"
		if due, limit := deadlineWindow(d, initial, policy); !due.IsZero() || !limit.Equal(until) {
			t.Fatal("an opt-out must retain only the cutoff")
		}
		d.Lead = tc.lead
		if due, _ := deadlineWindow(d, until.Add(time.Minute), policy); !due.IsZero() {
			t.Fatal("past deadline scheduled")
		}
	}
}

func (f workspaceFixture) detail(id string) RecordView {
	f.t.Helper()
	p, err := f.store.Records(f.ctx, RecordQuery{View: "detail", ID: id})
	if err != nil || len(p.Records.Items) != 1 {
		f.t.Fatal("read record", err)
	}
	return p.Records.Items[0]
}

func (f workspaceFixture) checkRecordDeadlines(topic string) {
	ctx, s, t := f.ctx, f.store, f.t
	date := time.Now().UTC().AddDate(0, 1, 0).Format(time.DateOnly)
	d := agenttools.Deadline{Kind: "cancellation", When: date}
	u := agenttools.Deadline{Kind: "payment", When: date}
	r := agenttools.Record{Title: "Resort", Kind: "Retreat", Reference: "LK-553", State: "confirmed", Total: "210", Currency: "CHF",
		Quotes: []string{"Resort LK-553", "Total CHF 210", "Pay by " + date, "Cancellation until " + date}, Deadlines: []agenttools.Deadline{u, d}}
	first := f.report(topic, r)
	rec := f.detail(first.ID)
	if len(rec.Alerts) != 2 || rec.Alerts[0].Kind != "cancellation" || rec.Alerts[1].Kind != "payment" || rec.Alerts[0].Due == nil {
		t.Fatal("missing reminder", rec)
	}
	for _, a := range rec.Alerts {
		f.do(WorkChange{Action: "update_schedule", Target: a.ID, Rev: 1, Title: "Different"}, ErrWorkBusy)
	}
	f.do(WorkChange{Action: "watch_record", Target: first.ID, Rev: rec.Rev, Title: "Personal contact owner@example.org"}, ErrWorkInvalid)
	const public = "Total price for one refundable double room at the lake resort in CHF"
	f.do(WorkChange{Action: "watch_record", Target: first.ID, Rev: rec.Rev, Title: public}, nil)
	now := f.detail(first.ID)
	if len(now.Alerts) != 3 || now.Alerts[0].Kind != "alternative" || now.Alerts[0].Status != "active" {
		t.Fatal(now)
	}
	var prompt string
	if err := s.db.QueryRow(ctx, "SELECT detail FROM chat_schedules WHERE id=$1 AND kind='monitor'", now.Alerts[0].ID).Scan(&prompt); err != nil || prompt != public {
		t.Fatal("leaked document", err)
	}
	// A reminder held during quiet hours must disappear if evidence changes.
	pay := rec.Alerts[1].ID
	if _, err := s.db.Exec(ctx, "UPDATE chat_schedules SET due_at=now()-interval '50 years' WHERE id=$1", pay); err != nil {
		t.Fatal(err)
	}
	prev := s.schedule
	h := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = h*60, (h*60+120)%1440
	if _, err := s.dispatch(ctx, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	s.schedule = prev
	if f.detail(first.ID).Alerts[2].Status != "deferred" {
		t.Fatal("quiet reminder was not held", f.detail(first.ID).Alerts)
	}
	r = agenttools.Record{Title: "Resort", Kind: "Receipt", State: "paid", Reference: "LK-553", Currency: "CHF", Paid: "210", Quotes: []string{"Resort LK-553 paid CHF 210"}}
	second := f.report(topic, r)
	current := f.detail(second.ID)
	if len(current.Alerts) != 2 || current.Alerts[1].ID != rec.Alerts[0].ID || current.Alerts[0].ID != now.Alerts[0].ID {
		t.Fatal("replayed cutoff or lost comparison", current.Alerts)
	}
	var deferred bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_schedule_runs r LEFT JOIN brief_items b ON b.source_id=r.id
 WHERE r.schedule_id=$1 AND (b.source_id IS NOT NULL OR r.outcome='deferred'))`, pay).Scan(&deferred); err != nil || deferred {
		t.Fatal("obsolete reminder survived", err)
	}
	cancelled := f.report(topic, agenttools.Record{Title: "Resort", Kind: "Notice", Reference: "LK-553", State: "cancelled", Quotes: []string{"Resort LK-553 cancelled"}})
	if cancelled.Status != "current" || len(f.detail(cancelled.ID).Alerts) != 0 {
		t.Fatal(cancelled)
	}
	for _, a := range f.detail(second.ID).Alerts {
		if a.Status != "cancelled" {
			t.Fatal("active alert after cancellation", a)
		}
	}
	if !f.detail(cancelled.ID).CanUndo {
		t.Fatal("undo unavailable")
	}
	f.do(WorkChange{Action: "undo_record", Target: cancelled.ID, Rev: cancelled.Rev}, nil)
	f.do(WorkChange{Action: "undo_record", Target: cancelled.ID, Rev: cancelled.Rev}, ErrWorkChanged)
	restored := f.detail(second.ID)
	if restored.Status != "current" || len(restored.Alerts) != 2 || restored.Alerts[0].Status != "active" || restored.Alerts[1].Status != "scheduled" {
		t.Fatal("deadlines not restored", restored)
	}
	// Keep a new type of dated obligation, even when the owner declines a nudge.
	permit := agenttools.Record{Title: "Shed permit", Reference: "P-571", Kind: "Municipal licence", Milestone: "Inspection", State: "confirmed", Quotes: []string{"Shed permit P-571. Inspection paperwork due " + date}, Deadlines: []agenttools.Deadline{{Kind: "Inspection paperwork", When: date, Lead: "72h"}}}
	issued := f.report(topic, permit)
	if alerts := f.detail(issued.ID).Alerts; len(alerts) != 1 || alerts[0].Kind != "Inspection paperwork" {
		t.Fatal("uncatalogued deadline not scheduled", alerts)
	}
	permit.Deadlines[0].Lead = "off"
	silenced := f.report(topic, permit)
	if len(silenced.Resolved.Deadlines) != 1 || len(f.detail(silenced.ID).Alerts) != 0 || f.detail(issued.ID).Alerts[0].Status != "cancelled" {
		t.Fatal("turning off reminder lost the deadline or kept the alert")
	}
	// Leave the monitor stopped after the test so future scenarios have
	// the same scheduler baseline.
	f.report(topic, agenttools.Record{Title: "Resort", Kind: "Notice", Reference: "LK-553", State: "cancelled", Quotes: []string{"Resort LK-553 cancelled again"}})

}
