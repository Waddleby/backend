package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// What agents may use of a conversation has one definition, the SQL function
// agent_sees. Everything a turn leaves behind belongs to a message, so a query
// that puts it into a prompt asks agent_sees(message_id). TestPromptSources
// lists every part of a prompt and fails for one that nobody classified.

// inherit keeps a new message out of later prompts if it rests on hidden
// input: the answer to an old question, the report of an old worker, or a note
// that such an answer forwarded. The owner sees it as usual. Work that stays by
// the owner's decision hands on nothing: tasks, workflows and scheduled runs.
func inherit(ctx context.Context, tx pgx.Tx, message, origin string) error {
	_, err := tx.Exec(ctx, `UPDATE chat_entries SET private_input=true WHERE message_id=$1
 AND EXISTS(SELECT FROM chat_entries WHERE message_id=nullif($2,'')::uuid) AND NOT agent_sees(nullif($2,'')::uuid)
 AND NOT EXISTS(SELECT FROM chat_schedule_runs WHERE turn_id=nullif($2,'')::uuid)
 AND NOT EXISTS(SELECT FROM chat_tasks WHERE turn_id=nullif($2,'')::uuid)
 AND NOT EXISTS(SELECT FROM workflow_turns WHERE origin=nullif($2,'')::uuid)`, message, origin)
	return err
}

// restsOnHidden reports that a reply inherited the mark.
func restsOnHidden(ctx context.Context, tx pgx.Tx, reply string) (hidden bool, err error) {
	err = tx.QueryRow(ctx, "SELECT private_input FROM chat_entries WHERE message_id=$1", reply).Scan(&hidden)
	return hidden, err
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
	if err := dropSuggestions(ctx, tx, book); err != nil {
		return err
	}
	for _, query := range []string{
		// A card can be answered later. Its text stays old, and an open question
		// makes no sense without the conversation. A task keeps its question.
		`UPDATE chat_entries SET private_input=true WHERE message_id IN(SELECT message_id FROM chat_requests WHERE state='pending' AND ` + scope + `)`,
		`UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending' AND task_id IS NULL AND proposal->>'tool'='ask_feedback'
  AND coalesce(proposal->>'source','') NOT IN ('` + quietSource + `','` + searchSource + `') AND ` + scope,
		// A form that is being sent right now has to finish. Its report inherits.
		`UPDATE browser_runs SET state='stopped',waits_for='',question=NULL,form=NULL,claimed_at=NULL,step='Stopped',rev=rev+1,updated_at=now()
  WHERE state IN ('queued','running','waiting') AND waits_for<>'sending' AND asker='' AND ` + scope,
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
// hidden messages. One tap on Confirm would write the fact back.
func dropSuggestions(ctx context.Context, tx pgx.Tx, book string) error {
	_, err := tx.Exec(ctx, `WITH hidden AS (SELECT id FROM topics WHERE id=$1 OR EXISTS(SELECT FROM topics WHERE id=$1 AND is_chat)),
 skills AS (DELETE FROM personal_skills p USING messages m WHERE p.state='proposed' AND m.id=p.origin AND m.topic_id IN(SELECT id FROM hidden)),
 dropped AS (DELETE FROM memory_records n WHERE n.origin='suggestion'
  AND EXISTS(SELECT FROM messages m WHERE m.id=ANY(n.sources) AND m.topic_id IN(SELECT id FROM hidden)) RETURNING n.book)
 UPDATE chat_memory SET version=version+1 WHERE chat_id<>$1 AND chat_id IN(SELECT book FROM dropped)`, book)
	return err
}
