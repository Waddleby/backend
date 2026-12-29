package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Seen records that the owner is in front of an app right now. An app in front
// says so every ten seconds, and once more when they leave.
func (s *Store) Seen(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "UPDATE owner_seen SET until=now()")
	return err
}

const (
	// answerPause is long enough to hear from an app in front at least twice.
	answerPause = "25 seconds"
	// Whoever was in front this shortly before asking was there when they asked.
	askedInFront = "20 seconds"
)

// tellAnswer notifies the devices of an answer, or of a question that got none.
// Whether the owner is still there turns out during the pause. Nothing happens
// for an app that never says where it is. A caller hears the answer, and tasks
// and reports that Pip passes on have their own rules.
func (j *Job) tellAnswer(ctx context.Context, tx pgx.Tx, id string) error {
	if !j.interactive || j.callback != "" || j.task != "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO chat_push(message_id,device_id,kind,due_at)
 SELECT $1,d.id,'reply',now()+interval '`+answerPause+`' FROM push_devices d,owner_seen o,messages q JOIN chat_entries e ON e.message_id=q.id
 WHERE q.id=$2 AND NOT e.voice_request AND o.until>=q.created_at-interval '`+askedInFront+`' ON CONFLICT DO NOTHING`, id, j.id)
	return err
}

// answerSettled is true once the owner was in front after the turn ended, was
// already called for an approval of it, or tried a failed question again. An
// alert for a failure has the ID of the turn itself, which then has an end.
const answerSettled = `p.kind='reply' AND EXISTS(SELECT FROM messages m JOIN chat_entries e ON e.message_id=m.id,owner_seen o WHERE m.id=p.message_id
 AND (o.until>coalesce(e.run_finished,m.created_at) OR e.run_finished IS NOT NULL AND e.state<>'failed'
  OR EXISTS(SELECT FROM push_attempts a WHERE a.notice_id=m.reply_to AND a.outcome='accepted' AND a.started_at>=m.created_at)))`
