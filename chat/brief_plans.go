package chat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

type BriefPlan struct {
	Morning      bool       `json:"morning,omitzero"`
	Area         string     `json:"area,omitempty"`
	Trigger      string     `json:"trigger"`
	Condition    string     `json:"condition,omitempty"`
	Focus        string     `json:"focus,omitempty"`
	Delivery     string     `json:"delivery"`
	LastCheck    *time.Time `json:"lastCheck,omitempty"`
	LastDelivery *time.Time `json:"lastDelivery,omitempty"`
	Outcome      string     `json:"outcome,omitempty"`
	ID           string     `json:"id"`
	Rev          int64      `json:"rev"`
	Topic        string     `json:"topicId"`
	Title        string     `json:"title"`
	At           string     `json:"at"`
	Days         []string   `json:"days"`
	Sections     []string   `json:"sections"`
	Window       string     `json:"window"`
	Next         *time.Time `json:"nextAt,omitempty"`
}

const planJSON = `jsonb_strip_nulls(jsonb_build_object('morning',b.morning,'id',b.id,'topicId',b.topic_id,'rev',b.rev,'title',b.title,'at',b.at_local,
 'area',nullif(b.area,''),'days',b.days,'sections',b.sections,'window',CASE WHEN b.tomorrow THEN 'tomorrow' ELSE 'today' END,'trigger',b.trigger_kind,'condition',b.gate,'focus',b.focus,'delivery',b.delivery,'lastCheck',date_trunc('second',b.reviewed_at),'lastDelivery',date_trunc('second',b.delivered_at),'outcome',b.outcome,'nextAt',date_trunc('second',b.next_at)))`
const briefPlans = `(SELECT jsonb_agg(` + planJSON + ` ORDER BY b.next_at,b.title,b.id)
 FROM brief_plans b JOIN topics t ON t.id=b.topic_id WHERE t.state='active')`

func findBriefs(ctx context.Context, tx pgx.Tx, topic, term string, offset int) (turn.SnapshotPage, error) {
	rows, err := tx.Query(ctx, `SELECT title, next_at IS NULL, (`+planJSON+`)::text
 FROM brief_plans b WHERE topic_id=$1 AND strpos(lower(title),lower($2))>0 ORDER BY lower(title),id LIMIT 11 OFFSET $3`, topic, term, offset)
	if err != nil {
		return turn.SnapshotPage{}, err
	}
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (turn.ContextHit, error) {
		h := turn.ContextHit{Kind: "brief", Status: "scheduled"}
		var paused bool
		err := row.Scan(&h.Title, &paused, &h.Excerpt)
		if paused {
			h.Status = "paused"
		}
		return h, err
	})
	page := turn.SnapshotPage{Hits: hits}
	if len(hits) > 10 {
		page.Hits = hits[:10]
		page.Next = offset + 10
	}
	return page, err
}

// Rebuild each local date so a repeated hour cannot trigger a second copy.
// Skip a missing wall time instead of publishing on a different day.
func nextBrief(local time.Time, at string, days []string) time.Time {
	clock, _ := time.Parse("15:04", at)
	date := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	for ; ; date = date.AddDate(0, 0, 1) {
		if !slices.Contains(days, strings.ToLower(date.Format("Mon"))) {
			continue
		}
		candidate := time.Date(date.Year(), date.Month(), date.Day(), clock.Hour(), clock.Minute(), 0, 0, local.Location())
		if candidate.After(local) && candidate.Day() == date.Day() && candidate.Format("15:04") == at {
			return candidate
		}
	}
}

