package chat

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Main Chat only. Reuse the project reviewer's dated evidence, excluding
// transcripts and raw connector records. An overlap is a question, not
// permission to change either project.
func projectSignals(ctx context.Context, tx pgx.Tx, local time.Time, area string) ([]string, error) {
	var w Workspace
	err := tx.QueryRow(ctx, `SELECT `+dateRows+`, (SELECT jsonb_agg(jsonb_build_object(
 'id',t.id,'title',t.name,'budget',t.cost_plan,'limits',t.project_limits) ORDER BY t.id)
 FROM topics t WHERE t.in_workspace AND t.codex_visible AND NOT t.is_chat AND t.state='active' AND ($1='' OR t.context_state='confirmed' AND t.context_area=$1) AND attention_allowed(topic_area(t.id),$2::text::timestamp,false)),
 `+visibleScenarios+`,`+workspaceCommitments, area, wall(local)).Scan(&w.dates, &w.Topics, &w.Scenarios, &w.Commitments)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, t := range w.Topics {
		allowed[t.ID] = true
	}
	w.dates = slices.DeleteFunc(w.dates, func(d projectDate) bool { return !allowed[d.Topic] })
	w.Scenarios = slices.DeleteFunc(w.Scenarios, func(s ProjectScenario) bool { return !allowed[s.Topic] })
	w.Commitments = slices.DeleteFunc(w.Commitments, func(c Commitment) bool { return !allowed[c.Topic] })
	return w.crossProject(local), nil
}

func (w *Workspace) crossProject(now time.Time) []string {
	w.Initiative = "Proactive"
	var lines []string
	for _, t := range w.Topics {
		if t.Archived {
			continue
		}
		for _, d := range w.dependencies(t, now) {
			if d.Related != "" && d.Related != t.ID && !slices.Contains(lines, d.Text) {
				lines = append(lines, d.Text)
			}
			if len(lines) == 4 {
				return lines
			}
		}
	}
	// Combine only unpaid commitments on overlapping project windows, in the
	// same currency. Their projects need not share a budget.
	for i, a := range w.Topics {
		if a.Archived || a.Budget == nil || a.Limits == nil || a.Limits.Start == "" || a.Limits.End < now.Format(time.DateOnly) {
			continue
		}
		for _, b := range w.Topics[i+1:] {
			if b.Archived || b.Budget == nil || b.Limits == nil || b.Limits.Start == "" || b.Limits.End < now.Format(time.DateOnly) || a.Limits.End < b.Limits.Start || b.Limits.End < a.Limits.Start {
				continue
			}
			for currency, x := range a.Budget.amounts() {
				y := b.Budget.amounts()[currency]
				if y == nil || x.committed.Sign() <= 0 || y.committed.Sign() <= 0 {
					continue
				}
				total := money(new(big.Int).Add(&x.committed, &y.committed))
				lines = append(lines, fmt.Sprintf("%s and %s have %s %s in recorded commitments together. Check payment dates before committing more.", a.Title, b.Title, currency, total))
			}
		}
	}
	if len(lines) > 4 {
		slices.Sort(lines)
		lines = lines[:4]
	}
	return lines
}
