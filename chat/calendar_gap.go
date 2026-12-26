package chat

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// calendarGap names the calendars missing from an agenda. An unread calendar
// adds no events, which would otherwise look like a free day. Skip calendars
// whose events this brief would not show anyway.
func calendarGap(ctx context.Context, tx pgx.Tx, area string, at time.Time) (string, error) {
	rows, err := tx.Query(ctx, `SELECT coalesce(a.display_label,'') FROM `+calendarAccounts+` a
 WHERE NOT a.fresh AND ($1='' OR coalesce(a.owner_context->>'area','')=$1)
 AND attention_allowed(coalesce(a.owner_context->>'area',''),$2::text::timestamp,false) ORDER BY 1`, area, wall(at))
	if err != nil {
		return "", err
	}
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(labels) == 0 {
		return "", err
	}
	const missing = ", so events may be missing here."
	if len(labels) > 1 {
		return "I couldn’t read some of your calendars" + missing, nil
	}
	if labels[0] == "" {
		return "I couldn’t read your calendar" + missing, nil
	}
	return "I couldn’t read your " + labels[0] + " calendar" + missing, nil
}

// noteGap completes a brief that already has something to say. A gap alone
// sends nothing. Lasting failures have their own connection notice.
func (b *MessageBrief) noteGap(ctx context.Context, tx pgx.Tx, at time.Time, tomorrow bool) error {
	if len(b.Sections) == 0 {
		return nil
	}
	text, err := calendarGap(ctx, tx, b.Area, at)
	if err != nil {
		return err
	}
	b.note(calendarTitle(tomorrow), text)
	return nil
}

func (p BriefPlan) noteGap(ctx context.Context, tx pgx.Tx, b *MessageBrief, main bool, at time.Time) error {
	if !main || p.Trigger == "meeting" || !slices.Contains(p.Sections, "calendar") {
		return nil
	}
	return b.noteGap(ctx, tx, at, p.Window == "tomorrow")
}
