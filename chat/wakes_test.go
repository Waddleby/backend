package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/turn"
)

func TestPartialClassification(t *testing.T) {
	items := []wakeItem{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	got := classify(items, `{"decisions":[{"id":"b","decision":"urgent"},{"id":"x","decision":"notify"},{"id":"c","decision":"silent","other":true},{"id":"b","decision":"silent"},{"id":"a","decision":"notify","summary":"Done"}]}`)
	if len(got) != 1 || got["a"].Decision != "notify" {
		t.Fatal(got)
	}
	if x := classify(items, `{"decision":"urgent","summary":"Alarm"}`); len(x) != 0 {
		t.Fatal("unkeyed batch", x)
	}
}

// Deterministic policy replay. The model is scripted, so this measures
// routing and budget enforcement, not model judgment or paid usage.
func TestWakeReplay(t *testing.T) {
	var calls, processed, alerts, missed, unwanted, held int
	for day := range 100 {
		used := 0
		for batch := range 10 {
			quiet := batch < 4
			var items []wakeItem
			var results []decision
			for i := range connector.BatchLimit {
				id := fmt.Sprintf("%d-%d-%d", day, batch, i)
				items = append(items, wakeItem{ID: id})
				d := decision{ID: id, Decision: "silent"}
				switch i {
				case 1:
					d.Decision, d.Summary = "notify", "Laundry finished"
				case 2:
					d.Decision, d.Summary = "background", "Window closed"
				case 3:
					d.Decision, d.Urgency, d.Summary = "urgent", "immediate_safety", "Alarm active"
				}
				results = append(results, d)
			}
			raw, err := json.Marshal(map[string]any{"decisions": results})
			if err != nil {
				t.Fatal(err)
			}
			calls++
			answers := classify(items, string(raw))
			for i, item := range items {
				state, _, alert := answers[item.ID].outcome(quiet, used >= 3)
				processed++
				if state == "deferred" {
					held++
				}
				if alert == "update" {
					used++
				}
				expected := i == 3 || i == 1 && batch >= 4 && batch < 7
				if alert != "" {
					alerts++
					if !expected {
						unwanted++
					}
				} else if expected {
					missed++
				}
			}
		}
	}
	t.Logf("items=%d scripted calls=%d alerts=%d held=%d missed=%d unnecessary=%d", processed, calls, alerts, held, missed, unwanted)
	if missed+unwanted != 0 || alerts != 1300 || held != 1700 || processed != 12000 {
		t.Fail()
	}
}

func checkWakeBatch(t *testing.T, f workspaceFixture, client connector.Client) {
	ctx, s := f.ctx, f.store
	s.schedule = overnightPolicy()
	before, err := s.Activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := connector.Event{ID: newID(), Text: "Mixed household update"}
	for _, id := range []string{"dryer", "alarm", "meter", "washer", "fan"} {
		client.Account.Resources = append(client.Account.Resources, connector.Resource{ID: id, State: "on", Version: "1"})
		e.Items = append(e.Items, connector.Observation{ID: newID(), Resource: id, Version: "1", At: time.Now(), Text: id + " on"})
	}
	// Two independent deliveries, including a replay, cost one AI call.
	for _, items := range [][]connector.Observation{e.Items[:2], e.Items[2:], e.Items[:2]} {
		part := connector.Event{ID: newID(), Text: e.Text, Items: items}
		if err := client.Publish(ctx, part); err != nil {
			t.Fatal(err)
		}
	}
	j := f.run(t, time.Now(), true)
	if len(j.events) != 5 {
		t.Fatalf("batch has %d", len(j.events))
	}
	s.Process(ctx, j, "fixture", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		var results []decision
		for _, item := range j.events {
			if !strings.Contains(r.History[len(r.History)-1].Body, item.ID) {
				t.Fatal("missing id")
			}
			d := decision{ID: item.ID, Decision: "notify", Summary: item.Text}
			if item.Resource == "alarm" {
				d.Decision, d.Urgency = "urgent", "immediate_safety"
			}
			if item.Resource == "meter" {
				d.Decision = "silent"
			}
			results = append(results, d)
		}
		data, _ := json.Marshal(map[string]any{"decisions": results})
		return turn.Answer{Final: string(data), Metrics: turn.Metrics{Tokens: 17}}, nil
	}, nil)
	for _, item := range j.events {
		if item.Resource == "fan" {
			f.do(WorkChange{Action: "dismiss_update", Target: item.ID}, nil)
		}
	}
	// A redelivery may repack the observation with a new transport ID.
	repacked := e.Items[len(e.Items)-1]
	repacked.ID = newID()
	if err := client.Publish(ctx, connector.Event{ID: newID(), Text: "replayed fan", Items: []connector.Observation{repacked}}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Activity(ctx)
	if err != nil || after.Activity.BackgroundRuns != before.Activity.BackgroundRuns+1 || after.Activity.ConnectorRuns != before.Activity.ConnectorRuns+1 || after.Activity.Tokens != before.Activity.Tokens+17 {
		t.Fatal("batch accounting", err)
	}
	f.run(t, time.Now(), false)
	for i := range 2 {
		client.Account.Resources[i].Version = "2"
		client.Account.Resources[i].State = "off"
	}
	if _, err := client.Exchange(ctx, connector.Call{Account: client.Account}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	drain := func() {
		for range 3 {
			if err := s.deliverOne(ctx, func(_ context.Context, a push.Alert) push.Outcome { sent = append(sent, a.Kind); return push.Sent }); err != nil {
				t.Fatal(err)
			}
		}
	}
	drain()
	if len(sent) != 0 {
		t.Fatal("stale alert", sent)
	}
	s.schedule, _ = NewSchedulePolicy("UTC", "00:00-00:00", 100, 100)
	if err := s.morningBrief(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	drain()
	msgs := f.history(f.chat)
	last := msgs[len(msgs)-1].Body
	if len(sent) != 1 || sent[0] != "brief" || !strings.Contains(last, "washer on") || strings.Contains(last, "dryer on") || strings.Contains(last, "meter on") || strings.Contains(last, "fan on") {
		t.Fatal("mixed digest", last, sent)
	}
}

func checkAutonomous(t *testing.T, f workspaceFixture) {
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	j := f.send("", "Track the itinerary")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_followup", Detail: "Check itinerary", At: "1m", StopWhen: "Flights booked"}}
	f.complete(j, "Tracking")
	for i := range 3 {
		j = f.run(t, time.Now().Add(2*time.Minute+time.Duration(i)*24*time.Hour), true)
		if !j.checkBack || !strings.Contains(j.history[len(j.history)-1].Body, "Flights booked") {
			t.Fatal("missing stop condition")
		}
		f.complete(j, "CHECK_AGAIN")

	}
	f.run(t, time.Now().Add(74*time.Hour), false)
	j = f.send("", "Keep an eye on the transfer")
	j.proposals = []agenttools.Proposal{{Tool: "schedule_followup", Detail: "Transfer", At: "2m", StopWhen: "Confirmed"}}
	f.complete(j, "Watching")
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	for _, sc := range f.snapshot().Schedules {
		if sc.StopWhen != "" {
			t.Fatal("discretionary check survived initiative change")
		}
	}
	u := BookingUpdate{Key: "trip-393", Title: "Flight", Source: "confirmation", Day: "2027-03-04"}
	f.do(WorkChange{Action: "booking_update", Rev: 1, Booking: &u}, nil)
	j = f.send("", "My calendar has trip-393 on 2027-03-05")
	j.proposals = []agenttools.Proposal{{Tool: "record_booking", Source: "calendar", Title: "Flight", Reference: u.Key, Detail: "2027-03-05"}}
	f.complete(j, "Different dates")
	if f.snapshot().Requests[0].Proposal.Tool != "booking_draft" {
		t.Fatal("no correlated draft")
	}
	u.Day = "2027-03-05"
	f.do(WorkChange{Action: "booking_update", Rev: 2, Booking: &u}, nil)
	if f.snapshot().Requests[0].State != "cancelled" {
		t.Fatal("outdated draft")
	}
}

func TestCalendarEvidence(t *testing.T) {
	event, ok := parseAppointment("2026-12-13T12:00:00+01:00 – 2026-12-13T13:00:00+01:00 busy · Tokyo apartment", time.UTC)
	if !ok {
		t.Fatal("invalid event")
	}
	for label, want := range map[string]bool{
		"2026-12-13T11:30:00Z – 2026-12-13T13:00:00Z busy · Other": true,
		"2026-12-13T12:00:00Z – 2026-12-13T13:00:00Z busy · Other": false,
		"2026-12-13 – 2026-12-14 free · Other":                     false,
	} {
		other, ok := parseAppointment(label, time.UTC)
		if !ok || event.overlaps(other) != want {
			t.Error(label)
		}
	}
	if relatedMail("Your unrelated meeting", "2026-12-13 – 2026-12-14 busy · Dentist meeting", time.UTC) {
		t.Error("unrelated event")
	}
}

func TestCalendarAgenda(t *testing.T) {
	today := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	var meetings []appointment
	for _, s := range []string{
		"2026-12-13T11:00:00Z – 2026-12-13T12:00:00Z busy · Checkout",
		"2026-12-13T10:00:00Z – 2026-12-13T10:45:00Z busy · Call",
		"2026-12-13 – 2026-12-14 busy · Anniversary",
		"2026-12-13T07:00:00Z – 2026-12-13T11:00:00Z busy · Train",
	} {
		event, ok := parseAppointment(s, time.UTC)
		if !ok {
			t.Fatal(s)
		}
		meetings = append(meetings, event)
	}
	got := calendarItems(meetings, today)
	for i, want := range []string{"All day  Anniversary", "In progress  Train", "10:00 · Overlap with “Train” until 10:45  Call", "11:00  Checkout"} {
		if len(got) <= i || got[i].body != want {
			t.Fatal(got)
		}
	}
}
