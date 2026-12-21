package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type Focus struct {
	TaskID   string `json:"taskId,omitempty"`
	topic    string
	identity string
	Title    string `json:"title"`
	Reason   string `json:"reason"`
	Window   string `json:"window,omitempty"`
}

// Both the owner view and a released meeting use the same calendar snapshot
// and fit rules. An opening must not recursively trigger ranking.
func (s *Store) focusPlan(ctx context.Context, tx pgx.Tx, now time.Time, order []string) (*Capacity, *Focus, error) {
	return s.planFocusRange(ctx, tx, now, nextDayStart(now), order)
}

func (s *Store) focusUntil(ctx context.Context, tx pgx.Tx, now, stop time.Time) (*Focus, error) {
	_, focus, err := s.planFocusRange(ctx, tx, now, stop, nil)
	return focus, err
}

func (s *Store) planFocusRange(ctx context.Context, tx pgx.Tx, now, stop time.Time, order []string) (*Capacity, *Focus, error) {
	if s.schedule.quiet(now) {
		return nil, nil, nil
	}
	var start, end string
	var events []string
	var c Capacity
	// SQL strips every title and identifier, including muted subjects.
	// Incomplete or excluded data makes availability unknown.
	err := tx.QueryRow(ctx, `WITH calendars AS MATERIALIZED (SELECT * FROM `+calendarAccounts+` a)
 SELECT starts,ends,
 (SELECT coalesce(bool_and(fresh),false) FROM calendars),
 ARRAY(SELECT CASE WHEN coalesce(r->>'version','')<>'' AND NOT coalesce((r->>'excluded')::boolean,false)
 AND NOT coalesce((r->'booking'->>'excluded')::boolean,false) AND strpos(r->>'state',' · ')>0
 THEN split_part(r->>'state',' · ',1) ELSE '' END
 FROM calendars a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r WHERE a.fresh AND r->>'id' LIKE 'calendar:%')
 FROM attention_settings CROSS JOIN chat_automation WHERE NOT paused AND initiative<>'Quiet'
 AND (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM $1::text::timestamp)::integer]=ANY(days)`, wall(now)).Scan(&start, &end, &c.Known, &events)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	local := func(clock string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04", now.Format(time.DateOnly)+" "+clock, now.Location())
		return t
	}
	from, until := local(start), local(end)
	if now.After(from) {
		from = now
	}
	if stop.Before(until) {
		until = stop
	}
	if !until.After(from) {
		return nil, nil, nil
	}
	// A future opening cannot make a currently snoozed task eligible.
	current := s.schedule.now().In(now.Location())
	if current.After(now) {
		current = now
	}
	c.Blocks, err = focusCandidates(ctx, tx, current, order)
	if err != nil {
		return nil, nil, err
	}
	var capacity *Capacity
	if len(c.Blocks) > 0 {
		capacity = &c
	}
	for _, b := range c.Blocks {
		c.Needed += b.Minutes
	}
	var gaps []appointment
	if c.Known {
		busy := []appointment{{start: local("12:00"), end: local("13:00")}}
		for _, raw := range events {
			a, ok := parseAppointment(raw+" · ", now.Location())
			if !ok {
				c.Known = false
				break
			}
			if a.busy {
				a.start = a.start.Add(-10 * time.Minute)
				a.end = a.end.Add(10 * time.Minute)
				busy = append(busy, a)
			}
		}
		if c.Known {
			gaps, c.Free = focusGaps(from, until, busy, s.schedule.quiet)
			assignBlocks(c.Blocks, gaps)
		}
	}
	if now.Before(from) {
		return capacity, nil, nil
	}
	choice := firstFocus(c.Blocks, c.Known)
	// Commitments and external assignments are suggestions only. Their IDs
	// must never become task-duration targets. Respect explicit order and
	// today's deadlines before considering this fallback.
	if choice == nil || !choice.first && (choice.Deadline == nil || !choice.Deadline.Before(nextDayStart(now))) {
		extra, err := focusObligations(ctx, tx, current)
		if err != nil {
			return nil, nil, err
		}
		if c.Known {
			assignBlocks(extra, gaps)
		}
		if other := firstFocus(extra, c.Known); other != nil {
			choice = other
			if other.Start != nil {
				// The chosen obligation owns the beginning of its gap. Keep it
				// out of the task list and deduct its time before placing tasks.
				for i, g := range gaps {
					if g.start.Equal(*other.Start) {
						gaps[i].start = g.start.Add(time.Duration(other.Minutes) * time.Minute)
						c.Free -= other.Minutes
						break
					}
				}
				assignBlocks(c.Blocks, gaps)
			}
		}
	}
	if choice == nil {
		return capacity, nil, nil
	}
	return capacity, choice.focus(), nil
}

func focusObligations(ctx context.Context, tx pgx.Tx, now time.Time) ([]FocusBlock, error) {
	rows, err := tx.Query(ctx, `WITH options AS (
 SELECT c.title,c.due_at,'Your commitment' AS reason,t.id::text AS topic FROM chat_commitments c JOIN topics t ON t.id=c.topic_id
 WHERE c.waiting_on='owner' AND c.state IN ('waiting','due') AND c.due_at<$2 AND c.blocker='' AND NOT c.check_only AND c.write_id IS NULL
 AND t.state='active' AND (t.is_chat OR t.codex_visible AND t.in_workspace) AND t.blocker=''
 AND attention_allowed(topic_area(t.id),$4::text::timestamp,false)
 AND NOT EXISTS(SELECT FROM snoozed_attention a WHERE a.target=c.id AND a.resume_at>$3)
 UNION ALL SELECT x.title,NULL,x.source||' · Due '||x.due,''
 FROM jsonb_to_recordset(coalesce(`+assignmentRows+`,'[]')) x(title text,source text,due text) WHERE x.due<=$1::text
 ) SELECT title,due_at,reason,topic FROM options ORDER BY due_at,title LIMIT 24`, now.Format(time.DateOnly), nextDayStart(now), now, wall(now))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FocusBlock, error) {
		b := FocusBlock{Minutes: 30}
		err := row.Scan(&b.Title, &b.Deadline, &b.Basis, &b.Topic)
		return b, err
	})
}

func firstFocus(blocks []FocusBlock, known bool) *FocusBlock {
	for i := range blocks {
		if !known || blocks[i].Start != nil {
			return &blocks[i]
		}
	}
	return nil
}

func (b FocusBlock) focus() *Focus {
	f := &Focus{TaskID: b.ID, topic: b.Topic, identity: signature(b.ID, fmt.Sprint(b.Rev, b.Minutes), b.Title, b.Basis), Title: b.Title, Reason: b.Basis}
	if b.first {
		f.Reason = "You put this first"
	}
	if b.Start != nil {
		end := b.Start.Add(time.Duration(b.Minutes) * time.Minute)
		f.Window = fmt.Sprintf("%s–%s · %d min", b.Start.Format("15:04"), end.Format("15:04"), b.Minutes)
	}
	return f
}
