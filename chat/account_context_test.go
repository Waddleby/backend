package chat

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func TestObservedHoursNeedEvidence(t *testing.T) {
	now := time.Date(2030, 5, 5, 9, 0, 0, 0, time.UTC)
	var events []appointment
	for _, day := range []int{1, 3, 8, 10} {
		start := now.AddDate(0, 0, day)
		events = append(events, appointment{busy: true, start: start, end: start.Add(time.Hour)}, appointment{busy: true, start: start.Add(7 * time.Hour), end: start.Add(8 * time.Hour)})
	}
	if workingWindow(now, events[:6]) != nil {
		t.Fatal("inferred hours from a sparse calendar")
	}
	events = append(events, appointment{busy: true, allDay: true, start: now.Add(time.Hour), end: now.Add(10 * time.Hour)})
	p := workingWindow(now, events)
	if p == nil || p.Start != "09:00" || p.End != "17:00" || p.Samples != 4 || strings.Join(p.Days, ",") != "mon,wed" {
		t.Fatal("unexpected calendar pattern", p)
	}
}

func TestMorningPreparationIsGrounded(t *testing.T) {
	b := newBrief("Start my day", time.Now())
	b.note("Since your last brief", "A new review request")
	b.add("On your calendar", briefItem{kind: "calendar", body: "09:15  Planning", calendar: calendarFacts{canPrepare: true}})
	b.add("Next up", briefItem{kind: "task", id: "first", body: "Check proofs"})
	b.add("Next up", briefItem{kind: "task", id: "second", body: "Send proofs"})
	b.morningActions()
	if len(b.Sections) != 3 || b.Sections[0].Items[0].Action != "review_update" || b.Sections[1].Items[0].Action != "prepare_meeting" || b.Sections[2].Items[0].Action != "plan_task" || b.Sections[2].Items[1].Action != "" {
		t.Fatal("unexpected action ordering")
	}
}

func checkScopedAgenda(f workspaceFixture, accounts []connector.Account) {
	f.t.Helper()
	err := pgx.BeginFunc(f.ctx, f.store.db, func(tx pgx.Tx) error {
		for _, item := range []struct {
			hour                int
			area, has, excluded string
		}{{10, "work", "Studio review", "Private lunch"}, {10, "", "Studio review", "Private lunch"}, {18, "personal", "Private lunch", "Studio review"}, {18, "", "Private lunch", "Studio review"}} {
			now := time.Date(2030, 5, 6, item.hour, 0, 0, 0, time.UTC)
			rows, err := areaCalendar(f.ctx, tx, now, nextDayStart(now), item.area)
			if err != nil {
				return err
			}
			var shown string
			for _, r := range rows {
				shown += r.body
			}
			if !strings.Contains(shown, item.has) || strings.Contains(shown, item.excluded) {
				return errors.New("calendar area or working hours ignored")
			}
		}
		a := accounts[0]
		job := Job{topic: f.chat, event: true, events: []wakeItem{{connector: a.ID, account: a.User, Text: "Jo Lee asked about Exhibit", Resource: "mail:same"}}}
		if err := job.eventLinks(f.ctx, tx, nil); err != nil {
			return err
		}
		if len(job.events[0].Links) != 2 || job.events[0].deliveryArea("personal") != "work" {
			return errors.New("account context not applied")
		}
		if _, err := tx.Exec(f.ctx, "UPDATE connector_accounts SET owner_context='{}' WHERE id=$1", a.ID); err != nil {
			return err
		}
		if err := job.currentLinks(f.ctx, tx); !errors.Is(err, errNewInput) {
			return errors.New("accepted stale account preference")
		}
		return pgx.ErrTxClosed
	})
	if !errors.Is(err, pgx.ErrTxClosed) {
		f.t.Fatal(err)
	}
}

// Synthetic old observations remain isolated in the test workspace.
func checkAdaptation(f workspaceFixture) {
	f = projectFixture(f)
	ctx, s, t := f.ctx, f.store, f.t
	now := time.Date(2030, 5, 5, 9, 0, 0, 0, time.UTC)
	s.schedule.clock = func() time.Time { return now }
	if _, err := s.db.Exec(ctx, `UPDATE attention_settings SET learn=true,hours_set=false,lead_fixed=false,lead_minutes=15`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE brief_plans SET anchor='start' WHERE morning"); err != nil {
		t.Fatal(err)
	}
	account := connector.Account{ID: "google_1111111111111111", User: "work@fixture.example", Label: "Office", Context: connector.AccountContext{Area: "work"}}
	for _, offset := range []int{1, 3, 8, 10} {
		for _, h := range []int{8, 16} {
			start := time.Date(2030, 5, 5+offset, h, 0, 0, 0, time.UTC)
			account.Resources = append(account.Resources, connector.Resource{ID: "calendar:" + newID(), Version: "one", State: start.Format(time.RFC3339) + " – " + start.Add(time.Hour).Format(time.RFC3339) + " busy · Studio", Meeting: &connector.Meeting{Guests: 5}})
		}
	}
	g := investigationFixture{f}
	g.publish(account)
	before := f.snapshot().Attention
	if err := s.adapt(ctx, now); err != nil {
		t.Fatal(err)
	}
	learned := f.snapshot()
	if learned.Attention.Start != "08:00" || learned.Attention.End != "17:00" || learned.Attention.Lead != 30 || len(learned.Attention.Learned) < 2 {
		t.Fatal("expected evidence-backed changes")
	}
	var undo, meeting string
	for _, a := range learned.Attention.Learned {
		if a.Kind == "hours" {
			undo = a.ID
		}
		if a.Kind == "meeting" {
			meeting = a.ID
		}
	}
	if undo == "" || meeting == "" {
		t.Fatal("missing explanation or undo")
	}
	for _, b := range learned.Briefs {
		if b.Morning && b.At != "08:00" {
			t.Fatal("morning time did not follow discovered hours")
		}
	}
	cmd := WorkChange{Action: "undo_adaptation", Target: undo}
	f.do(cmd, nil)
	f.do(cmd, ErrWorkChanged)
	j := f.send("", "Please give me my meeting brief 45 minutes beforehand.")
	j.proposals = []agenttools.Proposal{{Tool: "set_attention", Detail: "Please give me my meeting brief 45 minutes beforehand.", Attention: &agenttools.AttentionEdit{Mode: "meeting", Minutes: 45}}}
	f.complete(j, "Meeting briefs will now arrive 45 minutes ahead.")
	f.do(WorkChange{Action: "undo_adaptation", Target: meeting}, ErrWorkChanged)
	if err := s.adapt(ctx, now); err != nil {
		t.Fatal(err)
	}
	after := f.snapshot().Attention
	if after.Start != before.Start || after.End != before.End || after.Lead != 45 {
		t.Fatal("relearned an undone change or overrode the owner")
	}
}
