package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// BookingUpdate is the input for a read-only event adapter. Key identifies
// the same occurrence across sources. Withdraw explicitly removes a source.
type BookingUpdate struct {
	Key       string `json:"key"`
	Title     string `json:"title"`
	Source    string `json:"source"`
	Day       string `json:"day"`
	Recipient string `json:"recipient,omitempty"`
	Withdraw  bool   `json:"withdraw,omitempty"`
}

type booking struct {
	Title                        string `json:"title"`
	Confirmed                    string `json:"confirmed,omitempty"`
	Calendar                     string `json:"calendar,omitempty"`
	Recipient                    string `json:"recipient,omitempty"`
	confirmationRev, calendarRev int64
	draft                        *string
}

func (c WorkChange) receiveBooking(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	b := c.Booking
	if b == nil || c.Rev < 1 || c.Title != "" || c.Status != "" || c.At != "" || c.Answer != "" ||
		!agenttools.Text(b.Key, 160) || !agenttools.Text(b.Title, 100) || (b.Source != "calendar" && b.Source != "confirmation") ||
		(b.Recipient != "" && (b.Source != "confirmation" || !agenttools.Text(b.Recipient, 240))) ||
		(b.Withdraw && (b.Day != "" || b.Recipient != "")) || (!b.Withdraw && (len(b.Day) != 10 || agenttools.BookingDay(b.Day) != b.Day)) {
		return ErrWorkInvalid
	}
	topic := c.Target
	if topic == "" {
		topic = c.ChatID
	}
	if err := activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	var paused bool
	if err := tx.QueryRow(ctx, "SELECT paused FROM chat_automation").Scan(&paused); err != nil {
		return err
	}
	if paused {
		return ErrWorkBusy
	}
	return compareBooking(ctx, tx, topic, "event:"+b.Key, "", c.Rev, []BookingUpdate{*b}, policy)
}

func (j *Job) recordBookings(ctx context.Context, tx pgx.Tx, message string, updates []BookingUpdate, policy SchedulePolicy) error {
	if j.task != "" || j.scheduled || !j.interactive {
		return ErrWorkInvalid
	}
	key := "chat:" + strings.ToLower(strings.TrimSpace(updates[0].Title))
	if ref := updates[0].Key; ref != "" {
		key = "event:" + ref
		for _, u := range updates {
			if bareDay(u.Day) {
				return ErrWorkInvalid
			}
		}
	}
	return compareBooking(ctx, tx, j.topic, key, message, 0, updates, policy)
}

