package chat

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Memory reads personalize a reply privately. Only context and project
// receipts belong in the timeline indicator and its source list.
const hasSources = `EXISTS (SELECT FROM inference_attempts i
 WHERE i.job_id=m.reply_to AND i.kind='chat' AND i.disposition='committed'
 AND (EXISTS(SELECT FROM context_reads c WHERE c.attempt=i.id)
   OR EXISTS(SELECT FROM topic_consults c WHERE c.attempt=i.id)))`

type Evidence struct {
	Message     string            `json:"messageId"`
	Topic       string            `json:"topicId"`
	Items       []turn.ContextHit `json:"items"`
	Unavailable int               `json:"unavailable"`
}

func (s *Store) Sources(ctx context.Context, message string) (Page, error) {
	if !ValidID(message) {
		return Page{}, ErrWorkInvalid
	}
	p := Page{Mode: ProtocolMode, Messages: []Message{}}
	e := Evidence{Message: message}
	// Re-resolve the receipts under current visibility. Expose only an
	// unavailable count for stale, deleted or withdrawn items.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	var attempt string
	var results []struct {
		turn.ContextHit
		Start int `json:"start"`
	}
	err = tx.QueryRow(ctx, `WITH answer AS (
       SELECT m.topic_id,t.is_chat,i.id FROM messages m JOIN topics t ON t.id=m.topic_id
       JOIN inference_attempts i ON i.job_id=m.reply_to AND i.kind='chat' AND i.disposition='committed'
       WHERE m.id=$1 AND m.author='assistant' AND m.erased_at IS NULL AND t.state='active'
         AND (t.is_chat OR t.in_workspace AND t.codex_visible)
    ), sources AS (
       SELECT x.kind,x.observed_at,x.title,x.state,CASE WHEN x.kind IN ('documents','calls') THEN x.body ELSE substring(x.body FROM r.excerpt_start FOR 600) END AS excerpt,r.excerpt_start
       FROM answer a JOIN context_reads r ON r.attempt=a.id
       LEFT JOIN owner_evidence x ON x.source=r.source AND x.signature=r.signature
         AND (x.topic_id=a.topic_id OR a.is_chat AND x.kind='topics')
    )
    SELECT (SELECT id::text FROM topics WHERE is_chat),a.topic_id::text,a.id,
        (SELECT count(*) FROM sources WHERE kind IS NULL),
        (SELECT coalesce(jsonb_agg(jsonb_build_object('kind',kind,'date',to_char(observed_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'),
            'title',title,'status',state,'excerpt',excerpt,'start',excerpt_start) ORDER BY observed_at DESC,kind,title),'[]') FROM sources WHERE kind IS NOT NULL)
    FROM answer a LIMIT 1`, message).Scan(&p.ChatID, &e.Topic, &attempt, &e.Unavailable, &results)
	if errors.Is(err, pgx.ErrNoRows) {
		return Page{}, ErrWorkChanged
	}
	if err != nil {
		return Page{}, err
	}
	e.Items = make([]turn.ContextHit, 0, len(results))
	for _, v := range results {
		if v.Kind == "documents" || v.Kind == "calls" {
			body, err := evidenceText(v.Kind, v.Title, v.Excerpt)
			if err != nil {
				return Page{}, err
			}
			v.Excerpt = excerptAt(body, v.Start, 600)
		}
		e.Items = append(e.Items, v.ContextHit)
	}
	if p.ChatID == e.Topic {
		if _, err := checkedConsult(ctx, tx, attempt, &e); err != nil {
			return Page{}, err
		}
	}
	p.Evidence = &e
	return p, tx.Commit(ctx)
}
