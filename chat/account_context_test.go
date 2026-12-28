package chat

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
