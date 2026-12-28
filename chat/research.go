package chat

import (
	"context"
	"strings"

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

// researchSummary is what later turns get of a report, which answers first and
// then explains. The clients show the same part in the conversation.
func researchSummary(body string) string {
	const limit = 900
	if len(body) <= limit {
		return body
	}
	var lines []string
	for line := range strings.Lines(body) {
		plain := strings.TrimSpace(line)
		link := strings.HasPrefix(plain, "https://") && !strings.ContainsAny(plain, " \t")
		if !link && !strings.HasPrefix(plain, "|") {
			lines = append(lines, plain)
		}
	}
	var b strings.Builder
	for part := range strings.SplitSeq(strings.Join(lines, "\n"), "\n\n") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(part)
		// A title or a greeting alone is no answer.
		if b.Len() >= 80 {
			break
		}
	}
	return clipBytes(b.String(), limit)
}
