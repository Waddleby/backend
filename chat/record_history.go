package chat

import (
	"context"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// Chat gets stable references. The owner fetches the breakdown on demand,
// without copying documents, receipts or undo snapshots into every sync.
type RecordLink struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type RecordCount struct {
	Topic   string `json:"topicId"`
	Total   int    `json:"total"`
	Waiting int    `json:"waiting"`
}

const recordCounts = `(SELECT jsonb_agg(x) FROM (
 SELECT r.topic_id AS "topicId",count(*) AS total,count(*) FILTER(WHERE r.status='review') AS waiting
 FROM project_records r JOIN messages src ON src.id=r.source_id
 WHERE src.erased_at IS NULL AND NOT r.effects ? 'duplicate' GROUP BY r.topic_id) x)`

const recordLinks = `(SELECT jsonb_agg(jsonb_build_object('id',r.id,'title',r.reading->>'title') ORDER BY r.created_at,r.id)
 FROM project_records r WHERE r.reply_id=m.id AND NOT r.effects ? 'duplicate'
 AND EXISTS(SELECT FROM messages src WHERE src.id=r.source_id AND src.erased_at IS NULL))`

type RecordQuery struct {
	View  string `json:"view"`
	Topic string `json:"topicId,omitempty"`
	ID    string `json:"id,omitempty"`
	After string `json:"after,omitempty"`
}

type RecordList struct {
	Version int64        `json:"version"`
	Items   []RecordView `json:"items"`
}

type RecordView struct {
	Stale           bool               `json:"stale,omitzero"`
	Original        string             `json:"original,omitempty"`
	Alerts          []RecordAlert      `json:"alerts,omitempty"`
	ID              string             `json:"id"`
	Topic           string             `json:"topicId"`
	Rev             int64              `json:"rev"`
	Status          string             `json:"status"`
	Created         time.Time          `json:"created"`
	Source          string             `json:"sourceId"`
	Origin          string             `json:"origin"`
	File            *ChatFile          `json:"file,omitempty"`
	Reading         agenttools.Record  `json:"reading"`
	Pages           []int              `json:"pages"`
	Current         agenttools.Record  `json:"current"`
	Earlier         *agenttools.Record `json:"earlier,omitempty"`
	Prior           string             `json:"priorId,omitempty"`
	Question        string             `json:"question,omitempty"`
	Changes         []string           `json:"changes,omitempty"`
	NeedsCorrection bool               `json:"needsCorrection,omitzero"`
	CanUndo         bool               `json:"canUndo,omitzero"`
	Payment         *Payment           `json:"payment,omitempty"`
}

func (s *Store) Records(ctx context.Context, q RecordQuery) (Page, error) {
	const size = 20
	if q.Topic != "" && !ValidID(q.Topic) || q.ID != "" && !ValidID(q.ID) || q.After != "" && !ValidID(q.After) {
		return Page{}, ErrWorkInvalid
	}
	switch q.View {
	case "detail":
		if q.ID == "" || q.After != "" || q.Topic != "" {
			return Page{}, ErrWorkInvalid
		}
	case "history", "review", "timeline":
		if q.ID != "" || q.View != "review" && q.Topic == "" {
			return Page{}, ErrWorkInvalid
		}
	default:
		return Page{}, ErrWorkInvalid
	}
	d := RecordList{}
	p := Page{Mode: ProtocolMode, Messages: []Message{}, Records: &d}
	err := s.db.QueryRow(ctx, `WITH candidates AS (
 SELECT r.id,row_number() OVER(ORDER BY
  CASE WHEN $1='timeline' THEN coalesce(r.resolved->>'start',r.resolved->>'end',to_char(r.created_at AT TIME ZONE 'UTC','YYYY-MM-DD')) END ASC,
  r.created_at DESC,r.id DESC) AS pos
 FROM project_records r JOIN messages m ON m.id=r.source_id JOIN topics t ON t.id=r.topic_id
 WHERE (nullif($2,'') IS NULL OR r.topic_id=nullif($2,'')::uuid)
 AND (nullif($3,'') IS NULL OR r.id=nullif($3,'')::uuid)
 AND m.erased_at IS NULL AND NOT r.effects ? 'duplicate'
 AND ($1<>'review' OR r.status='review' AND t.state='active')
 AND ($1<>'timeline' OR r.status='current' AND r.resolved->>'state'<>'cancelled')
 ), page AS (
 SELECT * FROM candidates WHERE nullif($4,'') IS NULL OR pos>(SELECT pos FROM candidates WHERE id=nullif($4,'')::uuid) ORDER BY pos LIMIT $5)
 SELECT (SELECT id::text FROM topics WHERE is_chat),head,coalesce((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
 'id',r.id,'topicId',r.topic_id,'rev',r.rev,'status',r.status,'created',date_trunc('second',r.created_at),
 'original',CASE WHEN $1='detail' AND f.id IS NULL THEN src.body END,'sourceId',r.source_id,'origin',src.topic_id,'file',CASE WHEN f.id IS NOT NULL THEN `+fileInfo+` END,
 'reading',r.reading,'pages',r.pages,'current',coalesce(r.resolved,r.reading),'priorId',r.prior_id,
 'earlier',earlier.resolved,'question',r.question,'changes',r.effects->'changes','needsCorrection',r.effects->'needsCorrection',
  'stale',r.status='review' AND r.effects ? 'cost' AND (r.effects->>'budgetRev')::bigint<>(SELECT (t.cost_plan->>'rev')::bigint FROM topics t WHERE t.id=r.topic_id),
 'alerts',`+recordAlerts+`,'canUndo',`+recordCanUndo+`
 )) ORDER BY page.pos) FROM page JOIN project_records r ON r.id=page.id JOIN messages src ON src.id=r.source_id
 LEFT JOIN chat_files f ON f.id=r.source_id LEFT JOIN project_records earlier ON earlier.id=r.prior_id),'[]')
 FROM sync_clock WHERE singleton`, q.View, q.Topic, q.ID, q.After, size+1).Scan(&p.ChatID, &d.Version, &d.Items)
	if err != nil {
		return Page{}, err
	}
	if len(d.Items) > size {
		p.More = true
		d.Items = d.Items[:size]
	}
	for i, item := range d.Items {
		d.Items[i].Payment = paymentFor(item.Current, item.ID)
	}
	return p, nil
}
