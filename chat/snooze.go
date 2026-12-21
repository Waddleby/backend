package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type Snooze struct {
	Kind   string    `json:"kind"`
	Target string    `json:"target"`
	Until  time.Time `json:"until"`
}

const visibleSnoozes = `(SELECT coalesce(jsonb_agg(jsonb_build_object('kind',kind,'target',target,'until',resume_at)
 ORDER BY resume_at,kind,target),'[]') FROM snoozed_attention WHERE resume_at>now())`

func (c WorkChange) snooze(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Title != "" || c.Answer != "" || c.Cooldown != "" || c.Target == "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	if c.Action == "unsnooze" {
		if c.At != "" {
			return ErrWorkInvalid
		}
		tag, err := tx.Exec(ctx, `DELETE FROM attention_snoozes WHERE kind=$1 AND target=$2 AND (SELECT head FROM sync_clock)=$3`, c.Status, c.Target, c.Rev)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	until, err := time.Parse(time.RFC3339, c.At)
	duration := time.Until(until)
	if err != nil || duration <= 0 || duration > 8*24*time.Hour {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO attention_snoozes(kind,target,basis,resume_at)
 SELECT kind,target,basis,$4 FROM pending_attention
 WHERE kind=$1 AND target=$2 AND (SELECT head FROM sync_clock)=$3
 ON CONFLICT(kind,target) DO UPDATE SET basis=excluded.basis,resume_at=excluded.resume_at`, c.Status, c.Target, c.Rev, until)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Reuse the reminder clock and push queue. Only pending requests and
// existing commitment notices can generate a fresh alert. The push worker
// still checks freshness, device settings, quiet hours and approval expiry.
func (s *Store) resumeSnoozes(ctx context.Context, now time.Time) error {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM attention_snoozes WHERE resume_at<=$1)", now).Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `WITH released AS (
 DELETE FROM attention_snoozes WHERE resume_at<=$1 RETURNING kind,target,basis
 ), alerts AS (
 INSERT INTO chat_push(request_id,message_id,device_id,kind)
 SELECT CASE WHEN p.approval THEN p.target END, CASE WHEN NOT coalesce(p.approval,false) THEN p.message_id END,
 d.id,CASE WHEN p.approval THEN 'approval' ELSE 'update' END
 FROM released r JOIN pending_attention p USING(kind,target,basis) CROSS JOIN push_devices d
 WHERE p.message_id IS NOT NULL AND NOT EXISTS(SELECT FROM brief_items WHERE source_id=p.target)
 AND (p.kind='commitment' OR EXISTS(SELECT FROM chat_requests WHERE id=p.target AND state='pending'))
 ON CONFLICT DO NOTHING)
 SELECT 1 FROM released`, now)
		return tag.RowsAffected() > 0, err
	})
}
