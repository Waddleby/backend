package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A refreshed comparison or a rewritten scenario supersedes its old
// interpretation. Only a new explicit link may resolve a task.
func clearDecision(ctx context.Context, tx pgx.Tx, topic, subject string) error {
	_, err := tx.Exec(ctx, "UPDATE chat_tasks SET decision_id=NULL,decision_rev=NULL WHERE topic_id=$1 AND decision_id=$2", topic, subject)
	return err
}

// Only a trusted speaker may associate a decision task with an internal
// choice. Keep the captured revision so edits invalidate the association.
func bindDecision(ctx context.Context, tx pgx.Tx, topic, subject, task string, rev int64) error {
	if task == "" || subject == "" {
		return nil
	}
	if rev <= 0 {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_tasks SET decision_id=$1,decision_rev=rev
    WHERE id=$2 AND topic_id=$3 AND state='open' AND rev=$4 AND codex_visible`, subject, task, topic, rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (h *choiceHistory) adjustWork(ctx context.Context, tx pgx.Tx, topic string, b Budget, title, label, subject, source string) error {
	first, last := h.Budget.Start, h.Budget.End
	if first == "" && b.Start != "" {
		l, _, err := loadLimits(ctx, tx, topic)
		if err != nil {
			return err
		}
		first, last = l.Start, l.End
	}
	oldDates := func(s string) bool {
		return b.Start != "" && (first != "" && first != b.Start && strings.Contains(s, first) || last != "" && last != b.End && strings.Contains(s, last))
	}
	rows, err := tx.Query(ctx, `SELECT t.id::text,t.rev,t.status,t.title,coalesce(p.review,false),coalesce(p.mode,''),coalesce(p.detail,''),coalesce(r.ready,true),coalesce(t.decision_id=nullif($2,'')::uuid AND t.rev=t.decision_rev,false)
 FROM chat_tasks t LEFT JOIN task_plans p ON t.id=p.task_id LEFT JOIN plan_readiness r ON t.id=r.task_id
 WHERE t.topic_id=$1 AND t.codex_visible AND t.state='open'`, topic, subject)
	if err != nil {
		return err
	}
	type item struct {
		id            string
		rev           int64
		status, name  string
		review        bool
		mode, detail  string
		ready, linked bool
	}
	tasks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (item, error) {
		var v item
		err := r.Scan(&v.id, &v.rev, &v.status, &v.name, &v.review, &v.mode, &v.detail, &v.ready, &v.linked)
		return v, err
	})
	if err != nil {
		return err
	}
	var complete []string
	for _, v := range tasks {
		done := v.linked && v.ready && !v.review && (v.mode == "" || v.mode == "manual")
		stale := oldDates(v.name + " " + v.detail)
		if !done && !stale {
			continue
		}
		if done {
			complete = append(complete, v.id)
		}
		h.Tasks = append(h.Tasks, taskChange{ID: v.id, Rev: v.rev, Status: v.status, Review: v.review})
		if !done && v.mode != "" {
			if err = stopStep(ctx, tx, v.id); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE task_plans SET review=true WHERE task_id=$1", v.id); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE chat_tasks SET state=CASE WHEN $2 THEN 'done' ELSE 'open' END,
   status=CASE WHEN $2 THEN left($3,240) ELSE 'Review dates after the latest decision' END,
   rev=rev+1,updated_at=now() WHERE id=$1`, v.id, done, label)
		if err != nil {
			return err
		}
	}
	rows, err = tx.Query(ctx, `SELECT m.schedule_id::text,m.rev,m.due_at,m.reason,m.title,m.detail,coalesce(m.task_id::text,''),
 EXISTS(SELECT FROM monitor_readings r WHERE r.schedule_id=m.schedule_id AND r.definition=m.definition
       AND r.observed_at=m.last_checked AND r.source=$2 AND $2<>'')
 FROM current_monitors m WHERE m.topic_id=$1 AND m.status='active' AND m.ends_at>now()`, topic, source)
	if err != nil {
		return err
	}
	type check struct {
		prior              monitorSnapshot
		name, detail, task string
		linked             bool
	}
	checks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (check, error) {
		var v check
		err := r.Scan(&v.prior.ID, &v.prior.Rev, &v.prior.Due, &v.prior.Reason, &v.name, &v.detail, &v.task, &v.linked)
		return v, err
	})
	if err != nil {
		return err
	}
	for _, m := range checks {
		if !m.linked && !slices.Contains(complete, m.task) && !strings.EqualFold(m.name, title) && !oldDates(m.detail) {
			continue
		}
		if err = controlMonitor(ctx, tx, m.prior.ID, m.prior.Rev, "pause", ""); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE topic_monitors SET reason='decision' WHERE schedule_id=$1", m.prior.ID); err != nil {
			return err
		}
		h.Monitors = append(h.Monitors, m.prior)
	}
	return nil
}

