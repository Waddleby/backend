package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Only the short update crosses the boundary. Never load the originating
// exchange into a topic, or return the research transcript to Main Chat.
type projectUpdate struct {
	Topic   string `json:"topicId"`
	Seq     int64  `json:"seq"`
	Kind    string `json:"kind"`
	Detail  string `json:"detail"`
	Outcome string `json:"outcome,omitempty"`
	Result  string `json:"result,omitempty"`
}

func projectUpdates(ctx context.Context, tx pgx.Tx, current string, before int64, topics []WorkTopic) ([]projectUpdate, error) {
	if len(topics) == 0 {
		return nil, nil
	}
	ids := make([]string, len(topics))
	for i, t := range topics {
		ids[i] = t.ID
	}
	rows, err := tx.Query(ctx, `
	 WITH updates AS (
	    SELECT n.topic_id,e.seq,'note' AS kind,m.body AS detail,'' AS outcome,'' AS result
	    FROM steering_notes n JOIN chat_entries e ON e.message_id=n.note_id
	    JOIN messages m ON m.id=n.note_id AND m.topic_id=n.topic_id
	    WHERE n.topic_id=ANY($1::uuid[]) AND m.erased_at IS NULL AND agent_sees(n.note_id)
            AND (n.topic_id<>$2 OR e.seq<$3) -- Later notes arrive via steering.
	    UNION ALL
	    SELECT s.topic_id,e.seq,'research',s.detail,
	        CASE WHEN s.cancelled THEN 'cancelled' ELSE r.outcome END,
	        CASE WHEN s.topic_id=$2 AND r.outcome='delivered' AND m.erased_at IS NULL
	             THEN coalesce(left(m.body,1800),'') ELSE '' END
	    FROM chat_schedules s JOIN chat_schedule_links l ON l.schedule_id=s.id
	    JOIN chat_entries e ON e.message_id=l.message_id
	    LEFT JOIN chat_schedule_runs r ON r.schedule_id=s.id AND r.scheduled_for=s.anchor
	    LEFT JOIN messages m ON m.id=r.message_id
	    WHERE s.topic_id=ANY($1::uuid[]) AND s.kind='research' AND s.due_at IS NULL AND NOT s.superseded AND agent_sees(l.message_id)
	        AND (s.cancelled OR r.outcome <> 'running')
	 ), ranked AS (
	    SELECT *,row_number() OVER (PARTITION BY topic_id,kind ORDER BY seq DESC) AS pos FROM updates
	 ) SELECT topic_id::text,seq,kind,detail,outcome,result FROM ranked
	   WHERE pos=1 OR (kind='note' AND pos<=4) ORDER BY seq DESC LIMIT 16`, ids, current, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[projectUpdate])
}

// Keep an ordinary topic link for clients without message navigation.
// A question in the same reply must not displace an existing forwarded note.
func linkMessage(ctx context.Context, tx pgx.Tx, source, topic, destination string) error {
	_, err := tx.Exec(ctx, `INSERT INTO chat_topic_links(message_id,topic_id,destination_id)
	SELECT $1,$2,id FROM messages WHERE id=$3 AND topic_id=$2
	ON CONFLICT(message_id,topic_id) DO UPDATE SET destination_id=excluded.destination_id
	WHERE chat_topic_links.destination_id IS NULL`, source, topic, destination)
	return err
}

