package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *privateJob) daily() bool {
	return strings.HasPrefix(p.key, "morning:") || strings.HasPrefix(p.key, "evening:") || strings.HasPrefix(p.key, "daily-digest:")
}

func (s *Store) prepareEvening(ctx context.Context, tx pgx.Tx, due time.Time) (bool, error) {
	date := due.Format(time.DateOnly)
	var needed bool
	if err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND (last_evening IS NULL OR last_evening<$1::text::date)
        AND NOT EXISTS(SELECT FROM agent_jobs WHERE job_key=$2) FROM chat_automation`, date, "evening:"+date).Scan(&needed); err != nil || !needed {
		return false, err
	}
	items, err := s.eveningAgenda(ctx, tx, due)
	if err != nil || !hasBriefItems(items) {
		return false, err
	}
	return queueDaily(ctx, tx, "evening", due, items, nil)
}

// Compare against delivered rows locally. Only identifiers for still-visible
// evidence go to the model, never the text of an earlier conversation.
func dailyObjective(ctx context.Context, tx pgx.Tx, period string, at time.Time, refs []briefSource) (string, error) {
	mode, err := dayMode(ctx, tx, at)
	if err != nil {
		return "", err
	}
	var previous []string
	err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT item->>'text' FROM (
        SELECT b.content FROM chat_briefs b JOIN messages m ON m.id=b.message_id JOIN topics t ON t.id=m.topic_id
        WHERE t.is_chat AND m.erased_at IS NULL AND (b.period IN ('morning','evening') OR b.content->>'morning'='true' AND b.content->>'title' NOT LIKE 'Preview%')
        AND m.created_at>=now()-interval '48 hours' ORDER BY m.created_at DESC LIMIT 4
    ) prior CROSS JOIN LATERAL jsonb_array_elements(content->'sections') section
      CROSS JOIN LATERAL jsonb_array_elements(section->'items') item)`).Scan(&previous)
	if err != nil {
		return "", err
	}
	var seen []string
	for _, r := range refs {
		if slices.Contains(previous, r.Label) {
			seen = append(seen, r.ID)
		}
	}
	return fmt.Sprintf("Select a daily brief. Window: %s. Local date: %s. Day mode: %s. Already shown: %v.", period, at.Format("Monday 2006-01-02"), mode, seen), nil
}

func queueDaily(ctx context.Context, tx pgx.Tx, period string, due time.Time, plan, items []briefItem) (bool, error) {
	refs := morningSources(plan, items)
	objective, err := dailyObjective(ctx, tx, period, due, refs)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,kind,topic_id,objective,inputs,version,due_at,expires_at)
        SELECT $1,'morning',id,$2,$3,$4,$5,$6 FROM topics WHERE is_chat ON CONFLICT(job_key) DO NOTHING`,
		period+":"+due.Format(time.DateOnly), objective, []briefSource{}, signature(morningVersion(plan, items), objective), due, due.Add(3*time.Hour))
	return tag.RowsAffected() == 1, err
}

// Reopen eligible sources rather than trusting the labels from queue time.
// A changed agenda falls back to local delivery without another paid turn.
func (s *Store) resolveDaily(ctx context.Context, tx pgx.Tx, p *privateJob) error {
	due := p.due.In(s.schedule.zone)
	period, _, _ := strings.Cut(p.key, ":")
	var plan, items []briefItem
	var err error
	switch period {
	case "morning":
		plan, items, err = morningInputs(ctx, tx, due)
	case "evening":
		plan, err = s.eveningAgenda(ctx, tx, due)
	default:
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	refs := morningSources(plan, items)
	objective, err := dailyObjective(ctx, tx, period, due, refs)
	if err != nil {
		return err
	}
	if len(refs) == 0 || p.objective != objective || p.version != signature(morningVersion(plan, items), objective) {
		return ErrWorkChanged
	}
	p.inputs, err = json.Marshal(refs)
	return err
}

// A selection can omit routine items, never a decision, reminder, deadline,
// invitation or conflict. Deferred notifications are settled separately.
func (b briefItem) required() bool {
	switch b.kind {
	case "decision", "obligation", "deadline", "overnight", "upcoming":
		return true
	case "calendar":
		return b.calendar.canPrepare || b.calendar.conflict
	}
	return false
}

func (s *Store) dailySelection(ctx context.Context, tx pgx.Tx, period string, at time.Time, plan, items []briefItem) ([]briefItem, string, bool, error) {
	for _, b := range items {
		if !b.active || b.kind == "approval" && !b.pending {
			return plan, "", false, nil
		}
	}
	date := at.Format(time.DateOnly)
	key := period + ":" + date
	raw, err := readySummary(ctx, tx, key)
	if err != nil {
		return nil, "", false, err
	}
	var answer morningAnswer
	if raw != "" && json.Unmarshal([]byte(raw), &answer) == nil && answer.Sources != nil {
		objective, e := dailyObjective(ctx, tx, period, at, morningSources(plan, items))
		if e != nil {
			return nil, "", false, e
		}
		var valid bool
		if e = tx.QueryRow(ctx, `SELECT version=$2 AND NOT (SELECT paused OR initiative='Quiet' FROM chat_automation) FROM agent_jobs WHERE job_key=$1`, key, signature(morningVersion(plan, items), objective)).Scan(&valid); e != nil {
			return nil, "", false, e
		}
		if !valid {
			answer = morningAnswer{}
		}
	}
	if err = finishPlanner(ctx, tx, key); err != nil {
		return nil, "", false, err
	}
	if answer.Sources == nil {
		// Preserve the local agenda on provider failure. A known day off
		// still should not turn routine backlog into an interruption.
		mode, e := dayMode(ctx, tx, at)
		if e != nil {
			return nil, "", false, e
		}
		if mode == "off" || mode == "vacation" || mode == "weekend" {
			plan = slices.DeleteFunc(plan, func(v briefItem) bool { return v.kind == "progress" || v.kind == "task" && v.taskRev > 0 })
			if !hasBriefItems(plan) {
				plan = nil
			}
			return plan, "", true, nil
		}
		return plan, "", false, nil
	}
	intro := answer.Summary
	retained := plan[:0]
	for i, v := range plan {
		id := fmt.Sprintf("S%d", i+1)
		if answer.Starter != "" && len(answer.Sources) > 0 && answer.Sources[0] == id && v.taskRev > 0 {
			if _, err = tx.Exec(ctx, `INSERT INTO morning_starters(task_id,task_rev,day,body) VALUES($1,$2,$3::text::date,$4)
            ON CONFLICT(task_id) DO UPDATE SET task_rev=excluded.task_rev,day=excluded.day,body=excluded.body`, v.id, v.taskRev, date, answer.Starter); err != nil {
				return nil, "", false, err
			}
			intro = answer.Summary + "\n\nPrepared · " + v.taskTitle + "\n" + answer.Starter
			answer.Starter = ""
		}
		if v.required() || slices.Contains(answer.Sources, id) {
			retained = append(retained, v)
		}
	}
	if answer.Starter != "" {
		intro += "\n\nFor your review · Unsent\n" + answer.Starter
	}
	return retained, intro, true, nil
}