// Native commands and owner turns take the same sync lock before editing.
func changeBrief(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, topic string, b agenttools.Brief) error {
	if !b.Valid() {
		return ErrWorkInvalid
	}
	b = routineSpec(b)
	local := policy.now().In(policy.zone)
	if b.ID != "" {
		var key string
		err := tx.QueryRow(ctx, "SELECT planner FROM brief_plans WHERE id=$1 AND rev=$2 AND ($3='' OR topic_id::text=$3)", b.ID, b.Rev, topic).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		if err := finishPlanner(ctx, tx, key); err != nil {
			return err
		}
	}
	b.Delivery = cmp.Or(b.Delivery, "changes")
	if b.Action == "create" || b.Action == "update" {
		var main bool
		if err := tx.QueryRow(ctx, "SELECT is_chat FROM topics WHERE id=$1 AND state='active'", topic).Scan(&main); err != nil {
			return err
		}
		if !main && b.Global() {
			return ErrWorkInvalid
		}
		next := routineTime(local, b.Trigger, b.At, b.Days)
		initial := []string{}
		if b.Trigger == "change" {
			snapshot, _, err := planFromSpec(topic, b).snapshot(ctx, tx, main, local, nil)
			if err != nil {
				return err
			}
			if marks, _ := snapshot.delta(nil, true); len(marks) > 0 {
				initial = marks
			}
		}
		if b.Action == "create" {
			tag, err := tx.Exec(ctx, `INSERT INTO brief_plans(id,topic_id,title,at_local,days,sections,tomorrow,next_at,focus,delivery,trigger_kind,gate,seen,area)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) ON CONFLICT DO NOTHING`, newID(), topic, b.Title, b.At, b.Days, b.Sections, b.Window == "tomorrow", next, b.Focus, b.Delivery, b.Trigger, b.Condition, initial, b.Area)
			if err == nil && tag.RowsAffected() != 1 {
				return ErrWorkChanged
			}
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE brief_plans SET anchor=CASE WHEN days IS DISTINCT FROM $5 OR at_local IS DISTINCT FROM $4 OR trigger_kind IS DISTINCT FROM $12 THEN '' ELSE anchor END,area=$15,trigger_kind=$12,gate=$13,focus=$10,delivery=$11,seen=$14,planner='',check_after=NULL,title=$3,at_local=$4,days=$5,sections=$6,tomorrow=$7,
   next_at=CASE WHEN next_at IS NOT NULL THEN $8::timestamptz END,rev=rev+1 WHERE id=$1 AND rev=$2 AND topic_id=$9`,
			b.ID, b.Rev, b.Title, b.At, b.Days, b.Sections, b.Window == "tomorrow", next, topic, b.Focus, b.Delivery, b.Trigger, b.Condition, initial, b.Area)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	var paused bool
	var days []string
	var at, trigger string
	err := tx.QueryRow(ctx, `SELECT next_at IS NULL,days,at_local,trigger_kind FROM brief_plans WHERE id=$1 AND rev=$2 AND ($3='' OR topic_id::text=$3)`, b.ID, b.Rev, topic).Scan(&paused, &days, &at, &trigger)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if b.Action == "delete" {
		_, err = tx.Exec(ctx, "DELETE FROM brief_plans WHERE id=$1", b.ID)
		return err
	}
	if paused != (b.Action == "resume") {
		return ErrWorkChanged
	}
	var next *time.Time
	if paused {
		next = new(routineTime(local, trigger, at, days))
	}
	_, err = tx.Exec(ctx, "UPDATE brief_plans SET next_at=$2,planner='',check_after=NULL,rev=rev+1 WHERE id=$1", b.ID, next)
	return err
}

const dueBrief = ` FROM brief_plans b JOIN topics t ON t.id=b.topic_id CROSS JOIN chat_automation a
 WHERE b.next_at<=$1 AND (b.check_after IS NULL OR b.check_after<=$1) AND attention_allowed(coalesce(nullif(topic_area(b.topic_id),''),b.area),$2::text::timestamp,false) AND NOT a.paused AND a.initiative<>'Quiet' AND t.state='active'
 AND (t.is_chat OR (t.in_workspace AND t.codex_visible))`

// Advance even empty digests. A restart collapses missed occurrences into
// one current snapshot, without draining any overnight connector notices.
func (s *Store) namedBrief(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	local := now.In(s.schedule.zone)
	var ready bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+dueBrief+")", now, wall(local)).Scan(&ready); err != nil || !ready {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var plan BriefPlan
		var main bool
		var seen []string
		var active string
		err := tx.QueryRow(ctx, "SELECT "+planJSON+",t.is_chat,b.seen,b.planner"+dueBrief+" ORDER BY coalesce(b.check_after,b.next_at),b.id LIMIT 1 FOR UPDATE OF b", now, wall(local)).Scan(&plan, &main, &seen, &active)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}

		brief, event, err := plan.snapshot(ctx, tx, main, local, seen)
		if err != nil {
			return false, err
		}
		brief.Morning = plan.Morning
		marks, refs := brief.delta(seen, plan.Delivery == "always")
		if plan.Trigger == "meeting" {
			marks = event
		}
		if plan.Trigger != "schedule" && active == "" && len(refs) == 0 {
			if marks == nil {
				marks = []string{}
			}
			_, err = tx.Exec(ctx, "UPDATE brief_plans SET check_after=$2,seen=$3 WHERE id=$1", plan.ID, local.Add(time.Minute), marks)
			return false, err
		}
		waiting, err := plan.interpret(ctx, tx, brief, refs, active, local)
		if err != nil || waiting {
			return false, err
		}
		if err := finishPlanner(ctx, tx, active); err != nil {
			return false, err
		}
		outcome := "delivered"
		if len(marks) == 0 {
			outcome = "empty"
		} else if len(refs) == 0 || len(brief.Sections) == 0 {
			outcome = "unchanged"
		}
		if marks == nil {
			marks = []string{}
		}
		_, err = tx.Exec(ctx, `UPDATE brief_plans SET next_at=$2,seen=$3,reviewed_at=$4,delivered_at=CASE WHEN $5='delivered' THEN $4 ELSE delivered_at END,outcome=$5,planner='',check_after=NULL WHERE id=$1`, plan.ID, routineTime(local, plan.Trigger, plan.At, plan.Days), marks, now, outcome)
		if err != nil {
			return false, err
		}
		// Add this after comparing with the last issue, so a gap that opens or
		// closes never counts as news.
		if err := plan.noteGap(ctx, tx, brief, main, local); err != nil {
			return false, err
		}
		if plan.Morning {
			brief.morningActions()
		}
		return true, postBrief(ctx, tx, plan.Topic, "custom", brief)
	})
}
