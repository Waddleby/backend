package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// A prompt holds the latest exchanges. This keeps a short list of what the
// conversation settled before them. Every point cites the messages it rests on.
const (
	threadSummary = "thread-summary"
	// The prompt can drop all but the last few exchanges, so start there.
	recentExchanges = 8
	// Enough new material to be worth a model call.
	summaryBacklog = 12
	// A long history starts with its latest part and is never read in full.
	summaryReach    = 200
	summaryBatch    = 9 << 10
	summaryPoints   = 12
	summaryPointMax = 280
)

type earlierPoint struct {
	Text    string   `json:"text"`
	Date    string   `json:"date"`
	Sources []string `json:"sources,omitempty"`
}

type summarySpan struct {
	From    int64 `json:"from"`
	Through int64 `json:"through"`
}

type summaryInput struct {
	Earlier  []numberedPoint  `json:"earlier,omitempty"`
	Messages []summaryMessage `json:"messages"`
}

type numberedPoint struct {
	ID   string `json:"id"`
	Date string `json:"date"`
	Text string `json:"text"`
}

type summaryMessage struct {
	ID   string `json:"id"`
	Date string `json:"date"`
	From string `json:"from"`
	Text string `json:"text"`
}

// earlier returns the points for a prompt. Nothing is better than a summary
// of messages that Pip may no longer use.
func earlier(ctx context.Context, tx pgx.Tx, topic string, seq int64) ([]earlierPoint, error) {
	var points []earlierPoint
	err := tx.QueryRow(ctx, `SELECT points FROM conversation_summaries
 WHERE topic_id=$1 AND through_seq<$2 AND covered=summary_covers(topic_id,from_seq,through_seq)`, topic, seq).Scan(&points)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	for i := range points {
		points[i].Sources = nil
	}
	return points, err
}

// queueSummaries starts at most one summary at a time, for a conversation
// that has rested and has enough exchanges beyond the recent ones.
func (s *Store) queueSummaries(ctx context.Context, now time.Time) error {
	return s.withClock(ctx, "conversation_summary", func(tx pgx.Tx) error {
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT learn AND NOT paused AND initiative<>'Quiet' AND NOT EXISTS(SELECT FROM agent_jobs WHERE version=$1 AND state IN ('queued','running'))
 FROM chat_automation CROSS JOIN attention_settings`, threadSummary).Scan(&enabled); err != nil || !enabled {
			return err
		}
		// A failed attempt is not repeated until the conversation moves on.
		rows, err := tx.Query(ctx, `SELECT t.id::text FROM topics t WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND NOT EXISTS(SELECT FROM chat_entries e WHERE e.conversation=t.id AND e.state IN ('queued','running'))
 AND NOT EXISTS(SELECT FROM messages m WHERE m.topic_id=t.id AND m.author='owner' AND m.created_at>$1)
 AND NOT EXISTS(SELECT FROM agent_jobs j WHERE j.topic_id=t.id AND j.version=$2 AND j.state IN ('failed','cancelled')
   AND j.created_at>(SELECT max(created_at) FROM messages m WHERE m.topic_id=t.id AND m.author='owner'))
 ORDER BY t.is_chat DESC,t.last_activity_at DESC,t.id LIMIT 50`, now.Add(-10*time.Minute), threadSummary)
		if err != nil {
			return err
		}
		topics, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, topic := range topics {
			span, ok, err := nextSummary(ctx, tx, topic)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			id := newID()
			_, err = tx.Exec(ctx, `INSERT INTO agent_jobs(id,job_key,topic_id,kind,version,objective,inputs,expires_at)
 VALUES($1,$2,$3,'reflection',$4,'Summarize what this conversation settled earlier.',$5,now()+interval '1 day')`, id, "summary:"+id, topic, threadSummary, span)
			return err
		}
		return nil
	})
}

// nextSummary picks the oldest messages that no summary covers yet.
func nextSummary(ctx context.Context, tx pgx.Tx, topic string) (summarySpan, bool, error) {
	var span summarySpan
	// The recent exchanges begin at this owner message.
	var before int64
	err := tx.QueryRow(ctx, `SELECT seq FROM summary_material WHERE topic_id=$1 AND speaker='owner' ORDER BY seq DESC OFFSET $2 LIMIT 1`, topic, recentExchanges-1).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return span, false, nil
	}
	if err != nil {
		return span, false, err
	}
	var from, through int64
	err = tx.QueryRow(ctx, `SELECT from_seq,through_seq FROM conversation_summaries WHERE topic_id=$1 AND covered=summary_covers(topic_id,from_seq,through_seq)`, topic).Scan(&from, &through)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return span, false, err
	}
	if from == 0 {
		// Start over. A summary of withdrawn messages must not be continued.
		if _, err := tx.Exec(ctx, "DELETE FROM conversation_summaries WHERE topic_id=$1", topic); err != nil {
			return span, false, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT seq,size FROM (SELECT seq,source,least(octet_length(body),1600)+160 AS size FROM summary_material
 WHERE topic_id=$1 AND seq>$2 AND seq<$3 ORDER BY seq DESC,source LIMIT $4) recent ORDER BY seq,source`, topic, through, before, summaryReach)
	if err != nil {
		return span, false, err
	}
	type row struct {
		Seq  int64
		Size int
	}
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil || len(pending) < summaryBacklog {
		return span, false, err
	}
	left := summaryBatch
	span.From = cmp.Or(from, pending[0].Seq)
	for i, m := range pending {
		if left -= m.Size; left < 0 && i > 0 {
			break
		}
		span.Through = m.Seq
	}
	return span, true, nil
}

// summaryEvidence rereads the span on claim and again on commit.
func (j *Job) summaryEvidence(ctx context.Context, tx pgx.Tx) (summaryInput, []earlierPoint, map[string]string, summarySpan, error) {
	var in summaryInput
	var span summarySpan
	if err := json.Unmarshal(j.private.inputs, &span); err != nil || span.From <= 0 || span.Through < span.From {
		return in, nil, nil, span, ErrWorkInvalid
	}
	var learn bool
	if err := tx.QueryRow(ctx, "SELECT learn FROM attention_settings").Scan(&learn); err != nil {
		return in, nil, nil, span, err
	}
	if !learn {
		return in, nil, nil, span, ErrWorkChanged
	}
	var from, through int64
	var valid bool
	var points []earlierPoint
	err := tx.QueryRow(ctx, `SELECT from_seq,through_seq,points,covered=summary_covers(topic_id,from_seq,through_seq) FROM conversation_summaries WHERE topic_id=$1`, j.topic).Scan(&from, &through, &points, &valid)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return in, nil, nil, span, err
	}
	if from != 0 && (!valid || from != span.From || through >= span.Through) {
		return in, nil, nil, span, ErrWorkChanged
	}
	for i, p := range points {
		in.Earlier = append(in.Earlier, numberedPoint{"p" + string(rune('a'+i)), p.Date, p.Text})
	}
	rows, err := tx.Query(ctx, `SELECT source::text,created_at,speaker,body FROM summary_material WHERE topic_id=$1 AND seq>=$2 AND seq>$3 AND seq<=$4 ORDER BY seq,source`, j.topic, span.From, through, span.Through)
	if err != nil {
		return in, nil, nil, span, err
	}
	defer rows.Close()
	sources := map[string]string{}
	for rows.Next() {
		var m summaryMessage
		var at time.Time
		if err := rows.Scan(&m.ID, &at, &m.From, &m.Text); err != nil {
			return in, nil, nil, span, err
		}
		m.Date = at.UTC().Format(time.DateOnly)
		if len(m.Text) > 1600 {
			m.Text = strings.ToValidUTF8(m.Text[:1200], "") + " […] " + strings.ToValidUTF8(m.Text[len(m.Text)-380:], "")
		}
		sources[m.ID] = m.Date
		in.Messages = append(in.Messages, m)
	}
	if err := rows.Err(); err != nil {
		return in, nil, nil, span, err
	}
	if len(in.Messages) == 0 {
		return in, nil, nil, span, ErrWorkChanged
	}
	return in, points, sources, span, nil
}

