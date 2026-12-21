package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func stopDiscretionary(ctx context.Context, tx pgx.Tx, includeResearch bool) error {
	rows, err := tx.Query(ctx, "SELECT s.id::text,s.rev"+activeSchedules+" AND (($1 AND (s.kind='research' OR s.document_update OR EXISTS(SELECT FROM task_plans WHERE schedule_id=s.id))) OR s.project_review OR s.stop_when<>'')", includeResearch)
	if err != nil {
		return err
	}
	type pending struct {
		ID  string
		Rev int64
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pending])
	if err != nil {
		return err
	}
	for _, sc := range items {
		if err := changeSchedule(ctx, tx, "cancel_schedule", sc.ID, sc.Rev, "", ""); err != nil {
			return err
		}
	}
	return nil
}