// The caller holds the sync clock. Apply both facts before comparing so
// simultaneous corrections never publish a transient conflict.
func compareBooking(ctx context.Context, tx pgx.Tx, topic, key, message string, rev int64, updates []BookingUpdate, policy SchedulePolicy) error {
	var old booking
	var expired bool
	err := tx.QueryRow(ctx, `SELECT label,confirmed,calendar,recipient,confirmation_rev,calendar_rev,draft_id::text,updated_at<=now()-interval '7 days'
		FROM chat_booking_dates WHERE topic_id=$1 AND booking_key=$2`, topic, key).
		Scan(&old.Title, &old.Confirmed, &old.Calendar, &old.Recipient, &old.confirmationRev, &old.calendarRev, &old.draft, &expired)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	b := old
	// Reusing a conversational title weeks later must not pair a bare
	// weekday with an old occurrence. Adapter keys identify occurrences.
	if rev == 0 && expired && (bareDay(b.Calendar) || bareDay(b.Confirmed) || bareDay(updates[0].Day)) {
		b.Calendar, b.Confirmed, b.Recipient = "", "", ""
	}
	for _, u := range updates {
		b.Title = strings.TrimSpace(u.Title)
		version := &b.calendarRev
		if u.Source == "confirmation" {
			version = &b.confirmationRev
			if rev != 0 || u.Recipient != "" || b.Confirmed != u.Day {
				b.Recipient = strings.TrimSpace(u.Recipient)
			}
			b.Confirmed = u.Day
		} else {
			b.Calendar = u.Day
		}
		if rev != 0 {
			if rev <= *version {
				return ErrWorkChanged
			}
			*version = rev
		}
	}
	changed := old.Confirmed != b.Confirmed || old.Calendar != b.Calendar || old.Recipient != b.Recipient || !strings.EqualFold(old.Title, b.Title)
	if changed && b.draft != nil {
		if err = withdrawDraft(ctx, tx, *b.draft); err != nil {
			return err
		}
		b.draft = nil
	}
	if changed && b.conflict() {
		// A turn can archive its own topic with a final fact, but must
		// never leave a new draft waiting in that archive.
		if err := activeTopic(ctx, tx, topic); err != nil {
			return err
		}
		draft, err := policy.createDraft(ctx, tx, topic, message, b, false)
		if err != nil {
			return err
		}
		b.draft = &draft
	}
	_, err = tx.Exec(ctx, `INSERT INTO chat_booking_dates(topic_id,booking_key,label,confirmed,calendar,recipient,confirmation_rev,calendar_rev,draft_id)
	    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
	    ON CONFLICT(topic_id,booking_key) DO UPDATE SET label=excluded.label,confirmed=excluded.confirmed,
	    calendar=excluded.calendar,recipient=excluded.recipient,confirmation_rev=excluded.confirmation_rev,
	    calendar_rev=excluded.calendar_rev,draft_id=excluded.draft_id,updated_at=now()`,
		topic, key, b.Title, b.Confirmed, b.Calendar, b.Recipient, b.confirmationRev, b.calendarRev, b.draft)
	return err
}

func bareDay(day string) bool { return day != "" && !strings.Contains(day, "-") }

func (b booking) conflict() bool {
	// Never compare a bare weekday to a specific date in an unknown week.
	return b.Confirmed != "" && b.Calendar != "" && b.Confirmed != b.Calendar &&
		bareDay(b.Confirmed) == bareDay(b.Calendar)
}

func displayDay(day string) string {
	if d, err := time.Parse(time.DateOnly, day); err == nil {
		return d.Format("Monday, 2 January 2006")
	}
	return day
}

func (b booking) proposal() agenttools.Proposal {
	confirmed, calendar := displayDay(b.Confirmed), displayDay(b.Calendar)
	return agenttools.Proposal{Tool: "booking_draft", Status: b.Title, Destination: b.Recipient,
		Title: "Checking the date for " + b.Title, Confirmed: confirmed, Calendar: calendar,
		Detail: fmt.Sprintf("Hi,\n\nThanks for confirming the booking for %s. Your confirmation says %s, but I have %s in my calendar. Could you confirm which date you have reserved?\n\nThank you!", b.Title, confirmed, calendar)}
}

func (c WorkChange) changeDraft(ctx context.Context, tx pgx.Tx) error {
	if c.Target == "" || c.Rev < 1 || c.At != "" || c.Status != "" {
		return ErrWorkInvalid
	}
	dismiss := c.Action == "dismiss_draft"
	if dismiss && (c.Title != "" || c.Answer != "") || !dismiss && (!agenttools.Text(c.Title, 160) || strings.TrimSpace(c.Answer) == "") {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_requests SET draft_rev=draft_rev+1,
	    draft_subject=CASE WHEN $3 THEN draft_subject ELSE $4 END,
	    draft_body=CASE WHEN $3 THEN draft_body ELSE $5 END,
	    state=CASE WHEN $3 THEN 'declined' ELSE state END,
	    resolved_at=CASE WHEN $3 THEN now() ELSE resolved_at END
	    WHERE id=$1 AND draft_rev=$2 AND state='pending' AND proposal->>'tool'='booking_draft'`,
		c.Target, c.Rev, dismiss, c.Title, c.Answer)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}
