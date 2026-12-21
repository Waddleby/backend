package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A learned preference changes ordering or timing. It cannot enable a
// connector, schedule a new routine, suppress a critical alert or approve work.
type Adaptation struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Kind string `json:"kind"`
}

const visibleAdaptations = `(SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'kind',kind,'text',explanation) ORDER BY changed_at DESC),'[]')
 FROM (SELECT * FROM adaptations a WHERE NOT pinned AND (connector='' OR EXISTS(SELECT FROM connector_accounts c WHERE c.id=a.connector AND c.account=a.principal AND c.seen_at>now()-interval '60 seconds')) ORDER BY changed_at DESC LIMIT 12) changes)`

func alignBriefs(ctx context.Context, tx pgx.Tx, local time.Time, days []string, start, end string) error {
	if local.Location() == nil {
		return ErrWorkInvalid
	}
	rows, err := tx.Query(ctx, `SELECT id::text,anchor,planner,coalesce((delivered_at AT TIME ZONE $1)::date=$2::date,false)
 FROM brief_plans WHERE anchor<>'' AND trigger_kind='schedule' AND (at_local<>CASE WHEN anchor='start' THEN $3 ELSE $4 END OR days<>$5)`, local.Location().String(), local.Format(time.DateOnly), start, end, days)
	if err != nil {
		return err
	}
	type plan struct {
		ID, Anchor, Planner string
		Sent                bool
	}
	plans, err := pgx.CollectRows(rows, pgx.RowToStructByPos[plan])
	if err != nil {
		return err
	}
	for _, p := range plans {
		at := start
		if p.Anchor == "end" {
			at = end
		}
		next := nextBrief(local, at, days)
		if p.Sent && next.Format(time.DateOnly) == local.Format(time.DateOnly) {
			next = nextBrief(next.Add(time.Second), at, days)
		}
		if err := finishPlanner(ctx, tx, p.Planner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE brief_plans SET days=$2,at_local=$3,next_at=CASE WHEN next_at IS NULL THEN NULL ELSE $4::timestamptz END,rev=rev+1,planner='',check_after=NULL WHERE id=$1`, p.ID, days, at, next); err != nil {
			return err
		}
	}
	return nil
}

func rememberChange(ctx context.Context, tx pgx.Tx, kind, why string, old any) error {
	_, err := tx.Exec(ctx, `INSERT INTO adaptations(kind,explanation,previous) VALUES($1,$2,$3)
 ON CONFLICT(kind,connector,principal,subject) DO UPDATE SET id=gen_random_uuid(),previous=excluded.previous,explanation=excluded.explanation,changed_at=now()`, kind, why, old)
	return err
}

func undoLearning(ctx context.Context, tx pgx.Tx, id string, policy SchedulePolicy) error {
	var kind string
	var prior struct {
		Days  []string `json:"days"`
		Start string   `json:"start"`
		End   string   `json:"end"`
		Lead  int      `json:"lead"`
	}
	err := tx.QueryRow(ctx, `UPDATE adaptations SET positive=false,pinned=true WHERE id=$1 AND NOT pinned RETURNING kind,previous`, id).Scan(&kind, &prior)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	switch kind {
	case "hours":
		if _, err := tx.Exec(ctx, `UPDATE attention_settings SET days=$1,starts=$2,ends=$3,hours_set=true,rev=rev+1`, prior.Days, prior.Start, prior.End); err != nil {
			return err
		}
		return alignBriefs(ctx, tx, policy.now().In(policy.zone), prior.Days, prior.Start, prior.End)
	case "meeting":
		_, err = tx.Exec(ctx, `UPDATE attention_settings SET lead_minutes=$1,lead_fixed=true,rev=rev+1`, prior.Lead)
	default:
		_, err = tx.Exec(ctx, "UPDATE attention_settings SET rev=rev+1")
	}
	return err
}

// Use repeated owner activity in confirmed work conversations as evidence.
// Read dates and times only, excluding erased, private and automated turns.
func conversationWindow(ctx context.Context, tx pgx.Tx, local time.Time) (*WorkPattern, error) {
	rows, err := tx.Query(ctx, `SELECT m.created_at FROM chat_entries e JOIN messages m ON m.id=e.message_id JOIN topics t ON t.id=m.topic_id
 WHERE m.author='owner' AND m.erased_at IS NULL AND NOT e.private_input AND t.context_state='confirmed' AND t.context_area='work'
 AND t.codex_visible AND t.in_workspace AND t.state='active' AND m.created_at>=$1 AND m.created_at<$2
 ORDER BY m.created_at DESC LIMIT 500`, local.AddDate(0, 0, -28), local)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []appointment
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		events = append(events, appointment{start: at, end: at.Add(time.Minute), busy: true})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return workingWindow(local.AddDate(0, 0, -28), events), nil
}

func (s *Store) adapt(ctx context.Context, now time.Time) error {
	var enabled bool
	if err := s.db.QueryRow(ctx, `SELECT learn AND NOT paused AND initiative<>'Quiet' AND identity_rev>0 FROM attention_settings CROSS JOIN chat_automation`).Scan(&enabled); err != nil || !enabled {
		return err
	}
	local := now.In(s.schedule.zone)
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var cfg Attention
		var fixed bool
		if err := tx.QueryRow(ctx, "SELECT "+attentionJSON+",lead_fixed FROM attention_settings").Scan(&cfg, &fixed); err != nil {
			return false, err
		}
		changed := false
		if !cfg.HoursSet {
			pattern, err := conversationWindow(ctx, tx, local)
			if err != nil {
				return false, err
			}
			source := "your activity in work conversations"
			if pattern == nil {
				pattern, err = calendarPattern(ctx, tx, local)
				source = "your work calendar"
			}
			if err != nil {
				return false, err
			}
			if pattern != nil {
				// Round observed boundaries outward. Ignore small shifts and do not
				// learn a narrower week from a single unusually quiet stretch.
				pattern.Start = pattern.Start[:3] + "00"
				if pattern.End[3:] != "00" {
					end, _ := time.Parse("15:04", pattern.End)
					if end.Hour() < 23 {
						pattern.End = end.Add(time.Hour).Format("15") + ":00"
					}
				}
				if pattern.Start < pattern.End && (cfg.Start != pattern.Start || cfg.End != pattern.End || !slices.Equal(pattern.Days, cfg.Days)) {
					reason := fmt.Sprintf("I’m using %s–%s on %s based on %d days of %s. Briefs tied to your workday follow these hours.", pattern.Start, pattern.End, strings.Join(pattern.Days, ", "), pattern.Samples, source)
					old := map[string]any{"days": cfg.Days, "start": cfg.Start, "end": cfg.End}
					if err := rememberChange(ctx, tx, "hours", reason, old); err != nil {
						return false, err
					}
					if _, err := tx.Exec(ctx, `UPDATE attention_settings SET days=$1,starts=$2,ends=$3,rev=rev+1`, pattern.Days, pattern.Start, pattern.End); err != nil {
						return false, err
					}
					if err := alignBriefs(ctx, tx, local, pattern.Days, pattern.Start, pattern.End); err != nil {
						return false, err
					}
					changed = true
				}
			}
		}
		if !fixed && cfg.Lead == 15 {
			var count int
			err := tx.QueryRow(ctx, `SELECT count(*) FROM `+calendarResources+` WHERE account_area='work' AND (observation->'meeting'->>'guests')::int>=4 AND EXISTS(SELECT FROM brief_plans WHERE trigger_kind='meeting' AND next_at IS NOT NULL)`).Scan(&count)
			if err != nil {
				return false, err
			}
			if count >= 3 {
				if err := rememberChange(ctx, tx, "meeting", fmt.Sprintf("Your work calendar has %d meetings with four or more guests. I moved meeting briefs from 15 to 30 minutes ahead to leave more prep time.", count), map[string]int{"lead": 15}); err != nil {
					return false, err
				}
				if _, err = tx.Exec(ctx, "UPDATE attention_settings SET lead_minutes=30,rev=rev+1"); err != nil {
					return false, err
				}
				changed = true
			}
		}
		count, err := learnPeople(ctx, tx, now)
		if err != nil {
			return false, err
		}
		if count > 0 {
			_, err = tx.Exec(ctx, "UPDATE attention_settings SET rev=rev+1")
		}
		return changed || count > 0, err
	})
}

// High-volume incoming mail by itself says nothing about who matters.
// Count distinct days of positive owner feedback or approved, completed mail.
func learnPeople(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `WITH signals AS (
 SELECT connector,account,lower(substr(subject,6)) person,rated_at stamp FROM delivery_feedback
 WHERE rating='helpful' AND subject LIKE 'from:%' AND rated_at>=$1
 UNION ALL
 SELECT w.connector,w.account,lower(r.proposal->>'destination'),w.changed_at
 FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id
 WHERE w.state='completed' AND r.proposal->>'operation'='create_email' AND w.changed_at>=$1
 ), recurring AS (
 SELECT s.connector,s.account,s.person,count(DISTINCT s.stamp::date) n FROM signals s
 JOIN connector_accounts a ON a.id=s.connector AND a.account=s.account
 WHERE s.person LIKE '%@%' AND char_length(s.person)<=160 AND a.seen_at>now()-interval '60 seconds'
 AND NOT EXISTS(SELECT FROM notification_preferences p WHERE p.connector=s.connector AND p.account=s.account AND lower(p.subject)='from:'||s.person AND p.choice IN ('less','quiet','mute'))
 AND NOT EXISTS(SELECT FROM adaptations p WHERE p.kind='priority' AND p.connector='' AND p.subject=s.person)
 GROUP BY s.connector,s.account,s.person HAVING count(DISTINCT s.stamp::date)>=3
 )
 INSERT INTO adaptations(kind,connector,principal,subject,explanation)
 SELECT 'priority',connector,account,person,'I’m giving '||person||' closer review because you approved replies or marked their updates helpful on '||n||' different days.' FROM recurring
 ON CONFLICT(kind,connector,principal,subject) DO NOTHING`, now.AddDate(0, 0, -30))
	return tag.RowsAffected(), err
}
