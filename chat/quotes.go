package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Quote struct {
	ID            string `json:"id"`
	Seq           int64  `json:"seq"`
	Text          string `json:"text,omitempty"`
	CorrectionFor string `json:"correctionFor,omitempty"`
}

// Keep only the reference. An erased source must disappear from previews too.
const quoteInfo = `(SELECT jsonb_build_object('id',q.quoted_id,'seq',src.seq,'text',
 CASE WHEN original.erased_at IS NULL THEN left(coalesce(r.proposal->>'detail',original.body),240) END,
 'correctionFor',q.correction_for)
 FROM chat_quotes q JOIN chat_entries src ON src.message_id=q.quoted_id
 JOIN messages original ON original.id=q.quoted_id AND original.topic_id=m.topic_id
 LEFT JOIN chat_requests r ON r.id=q.correction_for WHERE q.message_id=m.id)`

// The owner can quote any reply. One that rests on hidden input adds nothing to
// the prompt.
func (c Command) recordQuote(ctx context.Context, tx pgx.Tx, topic string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO chat_quotes(message_id,quoted_id,correction_for)
 SELECT $1,m.id,r.id FROM messages m JOIN chat_entries e ON e.message_id=m.id
 LEFT JOIN chat_requests r ON r.id=nullif($4,'')::uuid AND r.message_id=m.id AND r.topic_id=m.topic_id
 WHERE m.id=$2 AND m.topic_id=$3 AND m.id<>$1 AND m.author IN ('assistant','owner') AND m.modality='text'
 AND m.erased_at IS NULL AND m.call_id IS NULL AND (NOT e.private_input OR m.author='assistant') AND NOT e.memory_command
 AND ($4='' OR (r.state='answered' AND r.proposal->>'tool'='ask_feedback'))`, c.CommandID, c.QuoteID, topic, c.CorrectionFor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return nil
}
