package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Use the identical predicate when offering Undo and when executing it
// under the sync clock. No changes to unrelated expense lines are lost.
const recordCanUndo = `(r.status='current'
 AND EXISTS(SELECT FROM topics t WHERE t.id=r.topic_id AND t.state='active'
  AND (NOT r.effects ? 'cost' OR
   CASE WHEN r.effects->'cost' ? 'after' THEN EXISTS(
     SELECT FROM jsonb_array_elements(t.cost_plan->'items') line WHERE line=r.effects->'cost'->'after')
   ELSE NOT EXISTS(SELECT FROM jsonb_array_elements(t.cost_plan->'items') line
     WHERE line->>'id'=r.effects->'cost'->'before'->>'id'
     OR lower(line->>'title')=lower(r.effects->'cost'->'before'->>'title')) END))
 AND NOT EXISTS(SELECT FROM project_records pending WHERE pending.prior_id=r.id AND pending.status='review')
 AND (r.prior_id IS NULL OR EXISTS(SELECT FROM project_records old WHERE old.id=r.prior_id AND old.status='superseded'
    AND NOT EXISTS(SELECT FROM project_records collision WHERE collision.id<>r.id AND collision.status='current'
      AND collision.topic_id=r.topic_id AND collision.record_key=old.record_key)))
 AND (NOT r.effects ? 'task' OR EXISTS(SELECT FROM chat_tasks x
    WHERE x.id=(r.effects->'task'->>'id')::uuid AND x.topic_id=r.topic_id AND x.state='done'
      AND x.rev=(r.effects->'task'->>'rev')::bigint+1))
 AND (NOT r.effects ? 'commitment' OR EXISTS(SELECT FROM chat_commitments x
    WHERE x.id=(r.effects->'commitment'->>'id')::uuid AND x.topic_id=r.topic_id AND x.state='done'
      AND x.revision=(r.effects->'commitment'->>'rev')::bigint+1
      AND NOT EXISTS(SELECT FROM chat_commitments sibling WHERE sibling.topic_id=x.topic_id
        AND lower(sibling.title)=lower(x.title) AND sibling.state IN('waiting','due')))))`

func (cmd WorkChange) undoRecord(ctx context.Context, tx pgx.Tx) error {
	if !cmd.projectEdit() || cmd.Booking != nil || cmd.Restore != 0 {
		return ErrWorkInvalid
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM project_records r WHERE r.id=$1 AND r.rev=$2 AND `+recordCanUndo+`)`, cmd.Target, cmd.Rev).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrWorkChanged
	}
	c, err := readChange(ctx, tx, cmd.Target)
	if err != nil {
		return err
	}
	if h := c.Effects.Cost; h != nil {
		b, err := loadBudget(ctx, tx, c.Topic)
		if err != nil {
			return err
		}
		if h.After != nil {
			i := slices.IndexFunc(b.Items, func(e Expense) bool { return e.ID == h.After.ID })
			if i < 0 {
				return ErrWorkChanged
			}
			if h.Before != nil {
				b.Items[i] = *h.Before
			} else {
				b.Items = slices.Delete(b.Items, i, i+1)
			}
		} else if h.Before != nil {
			if slices.ContainsFunc(b.Items, func(e Expense) bool { return strings.EqualFold(e.Title, h.Before.Title) }) {
				return ErrWorkChanged
			}
			b.Items = append(b.Items, *h.Before)
		}
		if err := saveBudget(ctx, tx, c.Topic, b); err != nil {
			return err
		}
	}
	if t := c.Effects.Task; t != nil {
		if _, err := tx.Exec(ctx, `UPDATE chat_tasks SET state='open',rev=rev+1,updated_at=now() WHERE id=$1`, t.ID); err != nil {
			return err
		}
	}
	if p := c.Effects.Commitment; p != nil {
		if _, err := tx.Exec(ctx, `UPDATE chat_commitments SET state=$2,evidence='',revision=revision+1,updated_at=now() WHERE id=$1`, p.ID, p.State); err != nil {
			return err
		}
	}
	if err := c.restoreAlerts(ctx, tx); err != nil {
		return err
	}
	c.Status = "undone"
	if err := c.persist(ctx, tx); err != nil {
		return err
	}
	if c.Prior != "" {
		old, err := readChange(ctx, tx, c.Prior)
		if err != nil {
			return err
		}
		old.Status = "current"
		if err := old.persist(ctx, tx); err != nil {
			return err
		}
	}
	return reviewAfterChange(ctx, tx, c.Topic)
}

// Retire only newly created alerts. A receipt that kept the cancellation
// deadline did not take ownership of the prior reminder. Never redeliver.
func (c recordChange) restoreAlerts(ctx context.Context, tx pgx.Tx) error {
	current, err := bindings(ctx, tx, c.ID)
	if err != nil {
		return err
	}
	old, err := bindings(ctx, tx, c.Prior)
	if err != nil {
		return err
	}
	restore := c.Effects.Retired
	for _, a := range current {
		if slices.ContainsFunc(old, func(prev alertBinding) bool { return a.ID == prev.ID }) {
			continue
		}
		if err := c.retire(ctx, tx, a); err != nil {
			return err
		}
	}
	for _, a := range restore {
		if a.Due == nil || !a.Due.After(time.Now()) || !a.Cutoff.After(time.Now()) {
			continue
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_schedules SET cancelled=false,due_at=$2,rev=rev+1
   WHERE id=$1 AND rev=$3 AND cancelled AND NOT EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND scheduled_for=$2)`, a.ID, a.Due, a.Rev+1)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		if a.Kind == "alternative" {
			if _, err := tx.Exec(ctx, "UPDATE topic_monitors SET status='active',reason='' WHERE schedule_id=$1 AND status='resolved'", a.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
