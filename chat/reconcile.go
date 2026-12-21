package chat

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Every decision about one reading and its consequences is made under
// the chat clock, including a later confirmation from another device.
type recordEffects struct {
	PublicSource       string         `json:"publicSource,omitempty"`
	SourceVersion      string         `json:"sourceVersion,omitempty"`
	Retired            []alertBinding `json:"retired,omitempty"`
	Cost               *recordCost    `json:"cost,omitempty"`
	Task               *workReceipt   `json:"task,omitempty"`
	Commitment         *workReceipt   `json:"commitment,omitempty"`
	NeedsCorrection    bool           `json:"needsCorrection,omitzero"`
	Duplicate          bool           `json:"duplicate,omitzero"`
	CapturedTask       int64          `json:"capturedTask,omitzero"`
	CapturedCommitment int64          `json:"capturedCommitment,omitzero"`
	BudgetRev          int64          `json:"budgetRev,omitzero"`
	Changes            []string       `json:"changes,omitempty"`
}

func readChange(ctx context.Context, tx pgx.Tx, id string) (recordChange, error) {
	var c recordChange
	err := tx.QueryRow(ctx, `SELECT r.id::text,r.topic_id::text,r.record_key,r.rev,r.status,r.reading,r.effects,
 r.source_id::text,r.question,coalesce(r.prior_id::text,''),coalesce(r.resolved,'{}'::jsonb)
 FROM project_records r JOIN messages m ON m.id=r.source_id WHERE r.id=$1 AND m.erased_at IS NULL`, id).
		Scan(&c.ID, &c.Topic, &c.Key, &c.Rev, &c.Status, &c.Reading, &c.Effects, &c.Source, &c.Question, &c.Prior, &c.Resolved)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrWorkChanged
	}
	return c, err
}

