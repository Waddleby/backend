package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type DayPlan struct {
	Capacity    *Capacity     `json:"capacity,omitempty"`
	Suggestions []Opportunity `json:"suggestions,omitempty"`
	Hidden      *Opportunity  `json:"hiddenSuggestion,omitempty"`
	Focus       *Focus        `json:"focus,omitempty"`
	Brief       *DayBrief     `json:"brief,omitempty"`
	Day         string        `json:"day"`
	Zone        string        `json:"zone"`
	Ends        time.Time     `json:"ends"`
	Items       []DayItem     `json:"items"`
}

type DayItem struct {
	Starter string   `json:"starter,omitempty"`
	ID      string   `json:"id"`
	Topic   string   `json:"topicId"`
	Project string   `json:"project,omitempty"`
	Kind    string   `json:"kind"`
	Group   string   `json:"group"`
	Title   string   `json:"title"`
	When    string   `json:"when,omitempty"`
	Rev     int64    `json:"rev,omitzero"`
	Moves   []string `json:"moves,omitempty"`
}

func (s *Store) Today(ctx context.Context) (Page, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	page := Page{Mode: ProtocolMode, Messages: []Message{}}
	if err = tx.QueryRow(ctx, `SELECT id::text FROM topics WHERE is_chat`).Scan(&page.ChatID); err != nil {
		return Page{}, err
	}
	now := s.schedule.now().In(s.schedule.zone)
	page.Today, err = planAt(ctx, tx, now)
	if err == nil {
		page.Today.Brief, err = dayBrief(ctx, tx, now)
		var order []string
		if err == nil {
			page.Today.Suggestions, page.Today.Hidden, order, err = s.rankedSuggestions(ctx, tx, now)
		}
		if err == nil {
			page.Today.Capacity, page.Today.Focus, err = s.focusPlan(ctx, tx, now, order)
		}
		// Re-rank only the owner-facing view. Keep plan digests stable for
		// scheduled brief replay, and preserve explicit focus ordering.
		slices.SortStableFunc(page.Today.Items, func(a, b DayItem) int { return dayRank(a) - dayRank(b) })
	}
	if err != nil {
		return Page{}, err
	}
	return page, tx.Commit(ctx)
}

// A read-only summary for For You. Never consume deferred notices or
// include old message bodies in a priority request or model prompt.
type DayBrief struct {
	Period   string    `json:"period"`
	Refresh  time.Time `json:"refresh"`
	Changes  []string  `json:"changes"`
	Finished []string  `json:"finished"`
	Upcoming []string  `json:"upcoming"`
}

func dayBrief(ctx context.Context, tx pgx.Tx, now time.Time) (*DayBrief, error) {
	local := func(day, hour int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()+day, hour, 0, 0, 0, now.Location())
	}
	start, end := local(0, 0), nextDayStart(now)
	b := &DayBrief{Period: "morning", Refresh: local(0, 12).UTC()}
	switch {
	case now.Hour() >= 18:
		b.Period, b.Refresh = "evening", end.UTC()
	case now.Hour() >= 12:
		b.Period, b.Refresh = "afternoon", local(0, 18).UTC()
	default:
		start = local(-1, 18)
	}
	err := tx.QueryRow(ctx, `WITH events AS (
        SELECT d.topic_id,d.title,coalesce(d.updated_at,d.created_at) AS stamp,'change' AS kind
        FROM chat_documents d JOIN messages m ON m.id=d.message_id
        WHERE m.erased_at IS NULL AND NOT d.outdated
        UNION ALL SELECT k.topic_id,k.title,k.updated_at,'finished' FROM chat_tasks k
        WHERE k.codex_visible AND k.state='done'
        UNION ALL SELECT c.topic_id,c.title,c.due_at,'next' FROM chat_commitments c
        WHERE c.state IN ('waiting','due')
        UNION ALL SELECT s.topic_id,s.detail,s.due_at,'next' FROM chat_schedules s
        WHERE s.kind='reminder' AND NOT s.cancelled AND NOT s.superseded
    ), visible AS (
        SELECT left(CASE WHEN t.is_chat THEN '' ELSE t.name||' · ' END||e.title,160) AS label,e.stamp,e.kind
        FROM events e JOIN topics t ON t.id=e.topic_id AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
        WHERE CASE WHEN e.kind='next' THEN e.stamp>=$3 AND e.stamp<$4 ELSE e.stamp>=$1 AND e.stamp<=$2 END
    ) SELECT ARRAY(SELECT label FROM visible WHERE kind='change' ORDER BY stamp DESC,label LIMIT 2),
             ARRAY(SELECT label FROM visible WHERE kind='finished' ORDER BY stamp DESC,label LIMIT 2),
             ARRAY(SELECT to_char(stamp AT TIME ZONE $5,'HH24:MI')||' · '||label FROM visible WHERE kind='next' ORDER BY stamp,label LIMIT 2)`,
		start, now, end, nextDayStart(end), now.Location().String()).Scan(&b.Changes, &b.Finished, &b.Upcoming)
	return b, err
}

