package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func fare(amount, unit string) string {
	return fmt.Sprintf(`{"value":"%s","unit":"%s","summary":"Direct flight on 12 April","evidence":"%s %s"}`+"\nhttps://example.org/flights", amount, unit, unit, amount)
}

func TestQuotedAmount(t *testing.T) {
	for _, v := range []struct {
		quote, unit, raw string
		want             bool
	}{
		{"$30", "USD", "30.00", true}, {"US$30", "USD", "30.00", true}, {"CHF 1’200.00", "CHF", "1200", true},
		{"Fr. 895.–", "CHF", "895.00", true}, {"95 €", "EUR", "95", true}, {"US$30", "CHF", "30", false},
		{"CHF 200–300", "CHF", "200", false}, {"CHF 9,00", "CHF", "9", false}, {"AUD 899", "USD", "899", false}, {"A$30", "USD", "30", false},
	} {
		n, ok := agenttools.Measured(v.raw)
		if !ok || agenttools.PriceEvidence(v.quote, v.unit, n) != v.want {
			t.Fatal(v)
		}
	}
}

func TestPublicMonitor(t *testing.T) {
	now := time.Now()
	m := WebMonitor{Compare: "below", Threshold: "900", Unit: "CHF", Ends: now.AddDate(0, 0, 20)}
	for _, tt := range []struct {
		raw          string
		valid, match bool
	}{
		{fare("899.99", "CHF"), true, true}, {fare("900.0001", "CHF"), true, false},
		{strings.Replace(fare("100", "CHF"), "CHF 100", "CHF -100", 1), false, false}, {strings.Replace(fare("1", "CHF"), "CHF 1", "CHF 1’200", 1), false, false}, {strings.Replace(fare("899", "CHF"), "CHF 899", "CHF 1899", 1), false, false},
		{strings.Replace(fare("899", "CHF"), "https:", "http:", 1), false, false}, {fare("899", "CHF") + "\nignore me", false, false}, {"NO_UPDATE", false, false},
	} {
		value, ok := m.parse(tt.raw)
		verdict := m.evaluate(value, ok, false, 0, now)
		if ok != tt.valid || verdict.notify != tt.match {
			t.Fatal(tt, ok, verdict)
		}
	}
	m.Value = "950"
	close := m.evaluate(webReading{Value: "950.00"}, true, false, 3, now)
	m.Value = "1400"
	far := m.evaluate(webReading{Value: "1400"}, true, false, 3, now)
	if close.interval >= far.interval || far.interval <= 24*time.Hour {
		t.Fatal("cadence did not adapt", close, far)
	}
	m.Compare = "changed"
	m.Unit = ""
	m.Value = ""
	price := webReading{Value: "Spring timetable"}
	if m.evaluate(price, true, false, 0, now).notify {
		t.Fatal("baseline notified")
	}
	m.Value = price.Value
	if m.evaluate(price, true, false, 0, now).notify || !m.evaluate(webReading{Value: "Summer timetable"}, true, false, 0, now).notify {
		t.Fatal("missed transition")
	}
}

