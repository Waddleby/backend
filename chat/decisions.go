package chat

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Decisions struct {
	Version int64     `json:"version"`
	Items   []Request `json:"items"`
}

const awaitingOwner = `(r.state='pending' AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id)) OR EXISTS(SELECT FROM connector_writes WHERE request_id=r.id AND state='unknown' AND checked_at IS NULL)`

// Decisions is independent of recent activity. Seek by the immutable creation
// key so resolving the previous page's last request can't skip the next one.
func (s *Store) Decisions(ctx context.Context, before string) (Page, error) {
	return readDecisions(ctx, s.db, before)
}

func readDecisions(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, before string) (Page, error) {
	if before != "" && !ValidID(before) {
		return Page{}, ErrWorkInvalid
	}
	const size = 25
	d := Decisions{}
	p := Page{Mode: ProtocolMode, Messages: []Message{}, Decisions: &d}
	err := db.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),head,
		coalesce((SELECT jsonb_agg(`+requestCard+` ORDER BY r.created_at DESC,r.id DESC)
		FROM (SELECT * FROM chat_requests r WHERE (`+awaitingOwner+`)
		  AND (NULLIF($1,'') IS NULL OR (r.created_at,r.id)<(SELECT created_at,id FROM chat_requests WHERE id=NULLIF($1,'')::uuid))
		  ORDER BY r.created_at DESC,r.id DESC LIMIT $2) r),'[]')
		FROM sync_clock WHERE singleton`, before, size+1).Scan(&p.ChatID, &d.Version, &d.Items)
	if err != nil {
		return Page{}, err
	}
	if len(d.Items) > size {
		p.More = true
		d.Items = d.Items[:size]
	}
	return p, nil
}