// Some zones jump straight from 23:59 to 01:00. In that gap Date
// can resolve midnight to the previous evening.
func nextDayStart(local time.Time) time.Time {
	end := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
	if end.YearDay() == local.YearDay() {
		_, end = end.ZoneBounds()
	}
	return end
}

// Read the same source rows as the brief. The plan has no saved copy of
// the task text, invitations, proposed writes or completed work.
func planAt(ctx context.Context, tx pgx.Tx, now time.Time) (*DayPlan, error) {
	return areaPlan(ctx, tx, now, "")
}
func areaPlan(ctx context.Context, tx pgx.Tx, now time.Time, area string) (*DayPlan, error) {
	end := nextDayStart(now)
	plan := &DayPlan{Day: now.Format(time.DateOnly), Zone: now.Location().String(), Ends: end.UTC()}
	rows, err := tx.Query(ctx, `WITH choices AS (
 SELECT k.id,k.topic_id,'task' AS kind,k.title,p.deadline AS due,
   CASE WHEN k.state IN ('running','queued') THEN 'pip'
        WHEN p.deadline<$2 OR k.state IN ('failed','waiting') THEN 'needs'
        WHEN p.schedule_id IS NOT NULL THEN 'pip'
        WHEN NOT coalesce(p.ready,true) OR d.preference='later' THEN 'later'
        ELSE 'first' END AS bucket,
   CASE WHEN k.state='open' AND coalesce(p.ready,true) AND p.schedule_id IS NULL THEN k.rev+coalesce(o.revision,0) ELSE 0 END AS rev,
   coalesce(d.preference,'normal') AS preference,d.prior IS NOT NULL AS undo,
   CASE WHEN d.preference='first' THEN d.position ELSE 0 END AS rank
 FROM chat_tasks k LEFT JOIN plan_readiness p ON p.task_id=k.id
 LEFT JOIN day_order o ON o.task_id=k.id
 LEFT JOIN day_order d ON d.task_id=k.id AND d.day=$1::text::date AND d.task_rev=k.rev
 WHERE k.codex_visible AND k.state IN ('open','waiting','failed','queued','running')
 UNION ALL
 SELECT r.id,r.topic_id,'decision',`+decisionLabel+`,NULL,'needs',0,'',false,0
 FROM chat_requests r WHERE r.state='pending' AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id) AND NOT EXISTS(SELECT FROM approval_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>'')
 UNION ALL
 SELECT c.id,c.topic_id,'commitment',c.title,c.due_at,'needs',0,'',false,0
 FROM chat_commitments c WHERE c.state IN ('waiting','due') AND c.due_at<$2
 UNION ALL
 SELECT s.id,s.topic_id,'schedule',s.detail,s.due_at,CASE WHEN s.kind='reminder' THEN 'needs' ELSE 'pip' END,0,'',false,0
 FROM chat_schedules s WHERE s.due_at<$2 AND NOT s.cancelled AND NOT s.project_review AND NOT s.document_update
 AND NOT EXISTS (SELECT FROM task_plans p WHERE p.schedule_id=s.id)
 )
 SELECT c.id::text,c.topic_id::text,c.kind,c.title,c.due,c.bucket,c.rev,c.preference,c.undo,CASE WHEN t.is_chat THEN '' ELSE t.name END,coalesce((SELECT ms.body FROM morning_starters ms JOIN chat_tasks k ON k.id=ms.task_id AND k.rev=ms.task_rev WHERE c.kind='task' AND k.id=c.id AND k.state='open' AND ms.day=$1::text::date AND c.rev>0 AND t.blocker=''),'')
 FROM choices c JOIN topics t ON t.id=c.topic_id
 WHERE ($3='' OR t.context_state='confirmed' AND t.context_area=$3) AND NOT EXISTS(SELECT FROM snoozed_attention d WHERE d.kind=c.kind AND d.target=c.id AND d.resume_at>now())
 AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 ORDER BY CASE c.bucket WHEN 'needs' THEN 0 WHEN 'first' THEN 1 WHEN 'pip' THEN 2 ELSE 3 END,
 c.rank DESC,c.due NULLS LAST,t.pinned DESC,c.id`, plan.Day, end, area)
	if err != nil {
		return nil, err
	}
	plan.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (DayItem, error) {
		var v DayItem
		var due *time.Time
		var preference string
		var undo bool
		if err := row.Scan(&v.ID, &v.Topic, &v.Kind, &v.Title, &due, &v.Group, &v.Rev, &preference, &undo, &v.Project, &v.Starter); err != nil {
			return v, err
		}
		if due != nil {
			at := due.In(now.Location())
			v.When = at.Format("15:04")
			if at.Format(time.DateOnly) != plan.Day {
				v.When = at.Format("Jan 2 · 15:04")
			}
		}
		if v.Rev > 0 && v.Group != "needs" {
			if preference != "first" {
				v.Moves = append(v.Moves, "first")
			}
			if preference != "later" {
				v.Moves = append(v.Moves, "later")
			}
			if preference != "normal" {
				v.Moves = append(v.Moves, "normal")
			}
			if undo {
				v.Moves = append(v.Moves, "undo")
			}
		}
		return v, nil
	})
	if err != nil {
		return nil, err
	}
	meetings, err := areaCalendar(ctx, tx, now, end, area)
	if err != nil {
		return nil, err
	}
	for i, b := range meetings {
		plan.Items = append(plan.Items, DayItem{ID: fmt.Sprintf("meeting-%d", i), Title: b.body, Kind: "calendar", Group: "needs"})
	}
	return plan, nil
}

