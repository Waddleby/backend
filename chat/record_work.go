package chat

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type workReceipt struct {
	ID    string `json:"id"`
	Rev   int64  `json:"rev"`
	Title string `json:"title"`
	State string `json:"state"`
}

// The model matches meaning. SQL enforces topic, captured version and
// readiness. A planned execution or an in-flight task is never short-cut.
func (c *recordChange) completeWork(ctx context.Context, tx pgx.Tx) error {
	r := c.Reading
	if r.State == "noted" || r.State == "cancelled" || c.Resolved.State == "cancelled" {
		return nil
	}
	if r.Task != "" {
		task := workReceipt{ID: r.Task, Rev: c.Effects.CapturedTask, State: "open"}
		err := tx.QueryRow(ctx, `UPDATE chat_tasks t SET state='done',rev=rev+1,updated_at=now()
  WHERE id=$1 AND topic_id=$2 AND rev=$3 AND state='open' AND codex_visible
  AND NOT EXISTS(SELECT FROM plan_readiness p JOIN task_plans m USING(task_id) WHERE p.task_id=t.id AND (NOT p.ready OR m.review OR p.mode<>'manual'))
  RETURNING title`, task.ID, c.Topic, task.Rev).Scan(&task.Title)
		if err == nil {
			c.Effects.Task = &task
			c.Effects.Changes = append(c.Effects.Changes, "Completed “"+task.Title+"”.")
		} else if errors.Is(err, pgx.ErrNoRows) {
			c.Effects.Changes = append(c.Effects.Changes, "The suggested task was no longer eligible. Left it unchanged.")
		} else {
			return err
		}
	}
	if r.Commitment != "" {
		item := workReceipt{ID: r.Commitment, Rev: c.Effects.CapturedCommitment}
		err := tx.QueryRow(ctx, `SELECT title,state FROM chat_commitments WHERE id=$1 AND topic_id=$2 AND revision=$3
   AND state IN ('waiting','due')`, item.ID, c.Topic, item.Rev).Scan(&item.Title, &item.State)
		if errors.Is(err, pgx.ErrNoRows) {
			c.Effects.Changes = append(c.Effects.Changes, "The expected outcome had already changed. Left it unchanged.")
		} else if err != nil {
			return err
		} else {
			if err := changeCommitment(ctx, tx, item.ID, item.Rev, "complete_commitment", ""); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE chat_commitments SET evidence=$2 WHERE id=$1", item.ID, "Verified in "+r.Title+" · "+r.State); err != nil {
				return err
			}
			c.Effects.Commitment = &item
			c.Effects.Changes = append(c.Effects.Changes, "Resolved “"+item.Title+"”.")
		}
	}
	return reviewAfterChange(ctx, tx, c.Topic)
}