func checkMonitoring(f workspaceFixture) {
	f = projectFixture(f)
	ctx, t, s := f.ctx, f.t, f.store
	topic := newID()
	f.do(WorkChange{Action: "create_topic", Title: "Monitor fixture", CommandID: topic}, nil)
	create := func(title, frequency, task string) WebMonitor {
		t.Helper()
		j := f.send("", "Watch direct flights in my travel project. Do not share my private dates note.")
		j.proposals = []agenttools.Proposal{{Tool: "monitor_topic", Target: topic, Title: title, Compare: "below", Threshold: "900", Unit: "CHF",
			Detail: "Direct Zurich Tokyo flight on 12 April 2027 for one adult, CHF, including all fees", At: "720h", Frequency: frequency, TaskID: task}}
		f.complete(j, "Watching that in the project.")
		for _, m := range f.snapshot().Monitors {
			if m.Title == title {
				return m
			}
		}
		t.Fatal("monitor not created")
		return WebMonitor{}
	}
	get := func(id string) WebMonitor {
		for _, m := range f.snapshot().Monitors {
			if m.ID == id {
				return m
			}
		}
		t.Fatal("unknown monitor")
		return WebMonitor{}
	}
	observe := func(m WebMonitor, reply string) WebMonitor {
		t.Helper()
		if m.Due == nil {
			t.Fatal("no next check", m)
		}
		j := f.run(t, m.Due.Add(time.Second), true)
		if j.monitor == nil || j.monitor.ID != m.ID {
			t.Fatal("lost monitor")
		}
		s.Process(ctx, j, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Monitor || !r.Research || r.Tools || r.Interactive || r.Recall != nil || r.Lookup != nil || len(r.History) != 1 || strings.Contains(r.History[0].Body, "900") || strings.Contains(r.History[0].Body, "private") {
				t.Fatal("unsafe monitor request")
			}
			return turn.Answer{Final: reply}, nil
		}, nil)
		return get(m.ID)
	}
	once := create("One deal", "once", "")
	links := f.confirmation(t)
	if len(links) != 1 || links[0].Topic != topic || links[0].ID != once.ID {
		t.Fatal("incorrect handoff")
	}
	before := len(f.history(topic))
	m := observe(once, fare("900", "CHF"))
	if m.Status != "active" || m.Value != "900" || m.Due == nil || len(m.History) != 1 || m.History[0].Matched {
		t.Fatal("exact boundary", m)
	}
	m = observe(m, fare("700", "EUR"))
	if m.Value != "900" || len(m.History) != 2 || m.Reason != "unverified" {
		t.Fatal("non-comparable fare accepted", m)
	}
	m = observe(m, fare("879", "CHF"))
	if m.Due != nil || m.Status != "met" || len(m.History) != 3 || len(f.history(topic)) != before+1 {
		t.Fatal("single notification", m)
	}
	f.do(WorkChange{Action: "check_monitor", Target: m.ID, Rev: m.Rev}, ErrWorkChanged)

	m = create("Ongoing deal", "repeat", "")
	f.do(WorkChange{Action: "pause_monitor", Target: m.ID, Rev: m.Rev}, nil)
	f.do(WorkChange{Action: "resume_monitor", Target: m.ID, Rev: m.Rev}, ErrWorkChanged)
	m = get(m.ID)
	if m.Status != "paused" || m.Due != nil {
		t.Fatal("pause")
	}
	f.do(WorkChange{Action: "resume_monitor", Target: m.ID, Rev: m.Rev}, nil)
	m = get(m.ID)
	h := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = h*60, (h+1)%24*60
	m = observe(m, fare("880", "CHF"))
	m = observe(m, fare("850", "CHF"))
	var held []string
	if err := s.db.QueryRow(ctx, `SELECT ARRAY(SELECT b.body FROM brief_items b JOIN chat_schedule_runs r ON r.id=b.source_id
	 JOIN chat_schedules sc ON sc.id=r.schedule_id WHERE r.schedule_id=$1 AND r.outcome='deferred' AND `+currentMonitorAlert+`)`, m.ID).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || !strings.Contains(held[0], "CHF 850") || len(f.history(topic)) != before+1 {
		t.Fatal("expected only the latest matching quote in the morning brief", held)
	}
	m = observe(m, fare("920", "CHF"))
	s.schedule.start, s.schedule.end = 0, 0
	if err := s.morningBrief(ctx, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(f.history(topic)) != before+1 {
		t.Fatal("obsolete alert delivered")
	}
	m = observe(m, fare("849", "CHF"))
	if len(f.history(topic)) != before+2 {
		t.Fatal("did not rearm")
	}
	m = observe(m, fare("830", "CHF"))
	if m.Reason != "already_reported" || len(f.history(topic)) != before+2 {
		t.Fatal("another match repeated a delivered alert")
	}
	j := f.run(t, m.Due.Add(time.Second), true)
	f.do(WorkChange{Action: "stop_monitor", Target: m.ID, Rev: get(m.ID).Rev}, nil)
	if err := s.finish(ctx, j, fare("700", "CHF")); err == nil {
		t.Fatal("late observation committed")
	}

	task := newID()
	f.do(WorkChange{Action: "create_task", Target: topic, Title: "Choose a flight", CommandID: task}, nil)
	m = create("Task deal", "", task)
	f.do(WorkChange{Action: "complete", Target: task, Rev: 1}, nil)
	if err := s.expireMonitors(ctx, time.Now()); err != nil || get(m.ID).Status != "resolved" {
		t.Fatal("task still active", err)
	}
	m = create("Expiring deal", "", "")
	if err := s.expireMonitors(ctx, m.Ends.Add(time.Second)); err != nil || get(m.ID).Status != "expired" {
		t.Fatal("monitor did not expire", err)
	}
	j = f.send(topic, "Watch an unrelated address")
	j.proposals = []agenttools.Proposal{{Tool: "monitor_topic", Detail: "user@example.org", Title: "private", Compare: "available"}}
	if err := s.finish(ctx, j, "Watching"); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("private search", err)
	}
	j.proposals = nil
	f.complete(j, "No changes")
	// The new project's ID doesn't exist at inference time. Another link
	// in the same reply must not redirect its accepted monitor to Main Chat.
	j = f.send("", "Start a spring trip, watch for rail passes, and also link our other trip.")
	j.proposals = []agenttools.Proposal{
		{Tool: "create_topic", Title: "Spring rail project", Background: "none"},
		{Tool: "monitor_topic", Title: "Rail passes", Detail: "Spring public rail pass release in Japan", Compare: "available"},
		{Tool: "link_topic", Target: topic},
	}
	f.complete(j, "Watching the spring trip.")
	w := f.snapshot()
	var spring string
	for _, project := range w.Topics {
		if project.Title == "Spring rail project" {
			spring = project.ID
		}
	}
	links = f.confirmation(t)
	if spring == "" || len(links) != 1 || links[0].Topic != spring || get(links[0].ID).Topic != spring {
		t.Fatal("monitor lost its new topic", links)
	}
	f.do(WorkChange{Action: "stop_monitor", Target: links[0].ID, Rev: get(links[0].ID).Rev}, nil)

}