// A note is an assistant entry, never a new owner turn. Checking the
// destination again prevents a concurrent rename or archive from misrouting it.
func (j *Job) forwardNote(ctx context.Context, tx pgx.Tx, source, topic, detail string, rev int64) error {
	if !j.main || !j.interactive || j.task != "" || j.scheduled {
		return ErrWorkInvalid
	}
	var valid bool
	var last, lastID string
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM topics
	    WHERE id=$1 AND work_rev=$2 AND in_workspace AND state='active'),
	    coalesce(prev.body,''),coalesce(prev.id::text,'') FROM (SELECT 1) seed LEFT JOIN LATERAL (
	        SELECT m.id,m.body FROM chat_topic_notes n
	        JOIN chat_entries e ON e.message_id=n.note_id JOIN messages m ON m.id=n.note_id
	        WHERE n.topic_id=$1 AND m.erased_at IS NULL ORDER BY e.seq DESC LIMIT 1) prev ON true`, topic, rev).Scan(&valid, &last, &lastID)
	if err != nil {
		return err
	}
	if !valid {
		return ErrWorkChanged
	}
	detail = strings.TrimSpace(detail)
	if lastID != "" && strings.EqualFold(last, detail) {
		return linkMessage(ctx, tx, source, topic, lastID)
	}
	id := newID()
	if _, err := appendMessage(ctx, tx, topic, id, detail, nil, nil); err != nil {
		return err
	}
	if err = inherit(ctx, tx, id, source); err != nil {
		return err
	}
	if err = linkMessage(ctx, tx, source, topic, id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO chat_topic_notes(note_id,source_id,topic_id) VALUES($1,$2,$3)`, id, source, topic)
	if err != nil {
		return err
	}
	return markDocuments(ctx, tx, topic, id, "note")
}

// The original stays in Main Chat. A fresh owner entry in the chosen
// conversation participates in its normal steering and retry protocol.
// The reply, link and destination input commit under the same clock lock.
func (j *Job) routeTopic(ctx context.Context, tx pgx.Tx, reply, target, excerpt string) error {
	if !j.main || j.call != "" || !j.interactive || j.task != "" || j.callback != "" || j.file != nil || j.scheduled || j.event || currentOnly(j.owner) || j.targets[target] == 0 || target == j.topic {
		return ErrWorkInvalid
	}
	text := j.owner
	if excerpt != "" {
		if !strings.Contains(text, excerpt) {
			return ErrWorkInvalid
		}
		text = excerpt
	}
	if strings.TrimSpace(text) == "" || currentOnly(text) {
		return ErrWorkInvalid
	}
	// A destination choice is a continuation on the original reply. Never
	// render the synthetic feedback prompt or treat it as owner authority.
	// A private report can also anchor a real owner follow-up. Bind that
	// handoff to the latest accepted owner row, never the report body.
	var original string
	var continuation bool
	err := tx.QueryRow(ctx, `SELECT own.body,m.author='assistant'
 FROM messages m JOIN messages own ON own.id=CASE
   WHEN m.author='owner' THEN m.id
   WHEN m.author='system' THEN (SELECT se.message_id FROM chat_entries se JOIN messages sm ON sm.id=se.message_id
     WHERE se.steered_into=m.id AND sm.author='owner' ORDER BY se.seq DESC LIMIT 1)
   ELSE m.reply_to END
 JOIN chat_entries e ON e.message_id=own.id
 WHERE m.id=$1 AND own.topic_id=$2 AND own.author='owner' AND own.erased_at IS NULL AND NOT e.private_input AND NOT e.memory_command
 AND (m.author='owner' OR (m.author='system' AND own.body=$5 AND EXISTS(SELECT FROM agent_callbacks WHERE message_id=m.id))
   OR m.author='assistant' AND EXISTS(SELECT FROM chat_requests r WHERE r.message_id=m.id
 AND r.state='answered' AND r.proposal->>'tool'='ask_feedback' AND r.task_id IS NULL))
 AND EXISTS(SELECT FROM topics t WHERE t.id=$3 AND t.work_rev=$4 AND t.in_workspace AND NOT t.is_chat AND t.state='active')`,
		j.id, j.topic, target, j.targets[target], j.owner).Scan(&original, &continuation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if continuation {
		if excerpt != "" || currentOnly(original) {
			return ErrWorkInvalid
		}
		text = original
	}
	state := "queued"
	id := newID()
	if _, err = appendMessage(ctx, tx, target, id, text, &state, nil); err != nil {
		return err
	}
	if err = inherit(ctx, tx, id, reply); err != nil {
		return err
	}
	return linkMessage(ctx, tx, reply, target, id)
}