func (d *DayPlan) digest() (string, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	return fingerprint(string(data)), nil
}

func (d *DayPlan) move(ctx context.Context, tx pgx.Tx, id string, rev int64, move string) error {
	i := slices.IndexFunc(d.Items, func(v DayItem) bool { return v.Kind == "task" && v.ID == id })
	if i < 0 || rev != d.Items[i].Rev || !slices.Contains(d.Items[i].Moves, move) {
		return ErrWorkChanged
	}
	tag, err := tx.Exec(ctx, `INSERT INTO day_order(task_id,day,task_rev,preference,prior,position)
    SELECT k.id,$2::text::date,k.rev,CASE WHEN $3='undo' THEN 'normal' ELSE $3 END,'normal',head+1
    FROM chat_tasks k CROSS JOIN sync_clock WHERE k.id=$1 AND k.state='open' AND k.rev+coalesce((SELECT revision FROM day_order WHERE task_id=k.id),0)=$4
    ON CONFLICT(task_id) DO UPDATE SET revision=day_order.revision+1,day=excluded.day,task_rev=excluded.task_rev,
      preference=CASE WHEN $3='undo' THEN day_order.prior ELSE excluded.preference END,
      prior=CASE WHEN $3='undo' THEN NULL WHEN day_order.day=excluded.day AND day_order.task_rev=excluded.task_rev THEN day_order.preference ELSE 'normal' END,
      prev_position=day_order.position,position=CASE WHEN $3='undo' THEN day_order.prev_position ELSE excluded.position END`, id, d.Day, move, rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (s *Store) reorder(ctx context.Context, tx pgx.Tx, c WorkChange) error {
	if c.Target == "" || c.Rev < 1 || c.Title != "" || c.Answer != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil || c.fromProposal {
		return ErrWorkInvalid
	}
	d, err := planAt(ctx, tx, s.schedule.now().In(s.schedule.zone))
	if err != nil {
		return err
	}
	if c.At != d.Day {
		return ErrWorkChanged
	}
	return d.move(ctx, tx, c.Target, c.Rev, c.Status)
}

func (s *Store) readDay(ctx context.Context, tx pgx.Tx, attempt string, q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	var out turn.SnapshotPage
	if q.Area != "" && !agenttools.ValidContext(q.Area, "") {
		return out, ErrWorkInvalid
	}
	d, err := areaPlan(ctx, tx, s.schedule.now().In(s.schedule.zone), q.Area)
	if err != nil {
		return out, err
	}
	hash, err := d.digest()
	if err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO day_reads(attempt,digest,area) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, attempt, hash, q.Area); err != nil {
		return out, err
	}
	for _, v := range d.Items {
		label := v.Title
		if v.Project != "" {
			label = v.Project + " · " + label
		}
		label = strings.TrimSpace(v.Group + " · " + v.Kind + " · " + label + " " + v.When)
		if !strings.Contains(strings.ToLower(label), strings.ToLower(q.Query)) {
			continue
		}
		if out.Total >= q.Offset && len(out.Entities) < 12 {
			out.Entities = append(out.Entities, turn.SnapshotItem{ID: v.ID, State: label, Actions: v.Moves})
		}
		out.Total++
	}
	if out.Total > q.Offset+len(out.Entities) {
		out.Next = q.Offset + len(out.Entities)
	}
	return out, nil
}

func (j *Job) checkDay(ctx context.Context, tx pgx.Tx, now time.Time) error {
	var reads map[string]string
	if err := tx.QueryRow(ctx, "SELECT jsonb_object_agg(area,digest) FROM day_reads WHERE attempt=$1", j.attempt).Scan(&reads); err != nil {
		return err
	}
	if len(reads) == 0 {
		return nil
	}
	loc, err := time.LoadLocation(j.zone)
	if err != nil {
		return err
	}
	var visible DayPlan
	for area, digest := range reads {
		d, err := areaPlan(ctx, tx, now.In(loc), area)
		if err != nil {
			return err
		}
		current, err := d.digest()
		if err != nil {
			return err
		}
		if current != digest {
			return errNewInput
		}
		visible.Day, visible.Zone, visible.Ends = d.Day, d.Zone, d.Ends
		visible.Items = append(visible.Items, d.Items...)
	}
	j.day = &visible
	return nil
}

func dayRank(item DayItem) int {
	if item.Kind == "decision" {
		return 0
	}
	if item.Kind == "calendar" {
		return 2
	}
	switch item.Group {
	case "needs":
		return 1
	case "first":
		return 3
	case "pip":
		return 4
	default:
		return 5
	}
}
