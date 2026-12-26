package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Derive highlights from published messages only. Deferred updates, quiet
// research and draft approvals never leak through this projection.
type Highlight struct {
	Join  string    `json:"join,omitempty"`
	ID    string    `json:"id"`
	Topic string    `json:"topicId"`
	Body  string    `json:"body"`
	Kind  string    `json:"kind"`
	Date  time.Time `json:"date"`
}

const highlights = `(SELECT jsonb_agg(jsonb_build_object('id',h.id,'seq',h.seq,'topicId',h.topic_id,'kind',h.kind,'join',
    CASE WHEN h.kind='meeting' THEN (SELECT r.observation->'meeting'->>'join'
      FROM meeting_notices n JOIN investigation_resources r ON r.account=n.account AND r.resource=n.resource
      WHERE n.message_id=h.id AND r.source ~ ` + googleAccounts + ` AND r.enabled AND r.fresh AND r.version=n.version AND n.starts_at>now()-interval '60 minutes' LIMIT 1) END,
    'body',CASE WHEN length(h.body)>4096 THEN left(h.body,4095)||'…' ELSE h.body END,'date',date_trunc('second',h.created_at)) ORDER BY h.created_at DESC) FROM (
 SELECT m.id,e.seq,m.topic_id,m.created_at,m.body,coalesce(b.period,s.kind,'notice') AS kind
 FROM (SELECT message_id FROM chat_briefs UNION SELECT n.message_id FROM connection_notices n JOIN connection_health h USING(incident) WHERE n.message_id IS NOT NULL UNION SELECT message_id FROM connector_events WHERE message_id IS NOT NULL AND state='delivered'
 UNION SELECT message_id FROM chat_schedule_runs WHERE message_id IS NOT NULL AND outcome='delivered') x
 JOIN messages m ON m.id=x.message_id JOIN topics t ON t.id=m.topic_id
 LEFT JOIN chat_entries e ON e.message_id=m.id
 LEFT JOIN chat_briefs b ON b.message_id=m.id
 LEFT JOIN chat_schedule_runs r ON r.message_id=m.id LEFT JOIN chat_schedules s ON s.id=r.schedule_id
 WHERE m.erased_at IS NULL AND t.state='active' AND m.created_at>now()-interval '7 days'
 ORDER BY m.created_at DESC,m.id LIMIT 40) h)`

// Evening planning never consumes tomorrow’s held notifications.
func (s *Store) eveningBrief(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	local := now.In(s.schedule.zone)
	if local.Hour() != 18 {
		return nil
	}
	day := local.Format(time.DateOnly)
	var ready bool
	if err := s.db.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND (last_evening IS NULL OR last_evening<$1::text::date) FROM chat_automation`, day).Scan(&ready); err != nil || !ready {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE chat_automation SET last_evening=$1::text::date WHERE NOT paused AND initiative<>'Quiet' AND (last_evening IS NULL OR last_evening<$1::text::date)`, day)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		items, err := s.eveningAgenda(ctx, tx, local)
		if err != nil || !hasBriefItems(items) {
			return false, err
		}
		items, intro, _, err := s.dailySelection(ctx, tx, "evening", local, items, nil)
		if err != nil {
			return false, err
		}
		var main string
		if err = tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
			return false, err
		}
		brief := newBrief("Evening brief", local)
		brief.note("Overview", intro)
		brief.agenda(items, []string{"decisions", "tasks", "reminders", "deadlines", "calendar", "completed"}, true)
		if err := brief.noteGap(ctx, tx, local, true); err != nil {
			return false, err
		}
		return len(brief.Sections) > 0, postBrief(ctx, tx, main, "evening", brief)
	})
}

func (s *Store) eveningAgenda(ctx context.Context, tx pgx.Tx, local time.Time) ([]briefItem, error) {
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	rows, err := tx.Query(ctx, `WITH period AS (SELECT $2::timestamptz AS starts,$3::timestamptz AS ends), entries AS (
 SELECT id,topic_id,'upcoming' AS kind,due_at AS stamp,detail AS label FROM chat_schedules WHERE NOT cancelled AND due_at>=$2 AND due_at<$3 AND kind NOT IN ('research','monitor') AND NOT document_update AND NOT project_review
 UNION ALL `+ownerDeadlines+`
 UNION ALL SELECT id,topic_id,'overnight',due_at,'Research queued' FROM chat_schedules
 WHERE NOT cancelled AND NOT superseded AND kind='research' AND due_at>$4 AND due_at<$5
 AND (expires_at IS NULL OR expires_at>due_at)
 UNION ALL SELECT id,topic_id,'progress',updated_at,title FROM chat_tasks WHERE state='done' AND codex_visible AND updated_at>=$1 AND updated_at<$2
 UNION ALL SELECT r.id,r.topic_id,'decision',r.created_at,`+decisionLabel+` FROM chat_requests r
 WHERE r.state='pending' AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id)
 AND NOT EXISTS(SELECT FROM approval_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM brief_items b WHERE b.source_id=r.id)
 UNION ALL `+agendaTasks+` AND task.state='open'
 ), ranked AS (
 SELECT e.*,t.name,t.is_chat,row_number() OVER(PARTITION BY e.kind ORDER BY CASE WHEN e.kind IN ('upcoming','deadline','obligation','overnight') THEN e.stamp END,t.pinned DESC,e.stamp DESC,e.id) AS pos
 FROM entries e JOIN topics t ON t.id=e.topic_id WHERE attention_allowed(topic_area(t.id),$6::text::timestamp,false) AND t.state='active'
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=e.id AND sn.resume_at>$4)
 AND (e.kind NOT IN ('task','decision') OR NOT EXISTS(SELECT FROM brief_sources b JOIN messages m ON m.id=b.message_id
 WHERE NOT EXISTS(SELECT FROM chat_briefs cb WHERE cb.message_id=b.message_id AND cb.period='custom') AND b.source_id=e.id AND m.created_at>=e.stamp AND m.created_at>=$1)) AND (t.is_chat OR (t.in_workspace AND t.codex_visible)))
 SELECT id::text,topic_id::text,kind,stamp,CASE WHEN is_chat THEN label ELSE name||' · '||label END FROM ranked
 WHERE pos<=CASE WHEN kind='task' THEN 1 ELSE 3 END ORDER BY kind,pos`, start, start.AddDate(0, 0, 1), start.AddDate(0, 0, 2), local, s.schedule.nextMorning(local), wall(local))
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
		var b briefItem
		var at time.Time
		err := row.Scan(&b.id, &b.topic, &b.kind, &at, &b.body)
		if b.kind == "upcoming" || b.kind == "deadline" || b.kind == "obligation" {
			b.body = at.In(local.Location()).Format("15:04") + "  " + b.body
		}
		return b, err
	})
	if err != nil {
		return nil, err
	}
	calendar, err := calendarAgenda(ctx, tx, start.AddDate(0, 0, 1), start.AddDate(0, 0, 2))
	if err != nil {
		return nil, err
	}
	return append(items, calendar...), nil
}
