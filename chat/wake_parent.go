package chat

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

func wakeTime(value string, expires time.Time) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	now := time.Now()
	when, ok := agenttools.ScheduleTime(value, now)
	if !ok || !when.After(now) || !when.Before(expires) {
		return nil, ErrWorkInvalid
	}
	return &when, nil
}

// Claim and deliver a deferred report under the same clock lock. No extra
// inference call, notification or authority is needed to carry the message.
func releaseReport(ctx context.Context, tx pgx.Tx) (bool, error) {
	p := &privateJob{kind: "worker"}
	j := &Job{private: p}
	var text string
	var current bool
	err := tx.QueryRow(ctx, `UPDATE agent_jobs w SET state='running',claimed_at=clock_timestamp()
 WHERE id=(SELECT id FROM agent_jobs parent WHERE kind='worker' AND state='ready' AND ready_at<=now() AND expires_at>now()
 AND (review_part IS NULL OR NOT EXISTS(SELECT FROM agent_jobs c WHERE c.parent_id=parent.id AND c.state IN ('queued','running')))
 AND NOT (SELECT paused OR initiative='Quiet' FROM chat_automation) ORDER BY ready_at,id LIMIT 1)
 RETURNING id::text,topic_id::text,revision,coalesce(parent_id::text,''),result,claimed_at,coalesce(review_part,-1),
 parent_id IS NULL OR EXISTS(SELECT FROM agent_jobs a WHERE a.id=w.parent_id AND a.state='waiting'
 AND a.expires_at>now() AND a.revision=(w.inputs->>'parentRevision')::bigint)`).Scan(&j.id, &j.topic, &p.revision, &p.parent, &text, &j.lease, &p.reviewPart, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = p.active(ctx, tx, j); err != nil && !errors.Is(err, ErrWorkChanged) {
		return false, err
	}
	if !current || err != nil {
		return true, cancelTree(ctx, tx, j.id)
	}
	if p.reviewPart == 0 {
		text, err = combinedReport(ctx, tx, j.id)
		if err != nil {
			return false, err
		}
	}
	state, result, err := j.deliverReport(ctx, tx, report{Action: "wake_parent", Detail: text})
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_jobs SET state=$2,result=$3,claimed_at=NULL,inputs='{}',updated_at=now() WHERE id=$1`, j.id, state, result)
	return true, err
}
