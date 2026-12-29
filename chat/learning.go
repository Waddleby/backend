package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

// The inspector joins IDs against the current Main Chat snapshot. Never put
// examples, old revisions, topic text or connector credentials in the log.
type Learning struct {
	ID          string    `json:"id"`
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Note        string    `json:"noteId,omitempty"`
	Skill       string    `json:"skillId,omitempty"`
	Explanation string    `json:"explanation,omitempty"`
}

const learningRows = `(SELECT jsonb_agg(jsonb_build_object('id',id,'at',date_trunc('second',at),'kind',kind,
 'noteId',note_id,'skillId',skill,'explanation',explanation) ORDER BY at DESC,id) FROM (
 SELECT e.id,e.at,e.kind,n.id note_id,e.skill,'' explanation FROM learning_events e
 LEFT JOIN memory_records n ON e.note=n.ref
 WHERE n.expires_at IS NULL OR n.expires_at>now()
 UNION ALL SELECT id,changed_at,kind,NULL,NULL,explanation FROM adaptations
 WHERE NOT pinned AND connector='' AND explanation<>''
 ORDER BY at DESC,id LIMIT 100) changes)`

// Propose text only. Dreamer cannot enable a procedure or extend a grant.
func (j *Job) dreamProcedure(ctx context.Context, tx pgx.Tx, title, body, source string) error {
	title, body = agenttools.OneLine(title), agenttools.Paragraphs(body)
	if !agenttools.Text(title, 64) || !agenttools.Lines(body, 512) {
		return nil
	}
	key, err := content.Skill.Put(ctx, tx, markdown(title, body))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO personal_skills(topic_id,origin,title,content_key)
 SELECT id,$1,$2,$3 FROM topics t WHERE is_chat AND state='active'
 AND (SELECT count(*) FROM personal_skills WHERE topic_id=t.id)<12
 AND NOT EXISTS(SELECT FROM personal_skills WHERE topic_id=t.id AND state='proposed')
 ON CONFLICT DO NOTHING`, source, title, key)
	return err
}

// Approved episodes are historical context, never general instructions.
// Rank the bounded notebook in memory using the same tokenizer as search.
func (j *Job) episodes(ctx context.Context, tx pgx.Tx, remaining, slots int) ([]profileEntry, error) {
	if slots <= 0 || remaining <= 0 || !j.main || !j.interactive || j.callback != "" || currentOnly(j.owner) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT ref::text,content_key,to_char(recalled_at AT TIME ZONE 'UTC','YYYY-MM-DD')
 FROM memory_records WHERE book=$1 AND lesson='episode' AND origin='owner' AND NOT disputed
 AND area='' AND after_seq<$2 AND recalled_at IS NOT NULL AND (expires_at IS NULL OR expires_at>now())
 ORDER BY recalled_at DESC,ref LIMIT 32`, j.topic, j.seq)
	if err != nil {
		return nil, err
	}
	type episode struct{ ref, body, day string }
	var events []episode
	var texts []string
	defer rows.Close()
	for rows.Next() {
		var e episode
		if err := rows.Scan(&e.ref, &e.body, &e.day); err != nil {
			return nil, err
		}
		if err := content.Memory.Load(&e.body); err != nil {
			return nil, err
		}
		events = append(events, e)
		texts = append(texts, e.body)
	}
	if err := rows.Err(); err != nil || len(events) == 0 {
		return nil, err
	}
	var hits []int
	err = tx.QueryRow(ctx, `WITH words AS (SELECT unnest(tsvector_to_array(to_tsvector('english',$1))) w)
 SELECT ARRAY(SELECT i FROM unnest($2::text[]) WITH ORDINALITY AS e(body,i)
 CROSS JOIN words WHERE length(w)>2 AND w=ANY(tsvector_to_array(to_tsvector('english',body)))
 GROUP BY i ORDER BY count(*) DESC,i LIMIT 2)`, j.owner, texts).Scan(&hits)
	if err != nil {
		return nil, err
	}
	var out []profileEntry
	for _, i := range hits {
		e := events[i-1]
		if len(e.body) > remaining || len(out) >= slots {
			continue
		}
		remaining -= len(e.body)
		out = append(out, profileEntry{File: "Past experience shared " + e.day, Text: e.body})
		j.profileRefs = append(j.profileRefs, e.ref)
		j.profileVersions = append(j.profileVersions, "Past experience · "+e.day)
	}
	return out, nil
}
