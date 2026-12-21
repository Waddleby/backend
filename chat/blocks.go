package chat

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type FocusBlock struct {
	first    bool
	ID       string     `json:"id"`
	Topic    string     `json:"topicId"`
	Title    string     `json:"title"`
	Rev      int64      `json:"rev"`
	Minutes  int        `json:"minutes"`
	Basis    string     `json:"basis"`
	Start    *time.Time `json:"start,omitempty"`
	Deadline *time.Time `json:"deadline,omitempty"`
}
type Capacity struct {
	Free   int          `json:"free"`
	Needed int          `json:"needed"`
	Known  bool         `json:"known"`
	Blocks []FocusBlock `json:"blocks"`
}

func (c WorkChange) duration(ctx context.Context, tx pgx.Tx) error {
	minutes, e := strconv.Atoi(c.Answer)
	if c.fromProposal || !ValidID(c.Target) || c.Title != "" || c.At != "" || c.Restore != 0 || c.Cooldown != "" || c.Booking != nil || c.Rev < 1 || e != nil || minutes < 5 || minutes > 240 || strconv.Itoa(minutes) != c.Answer || c.Status != "estimate" && c.Status != "finish" {
		return ErrWorkInvalid
	}
	var rev int64
	err := tx.QueryRow(ctx, `SELECT k.rev FROM chat_tasks k JOIN topics t ON t.id=k.topic_id LEFT JOIN task_durations d ON d.task=k.id
 WHERE k.id=$1 AND k.rev+coalesce(d.revision,0)=$2 AND k.state='open' AND k.codex_visible AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible) FOR UPDATE OF k`, c.Target, c.Rev).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Status == "finish" {
		if err := (WorkChange{Action: "complete", Target: c.Target, Rev: rev}).modifyTask(ctx, tx); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO task_durations(task,revision,estimate,actual) VALUES($1,1,CASE WHEN $2 THEN NULL ELSE $3::int END,CASE WHEN $2 THEN $3::int END)
 ON CONFLICT(task) DO UPDATE SET revision=task_durations.revision+1,estimate=coalesce(excluded.estimate,task_durations.estimate),actual=excluded.actual`, c.Target, c.Status == "finish", minutes)
	return err
}

// Only rank tasks that remain eligible for this owner and day. Explicit
// ordering and today's deadlines take precedence over model preferences.
func focusCandidates(ctx context.Context, tx pgx.Tx, now time.Time, order []string) ([]FocusBlock, error) {
	rows, err := tx.Query(ctx, `WITH learned AS (
 SELECT topic_id,percentile_disc(0.5) WITHIN GROUP (ORDER BY actual) typical
 FROM chat_tasks k JOIN task_durations d ON d.task=k.id WHERE k.state='done' AND k.codex_visible AND actual IS NOT NULL AND k.updated_at>now()-interval '90 days'
 GROUP BY topic_id HAVING count(*)>=2
 ) SELECT k.id::text,k.topic_id::text,k.title,k.rev+coalesce(d.revision,0),coalesce(d.estimate,l.typical,30),
 CASE WHEN d.estimate IS NOT NULL THEN 'Your estimate' WHEN l.typical IS NOT NULL THEN 'Typical for this project' ELSE 'Default estimate' END,
 p.deadline,coalesce(o.preference='first',false)
 FROM chat_tasks k JOIN topics t ON t.id=k.topic_id LEFT JOIN task_durations d ON d.task=k.id LEFT JOIN learned l ON l.topic_id=t.id
 LEFT JOIN plan_readiness p ON p.task_id=k.id LEFT JOIN day_order o ON o.task_id=k.id AND o.day=$1::text::date AND o.task_rev=k.rev
 WHERE k.state='open' AND k.codex_visible AND coalesce(p.ready,true) AND p.schedule_id IS NULL AND t.blocker='' AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND attention_allowed(topic_area(t.id),$5::text::timestamp,false)
 AND o.preference IS DISTINCT FROM 'later' AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=k.id AND sn.resume_at>$2)
 ORDER BY CASE WHEN o.preference='first' THEN o.position END DESC NULLS LAST,
 CASE WHEN p.deadline<$3 THEN p.deadline END NULLS LAST,array_position($4::text[],k.id::text),p.deadline NULLS LAST,t.pinned DESC,k.updated_at,k.id LIMIT 24`, now.Format(time.DateOnly), now, nextDayStart(now), order, wall(now))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FocusBlock, error) {
		var b FocusBlock
		err := row.Scan(&b.ID, &b.Topic, &b.Title, &b.Rev, &b.Minutes, &b.Basis, &b.Deadline, &b.first)
		return b, err
	})
}

// Count whole usable minutes. A slot that starts on a minute boundary
// includes that minute, but partial minutes at either end are unavailable.
func focusGaps(from, end time.Time, busy []appointment, quiet func(time.Time) bool) ([]appointment, int) {
	if rounded := from.Truncate(time.Minute); rounded.Before(from) {
		from = rounded.Add(time.Minute)
	}
	end = end.Truncate(time.Minute)
	var gaps []appointment
	var free int
	for t := from; t.Before(end); t = t.Add(time.Minute) {
		if quiet(t) || slices.ContainsFunc(busy, func(a appointment) bool { return a.start.Before(t.Add(time.Minute)) && a.end.After(t) }) {
			continue
		}
		if len(gaps) == 0 || !gaps[len(gaps)-1].end.Equal(t) {
			gaps = append(gaps, appointment{start: t})
		}
		gaps[len(gaps)-1].end = t.Add(time.Minute)
		free++
	}
	return gaps, free
}

func assignBlocks(blocks []FocusBlock, available []appointment) {
	gaps := slices.Clone(available)
	for i, b := range blocks {
		blocks[i].Start = nil
		for k, g := range gaps {
			finish := g.start.Add(time.Duration(b.Minutes) * time.Minute)
			if finish.After(g.end) || b.Deadline != nil && finish.After(*b.Deadline) {
				continue
			}
			blocks[i].Start = &g.start
			gaps[k].start = finish
			break
		}
	}
}
