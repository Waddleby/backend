package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

type PersonalSkill struct {
	ID     string `json:"id"`
	Topic  string `json:"topicId"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Rev    int64  `json:"rev"`
	Rating string `json:"rating,omitempty"`
	Uses   int    `json:"uses"`
}

const skillRows = `(SELECT jsonb_agg(jsonb_build_object('id',s.id,'topicId',s.topic_id,'title',s.title,'body',s.content_key,'state',s.state,'rev',s.rev,'rating',rating,
'uses',(SELECT count(*) FROM skill_reads r JOIN inference_attempts i ON i.id=r.attempt WHERE skill_id=s.id AND r.rev=s.rev AND i.disposition='committed')) ORDER BY (s.state='proposed') DESC,s.title,s.id)
 FROM personal_skills s JOIN topics t ON s.topic_id=t.id AND t.state='active')`

func (j *Job) proposeSkill(ctx context.Context, tx pgx.Tx, p agenttools.Proposal) error {
	if !j.interactive || j.task != "" || j.callback != "" || j.file != nil || currentOnly(j.owner) || j.scheduled || len(strings.Fields(p.Reference)) < 2 {
		return ErrWorkInvalid
	}
	// Reopen the quoted precedent under the current visibility floor. A
	// withdrawn example must never be learned from a delayed response.
	key, err := content.Skill.Put(ctx, tx, markdown(p.Title, p.Detail))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO personal_skills(topic_id,origin,title,content_key)
 SELECT $1,$2,$3,$4 FROM topics t WHERE t.id=$1 AND t.state='active'
 AND (SELECT count(*) FROM personal_skills WHERE topic_id=$1)<12
 AND NOT EXISTS(SELECT FROM personal_skills WHERE topic_id=$1 AND state='proposed')
 AND EXISTS(SELECT FROM messages m JOIN chat_entries e ON e.message_id=m.id
 WHERE m.topic_id=$1 AND m.author='owner' AND m.modality='text' AND m.erased_at IS NULL
 AND e.state='completed' AND NOT e.private_input AND NOT e.memory_command AND e.seq<$5
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory c JOIN topics b ON b.id=c.chat_id WHERE b.is_chat OR b.id=$1),0)
 AND strpos(m.body,$6)>0)
 ON CONFLICT DO NOTHING`, j.topic, j.id, p.Title, key, j.seq, p.Reference)
	return err
}

func (c WorkChange) changeSkill(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Rev < 1 || c.Target == "" || c.Title != "" || c.At != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil || c.Answer != "" && c.Status != "enable" {
		return ErrWorkInvalid
	}
	if c.Status == "delete" {
		tag, err := tx.Exec(ctx, "DELETE FROM personal_skills WHERE id=$1 AND rev=$2", c.Target, c.Rev)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	body := strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(c.Answer))
	if c.Status == "enable" && !agenttools.Text(strings.ReplaceAll(body, "\n", " "), 1024) {
		return ErrWorkInvalid
	}
	var key string
	if c.Status == "enable" {
		var title string
		err := tx.QueryRow(ctx, "SELECT title FROM personal_skills WHERE id=$1 AND rev=$2", c.Target, c.Rev).Scan(&title)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		key, err = content.Skill.Put(ctx, tx, markdown(title, body))
		if err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE personal_skills s SET rev=rev+1,
 state=CASE WHEN $3 IN ('pause','missed') THEN 'paused' ELSE 'enabled' END,
 rating=CASE WHEN $3 IN ('helpful','missed') THEN $3 ELSE '' END,
 content_key=CASE WHEN $3='enable' THEN $4 ELSE content_key END
 WHERE id=$1 AND rev=$2 AND EXISTS(SELECT FROM topics WHERE id=s.topic_id AND state='active')
 AND ($3='enable' OR state='enabled' AND ($3='pause' OR $3 IN ('helpful','missed') AND EXISTS(
 SELECT FROM skill_reads r JOIN inference_attempts a ON a.id=r.attempt WHERE r.skill_id=s.id AND r.rev=s.rev AND a.disposition='committed')))`, c.Target, c.Rev, c.Status, key)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if err == nil && (c.Status == "helpful" || c.Status == "missed") {
		_, err = tx.Exec(ctx, "INSERT INTO skill_feedback(skill_id,rev,helpful) VALUES($1,$2,$3)", c.Target, c.Rev, c.Status == "helpful")
	}
	return err
}

func readSkill(ctx context.Context, tx pgx.Tx, topic, attempt, id string) (turn.SnapshotPage, error) {
	var out turn.SnapshotPage
	if !uuid.MatchString(id) {
		return out, ErrWorkInvalid
	}
	var title, body string
	err := tx.QueryRow(ctx, `WITH seen AS (
 INSERT INTO skill_reads(attempt,skill_id,rev)
 SELECT $1,id,rev FROM personal_skills WHERE id=$2 AND topic_id=$3 AND state='enabled'
 ON CONFLICT DO NOTHING RETURNING skill_id)
 SELECT title,content_key FROM personal_skills WHERE id=$2 AND topic_id=$3 AND state='enabled' AND EXISTS(SELECT FROM seen)`, attempt, id, topic).Scan(&title, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrWorkChanged
	}
	if err != nil {
		return out, err
	}
	if err := loadMarkdown(content.Skill, title, &body); err != nil {
		return out, err
	}
	out.Entities = []turn.SnapshotItem{{ID: id, State: body}}
	return out, nil
}