func (j *Job) finishSummary(ctx context.Context, tx pgx.Tx, final string) error {
	in, previous, sources, span, err := j.summaryEvidence(ctx, tx)
	if err != nil {
		return err
	}
	var out struct {
		Points []struct {
			Text    string   `json:"text"`
			Sources []string `json:"sources"`
		} `json:"points"`
	}
	if json.Unmarshal([]byte(final), &out, json.RejectUnknownMembers(true)) != nil || out.Points == nil || len(out.Points) > summaryPoints {
		return ErrWorkInvalid
	}
	points := []earlierPoint{}
	for _, p := range out.Points {
		text := strings.TrimSpace(p.Text)
		if !agenttools.Text(text, summaryPointMax) || len(p.Sources) == 0 {
			return ErrWorkInvalid
		}
		point := earlierPoint{Text: text}
		for _, id := range p.Sources {
			// A kept point brings its own sources along.
			if at := slices.IndexFunc(in.Earlier, func(e numberedPoint) bool { return e.ID == id }); at >= 0 {
				point.Date = max(point.Date, previous[at].Date)
				point.Sources = append(point.Sources, previous[at].Sources...)
				continue
			}
			src, ok := sources[id]
			if !ok {
				return ErrWorkInvalid
			}
			point.Date = max(point.Date, src)
			point.Sources = append(point.Sources, id)
		}
		slices.Sort(point.Sources)
		point.Sources = slices.Compact(point.Sources)
		point.Sources = point.Sources[:min(4, len(point.Sources))]
		points = append(points, point)
	}
	_, err = tx.Exec(ctx, `INSERT INTO conversation_summaries(topic_id,from_seq,through_seq,covered,points) VALUES($1,$2,$3,summary_covers($1,$2,$3),$4)
 ON CONFLICT(topic_id) DO UPDATE SET from_seq=excluded.from_seq,through_seq=excluded.through_seq,covered=excluded.covered,points=excluded.points,updated_at=now()`, j.topic, span.From, span.Through, points)
	return err
}