// A generated decision note is kept separate from the source text.
// Freeze, document history and the current owner's edits all survive.
func (h *choiceHistory) noteDocuments(ctx context.Context, tx pgx.Tx, topic, label string) error {
	rows, err := tx.Query(ctx, `WITH previous AS (
 INSERT INTO document_history(document_id,rev,title,content_key,message_id,saved_at,source_kind,source_id,outdated,decision)
 SELECT d.id,d.rev,d.title,d.content_key,d.message_id,coalesce(d.updated_at,d.created_at),d.source_kind,d.source_id,d.outdated,d.decision
 FROM chat_documents d WHERE d.topic_id=$1 AND d.following AND d.source_kind<>'research'
 AND NOT EXISTS(SELECT FROM research_editions r WHERE r.document_id=d.id)
 RETURNING document_id)
 UPDATE chat_documents d SET decision=$2,rev=d.rev+1,updated_at=now()
 FROM previous v WHERE d.id=v.document_id RETURNING d.id::text,d.rev-1`, topic, label)
	if err != nil {
		return err
	}
	h.Documents, err = pgx.CollectRows(rows, pgx.RowToStructByPos[revisionRef])
	if err != nil {
		return err
	}
	return alignEditQueue(ctx, tx, topic)
}

func alignEditQueue(ctx context.Context, tx pgx.Tx, topic string) error {
	_, err := tx.Exec(ctx, `UPDATE document_updates q SET revision=d.rev FROM chat_documents d
 WHERE d.id=q.document_id AND d.topic_id=$1 AND q.revision=d.rev-1 AND d.following`, topic)
	return err
}

func (h choiceHistory) restoreWork(ctx context.Context, tx pgx.Tx, topic string) error {
	for _, v := range h.Tasks {
		tag, err := tx.Exec(ctx, `UPDATE chat_tasks SET status=$4,state='open',rev=rev+1,updated_at=now(),
 decision_rev=CASE WHEN decision_rev=rev-1 THEN rev+1 ELSE decision_rev END
 WHERE id=$1 AND topic_id=$2 AND rev=$3`, v.ID, topic, v.Rev+1, v.Status)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		if _, err = tx.Exec(ctx, "UPDATE task_plans SET review=$2 WHERE task_id=$1", v.ID, v.Review); err != nil {
			return err
		}
	}
	for _, m := range h.Monitors {
		tag, err := tx.Exec(ctx, `UPDATE topic_monitors SET status='active',reason=$3
   WHERE schedule_id=$1 AND topic_id=$2 AND status='paused' AND ends_at>now()`, m.ID, topic, m.Reason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		// Never replay an already reserved occurrence.
		due := m.Due
		if due == nil {
			due = new(time.Now().Add(24 * time.Hour))
		}
		tag, err = tx.Exec(ctx, `UPDATE chat_schedules SET due_at=$3,rev=rev+1 WHERE id=$1 AND rev=$2 AND NOT cancelled`, m.ID, m.Rev+1, due)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	}
	for _, v := range h.Documents {
		tag, err := tx.Exec(ctx, `WITH saved AS (
   INSERT INTO document_history(document_id,rev,title,content_key,message_id,saved_at,source_kind,source_id,outdated,decision)
    SELECT id,rev,title,content_key,message_id,coalesce(updated_at,created_at),source_kind,source_id,outdated,decision
    FROM chat_documents WHERE id=$1 AND topic_id=$2 AND rev=$3::bigint+1 AND following
    RETURNING document_id)
   UPDATE chat_documents d SET decision=h.decision,rev=d.rev+1,updated_at=now()
   FROM document_history h JOIN saved s ON s.document_id=h.document_id
   WHERE d.id=s.document_id AND h.rev=$3`, v.ID, topic, v.Rev)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	}
	return alignEditQueue(ctx, tx, topic)
}
