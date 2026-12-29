package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// seenFor outlives two missed renewals of an app in front.
const seenFor = "45 seconds"

// Seen records that the owner is in front of an app, or just left the last one.
func (s *Store) Seen(ctx context.Context, front bool) error {
	_, err := s.db.Exec(ctx, "UPDATE owner_seen SET until=now()+CASE WHEN $1 THEN interval '"+seenFor+"' ELSE interval '0' END", front)
	return err
}

// answerPause gives an app that only lost its connection time to come back.
const answerPause = "15 seconds"

// tellAnswer notifies the devices when the owner asked, left the app and gets
// the answer now. A caller hears it, and a report that Pip passes on has its own rules.
func (j *Job) tellAnswer(ctx context.Context, tx pgx.Tx, id string) error {
	if !j.interactive || j.voiceRequest || j.call != "" || j.callback != "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO chat_push(message_id,device_id,kind,due_at)
 SELECT $1,d.id,'reply',now()+interval '`+answerPause+`' FROM push_devices d,owner_seen o,messages q
 WHERE q.id=$2 AND o.until>=q.created_at AND o.until<now() ON CONFLICT DO NOTHING`, id, j.id)
	return err
}

// answerSettled is true once the owner has been back in an app, or was already
// called for an approval of the same turn.
const answerSettled = `p.kind='reply' AND EXISTS(SELECT FROM messages m,owner_seen o WHERE m.id=p.message_id
 AND (o.until>m.created_at OR EXISTS(SELECT FROM push_attempts a WHERE a.notice_id=m.reply_to AND a.outcome='accepted')))`
