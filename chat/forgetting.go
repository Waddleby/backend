package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// afterForgetting keeps an agent's query to what came after the boundary of a
// conversation. Both arguments are SQL expressions.
func afterForgetting(message, topic string) string {
	return "EXISTS(SELECT FROM chat_entries said WHERE said.message_id=" + message + " AND said.seq>history_floor(" + topic + "))"
}

// hideHistory moves the boundary to head and stops everything that still
// carries text from before it. Work the owner set up on purpose stays: tasks,
// reminders, promises, research and the project page. A global boundary holds
// in every topic. Some readers look only at the one of their own topic.
func hideHistory(ctx context.Context, tx pgx.Tx, book string, head int64) error {
	if _, err := tx.Exec(ctx, `UPDATE chat_memory SET context_floor=$2,hidden_at=clock_timestamp()
 WHERE chat_id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat)`, book, head); err != nil {
		return err
	}
	const scope = `(topic_id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat))`
	// A finished private report may be reopened, so retire those as well.
	rows, err := tx.Query(ctx, `SELECT id::text FROM agent_jobs WHERE kind='worker' AND parent_id IS NULL AND state<>'cancelled' AND `+scope, book)
	if err != nil {
		return err
	}
	workers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if err := cancelTrees(ctx, tx, workers); err != nil {
		return err
	}
	if err := revokeStaleJobs(ctx, tx); err != nil {
		return err
	}
	for _, query := range []string{
		// A summary must not outlive the messages it rests on.
		`DELETE FROM conversation_summaries WHERE ` + scope,
		// A follow-up written during quiet hours would arrive as a new message.
		`WITH held AS (DELETE FROM brief_items b USING chat_schedule_runs r,chat_schedules s
  WHERE b.kind='schedule' AND r.id=b.source_id AND s.id=r.schedule_id AND s.kind='followup'
  AND (b.topic_id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat)) RETURNING r.id)
 UPDATE chat_schedule_runs SET outcome='silent' WHERE outcome='deferred' AND id IN(SELECT id FROM held)`,
		`WITH dropped AS (DELETE FROM document_updates q USING chat_documents d WHERE d.id=q.document_id
  AND (d.topic_id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat)) RETURNING q.schedule_id)
 UPDATE chat_schedules SET cancelled=true,due_at=NULL,rev=rev+1 WHERE document_update AND due_at IS NOT NULL AND id IN(SELECT schedule_id FROM dropped)`,
	} {
		if _, err := tx.Exec(ctx, query, book); err != nil {
			return err
		}
	}
	return nil
}

// forgottenSince reports whether something was forgotten after this work was
// claimed. Main Chat also reads from topics. Research knows only its public
// brief, so it continues.
func (j *Job) forgottenSince(ctx context.Context, tx pgx.Tx) (forgotten bool, err error) {
	if j.research {
		return false, nil
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(max(b.hidden_at)>$2,false) FROM chat_memory b JOIN topics t ON t.id=b.chat_id
 WHERE t.is_chat OR t.id=$1 OR $3`, j.topic, j.lease, j.main).Scan(&forgotten)
	return forgotten, err
}

// dropSuggestions removes what still waits for the owner's review and rests on
// hidden messages. One tap on Confirm would write the fact back. Declining a
// single suggestion takes only those from the same messages along.
func dropSuggestions(ctx context.Context, tx pgx.Tx, book string, sources []string, declined bool) error {
	_, err := tx.Exec(ctx, `WITH hidden AS (SELECT id FROM topics WHERE id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat)),
 skills AS (DELETE FROM personal_skills p USING messages m WHERE NOT $3 AND p.state='proposed' AND m.id=p.origin AND m.topic_id IN(SELECT id FROM hidden)),
 dropped AS (DELETE FROM memory_records n WHERE n.origin='suggestion' AND (n.sources && $2::uuid[]
  OR NOT $3 AND EXISTS(SELECT FROM messages m WHERE m.id=ANY(n.sources) AND m.topic_id IN(SELECT id FROM hidden))) RETURNING n.book)
 UPDATE chat_memory SET version=version+1 WHERE chat_id<>$1 AND chat_id IN(SELECT book FROM dropped)`, book, sources, declined)
	return err
}