func (c recordChange) persist(ctx context.Context, tx pgx.Tx) error {
	tag, err := tx.Exec(ctx, `UPDATE project_records SET topic_id=$2,record_key=$3,rev=rev+1,status=$4,
 prior_id=nullif($5,'')::uuid,resolved=$6,question=$7,effects=$8,changed_at=clock_timestamp()
 WHERE id=$1 AND rev=$9`, c.ID, c.Topic, c.Key, c.Status, c.Prior, c.Resolved, c.Question, c.Effects, c.Rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (c recordChange) previous(ctx context.Context, tx pgx.Tx) (recordChange, error) {
	// Prefer an exact provider reference. An explicit model match is
	// advisory and cannot move a record across topics or references.
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM project_records WHERE topic_id=$1 AND status='current' AND
 (record_key=$2 OR id=nullif($3,'')::uuid OR (lower(resolved->>'title')=lower($4) AND
 (resolved->>'reference' IS NULL OR $5=''))) ORDER BY (record_key=$2) DESC,(id=nullif($3,'')::uuid) DESC,
 changed_at DESC,id LIMIT 1`, c.Topic, c.Key, c.Reading.Previous, c.Reading.Title, c.Reading.Reference).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return recordChange{}, nil
	}
	if err != nil {
		return recordChange{}, err
	}
	return readChange(ctx, tx, id)
}

func (c *recordChange) reconcile(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, confirm bool) error {
	old, err := c.previous(ctx, tx)
	if err != nil {
		return err
	}
	if confirm && old.ID != c.Prior {
		return ErrWorkChanged
	}
	c.Prior = old.ID
	incoming, prior := c.Reading, old.Resolved
	v, question := combineRecord(prior, incoming)
	if incoming.Previous != "" && incoming.Previous != old.ID {
		return ErrWorkChanged
	}
	if prior.Reference != "" && incoming.Reference != "" && !strings.EqualFold(prior.Reference, incoming.Reference) {
		// Never merge obligations with different references, even after a click.
		return ErrWorkChanged
	}
	if v.State == "cancelled" {
		v.Deadlines = nil
	}
	if old.ID == "" && (v.State == "cancelled" || v.State == "refunded" || incoming.Correction) {
		question = "No matching item was found. Save this as a separate record?"
	}
	if old.ID != "" && incoming.Reference == "" && prior.Reference != "" && incoming.Previous == "" {
		question = "Does this refer to " + prior.Title + " (" + prior.Reference + ")?"
	}
	if prior.Currency != "" && v.Currency != prior.Currency {
		// A different currency never inherits old amounts.
		v.Total, v.Paid, v.Refunded = incoming.Total, incoming.Paid, incoming.Refunded
		question = "This record uses a different currency. Check the totals against the original."
	}
	if !confirm && sameRecord(prior, v) && c.Question == "" && incoming.Task == "" && incoming.Commitment == "" {
		c.Effects.Duplicate = true
		c.Status = "dismissed"
		return c.persist(ctx, tx)
	}
	c.Resolved = v
	if v.Start != "" && v.End != "" && v.Start[:10] > v.End[:10] || len(v.Facts) > 24 || scaled(v.Paid) < scaled(v.Refunded) || v.Total != "" && scaled(v.Paid) > scaled(v.Total) {
		if confirm {
			return ErrWorkInvalid
		}
		c.Question = "These values don’t add up. Send corrected details in the project before applying."
		c.Effects.NeedsCorrection = true
		return c.persist(ctx, tx)
	}
	if !confirm {
		c.Question = cmp.Or(c.Question, question)
		if c.Question == "" {
			question, err := c.checkProject(ctx, tx)
			if err != nil {
				return err
			}
			c.Question = question
		}
	}
	var main bool
	if err := tx.QueryRow(ctx, "SELECT is_chat FROM topics WHERE id=$1", c.Topic).Scan(&main); err != nil {
		return err
	}
	if main {
		return c.persist(ctx, tx)
	}
	c.Effects.Changes = nil
	c.Effects.Cost = nil
	b, err := c.costPlan(ctx, tx, old, confirm)
	if err != nil {
		return err
	}
	if !confirm && c.Question != "" {
		return c.persist(ctx, tx)
	}
	c.Question = ""
	if c.Effects.Cost != nil {
		if err := saveBudget(ctx, tx, c.Topic, b); err != nil {
			return err
		}
		c.Effects.BudgetRev = b.Rev + 1
	}
	if err := c.completeWork(ctx, tx); err != nil {
		return err
	}
	if old.ID != "" {
		old.Status = "superseded"
		if err := old.persist(ctx, tx); err != nil {
			return err
		}
	}
	if err := c.followUp(ctx, tx, old, policy); err != nil {
		return err
	}
	c.Key = recordKey(v)
	c.Status = "current"
	// A pending question tied to a replaced version can no longer commit.
	if _, err = tx.Exec(ctx, `UPDATE project_records SET status='superseded',rev=rev+1,changed_at=clock_timestamp()
 WHERE topic_id=$1 AND status='review' AND id<>$2 AND
 ((prior_id IS NOT NULL AND prior_id=nullif($3,'')::uuid) OR record_key=$4)`, c.Topic, c.ID, c.Prior, c.Key); err != nil {
		return err
	}
	return c.persist(ctx, tx)
}

func (c recordChange) checkProject(ctx context.Context, tx pgx.Tx) (string, error) {
	v := c.Resolved
	if v.State == "cancelled" {
		return "", nil
	}
	if v.Start != "" && v.Reference != "" {
		var day string
		err := tx.QueryRow(ctx, `SELECT calendar FROM chat_booking_dates WHERE topic_id=$1 AND booking_key=$2 AND calendar<>''`, c.Topic, "event:"+v.Reference).Scan(&day)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		if day != "" && day != v.Start[:10] {
			return "Your calendar says " + readableDay(day) + " and the new source says " + readableDay(v.Start[:10]) + ". Keep the new date in this project?", nil
		}
	}
	if v.Milestone == "" {
		return "", nil
	}
	l, _, err := loadLimits(ctx, tx, c.Topic)
	if err != nil {
		return "", err
	}
	if l.Start != "" && (v.Start != "" && v.Start[:10] < l.Start || v.End != "" && v.End[:10] > l.End) {
		return "These dates extend beyond the current project dates. Keep them?", nil
	}
	return "", nil
}

func (cmd WorkChange) resolveRecord(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if cmd.fromProposal || cmd.Target == "" || cmd.Rev <= 0 || cmd.At != "" || cmd.Cooldown != "" || cmd.Answer != "" || cmd.Restore != 0 || cmd.Booking != nil ||
		(cmd.Status != "" || cmd.Title != "") && cmd.Action != "file_record" {
		return ErrWorkInvalid
	}
	c, err := readChange(ctx, tx, cmd.Target)
	if err != nil {
		return err
	}
	if c.Status != "review" || c.Rev != cmd.Rev {
		return ErrWorkChanged
	}
	if err := activeTopic(ctx, tx, c.Topic); err != nil {
		return err
	}
	switch cmd.Action {
	case "dismiss_record":
		c.Status = "dismissed"
		return c.persist(ctx, tx)
	case "file_record":
		if cmd.Title != "" {
			if cmd.Status != "" || c.Topic != cmd.ChatID {
				return ErrWorkInvalid
			}
			create := WorkChange{Action: "create_topic", CommandID: cmd.CommandID, ChatID: cmd.ChatID, Title: cmd.Title}
			if err := create.execute(ctx, tx); err != nil {
				return err
			}
			cmd.Status = cmd.CommandID
		}
		if c.Topic != cmd.ChatID || !ValidID(cmd.Status) || cmd.Status == cmd.ChatID {
			return ErrWorkInvalid
		}
		if err := activeTopic(ctx, tx, cmd.Status); err != nil {
			return err
		}
		c.Topic = cmd.Status
		if _, err := tx.Exec(ctx, `INSERT INTO chat_topic_links(message_id,topic_id)
             SELECT reply_id,$2 FROM project_records WHERE id=$1 ON CONFLICT DO NOTHING`, c.ID, c.Topic); err != nil {
			return err
		}
		c.Question = c.Reading.Question
		var clipped bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_files WHERE id=$1 AND clipped)`, c.Source).Scan(&clipped); err != nil {
			return err
		}
		if clipped || !c.Reading.Supported() {
			c.Question = cmp.Or(c.Question, "Check these details against the original before applying.")
		}
		return c.reconcile(ctx, tx, policy, false)
	case "refresh_record":
		if c.Topic == cmd.ChatID || c.Effects.Cost == nil {
			return ErrWorkInvalid
		}
		// Keep the question open while computing a new before/after against
		// owner edits. A later explicit answer names this fresh revision.
		c.Question = "The budget changed. Use these revised amounts?"
		return c.reconcile(ctx, tx, policy, false)
	case "confirm_record":
		if c.Topic == cmd.ChatID || c.Effects.NeedsCorrection {
			return ErrWorkInvalid
		}
		return c.reconcile(ctx, tx, policy, true)
	}
	return ErrWorkInvalid
}
