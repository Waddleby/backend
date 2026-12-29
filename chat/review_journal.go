package chat

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Transition all selected IDs together, before any connector I/O.
func (s *Store) RecordReviews(ctx context.Context, from string, rows []ReviewRecord) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		for _, v := range rows {
			if v.Origin != "" && (from == "" || v.State == "running") {
				if err := reserveWorkflowStep(ctx, tx, v, from == ""); err != nil {
					return err
				}
			}
			if from == "" {
				if _, err := tx.Exec(ctx, "INSERT INTO gateway_receipts(id,state,payload,expires,origin) VALUES($1,$2,$3,$4,nullif($5,'')::uuid)", v.ID, v.State, v.Payload, v.Expires, v.Origin); err != nil {
					return err
				}
			} else {
				tag, err := tx.Exec(ctx, "UPDATE gateway_receipts SET state=$2,payload=$3,expires=$4 WHERE id=$1 AND state=$5 AND ($5<>'pending' OR expires>clock_timestamp() AND place=receipt_place())", v.ID, v.State, v.Payload, v.Expires, from)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return ErrWorkChanged
				}
			}
		}
		return nil
	})
}
func (s *Store) ClearReviews(ctx context.Context) error {
	// Cleanup also runs at startup, before the in-memory review coordinator
	// exists. Settle the step first so an expired ticket cannot strand the
	// topic. Never deserialize or dispatch an old argument payload.
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		// What was open in a backup may have been decided since it was made.
		// Nobody can tell, so a restored request never runs.
		restored, err := tx.Exec(ctx, "DELETE FROM gateway_receipts WHERE state IN ('pending','expired','changed') AND place<>receipt_place()")
		if err != nil {
			return false, err
		}
		if n := restored.RowsAffected(); n > 0 {
			s.Metrics.Warn("restore", fmt.Errorf("ended %d open requests of a restored backup", n))
		}
		// The owner can ask for an expired request again within a day. Only
		// then does its payload outlive the deadline.
		if _, err := tx.Exec(ctx, `UPDATE gateway_receipts r SET state='expired',expires=r.expires+interval '24 hours'
 WHERE r.state='pending' AND r.expires<=now() AND r.expires>now()-interval '24 hours' AND NOT EXISTS(SELECT FROM workflow_turns WHERE review=r.id)`); err != nil {
			return false, err
		}
		rows, err := tx.Query(ctx, `SELECT w.topic::text,wt.origin::text,wt.review::text,e.state,
 CASE WHEN r.state='pending' THEN 'expired' WHEN r.state='running' OR r.id IS NULL THEN 'unconfirmed' ELSE r.state END
 FROM workflows w JOIN workflow_turns wt ON wt.workflow=w.id AND wt.step=w.current_step
 JOIN chat_entries e ON e.message_id=wt.origin JOIN messages m ON m.id=wt.origin AND m.topic_id=w.topic
 JOIN topics t ON t.id=w.topic LEFT JOIN gateway_receipts r ON r.id=wt.review
 WHERE w.state='active' AND NOT w.held AND wt.review IS NOT NULL AND wt.outcome IS NULL
 AND t.state='active' AND t.in_workspace AND NOT e.private_input AND m.erased_at IS NULL
 AND e.state IN ('completed','failed') AND (r.id IS NULL OR r.expires<=now())
 FOR UPDATE OF w,wt`)
		if err != nil {
			return false, err
		}
		type expiredStep struct{ topicID, origin, review, state, outcome string }
		steps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (expiredStep, error) {
			var step expiredStep
			err := r.Scan(&step.topicID, &step.origin, &step.review, &step.state, &step.outcome)
			return step, err
		})
		if err != nil {
			return false, err
		}
		changed := false
		for _, step := range steps {
			item := ToolApproval{ID: step.review, Origin: step.origin, Topic: step.topicID, State: step.outcome}
			_, advanced, err := continueWorkflow(ctx, tx, step.origin, step.topicID, step.state, []ToolApproval{item})
			if err != nil {
				return false, err
			}
			changed = changed || advanced
		}
		// A claimed turn may not have settled yet. Keep only its outcome until
		// its lease is resolved, then let the next cleanup consume it.
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_receipts r WHERE r.expires<=now()
 AND NOT EXISTS(SELECT FROM gateway_receipts sibling WHERE sibling.origin=r.origin AND sibling.expires>now())
 AND NOT EXISTS(
 SELECT FROM workflow_turns wt JOIN workflows w ON w.id=wt.workflow
 WHERE wt.review=r.id AND w.state='active' AND w.current_step=wt.step AND wt.outcome IS NULL AND NOT w.held)`); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, "UPDATE gateway_receipts SET payload=''::bytea WHERE expires<=now() AND octet_length(payload)>0")
		return changed, err
	})
}
func (s *Store) LoadReviews(ctx context.Context) ([]ReviewRecord, error) {
	if err := s.ClearReviews(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT id::text,state,payload,expires,
 r.origin IS NULL OR EXISTS(SELECT FROM gateway_receipts sibling WHERE sibling.origin=r.origin AND sibling.expires<=now() AND sibling.state NOT IN ('completed','replaced'))
 FROM gateway_receipts r WHERE expires>now()`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ReviewRecord])
}
