package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
)

// Both jobs use Owl's private queue, leases and recovery. Only source IDs
// enter the queue. Reopen the exact evidence on claim and again on commit.
const (
	dreamer  = "dreamer"
	condense = "condense"
)

func (p *privateJob) memoryReview() bool {
	return p.kind == "reflection" && (p.version == dreamer || p.version == condense)
}

// reviewPace is how long Main Chat rests between reviews. Look again after a
// quiet moment while suggestions get confirmed, and return to every two days
// when the owner ignores them.
func reviewPace(ctx context.Context, tx pgx.Tx, now time.Time) (time.Duration, error) {
	var passes int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_jobs j JOIN topics t ON t.id=j.topic_id
 WHERE t.is_chat AND j.kind='reflection' AND j.version='dreamer' AND j.state='done' AND j.created_at>$1::timestamptz-interval '30 days'
 AND j.created_at>coalesce((SELECT max(e.at) FROM learning_events e WHERE e.kind='confirmed'),'-infinity')`, now).Scan(&passes)
	switch {
	case passes < 8:
		return 6 * time.Hour, err
	case passes < 14:
		return 24 * time.Hour, err
	}
	return 48 * time.Hour, err
}

// Reserve at most one conversation and one new note per pass. Topics rest two
// days. Main Chat needs some material, unless it has waited just as long.
func (s *Store) queueMemoryReviews(ctx context.Context, now time.Time) error {
	return s.withClock(ctx, "memory_review", func(tx pgx.Tx) error {
		var enabled, learn bool
		if err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet',learn FROM chat_automation CROSS JOIN attention_settings`).Scan(&enabled, &learn); err != nil || !enabled {
			return err
		}
		err := queueCondensation(ctx, tx, now)
		if err != nil || !learn {
			return err
		}
		pace, err := reviewPace(ctx, tx, now)
		if err != nil {
			return err
		}
		var book string
		var main bool
		err = tx.QueryRow(ctx, `SELECT t.id::text,t.is_chat FROM topics t JOIN chat_memory b ON b.chat_id=t.id
 WHERE t.state='active' AND (t.is_chat OR t.in_workspace)
 AND (b.dreamed_at IS NULL OR b.dreamed_at<=CASE WHEN t.is_chat THEN $5::timestamptz ELSE $1::timestamptz END)
 AND NOT EXISTS(SELECT FROM agent_jobs j WHERE j.topic_id=t.id AND j.kind='reflection' AND j.version='dreamer' AND j.state IN ('queued','running'))
 AND NOT EXISTS(SELECT FROM chat_entries WHERE conversation=t.id AND state IN ('queued','running'))
 AND NOT EXISTS(SELECT FROM messages WHERE topic_id=t.id AND author='owner' AND created_at>CASE WHEN t.is_chat THEN $6::timestamptz ELSE $2::timestamptz END)
 AND (NOT t.is_chat OR b.dreamed_at<=$1 OR (SELECT sum(char_length(d.body)) FROM dream_material d WHERE d.topic_id=t.id AND d.speaker='owner'
   AND NOT EXISTS(SELECT FROM dream_sources ds WHERE ds.source=d.source))>=80)
 AND EXISTS(SELECT FROM dream_material d JOIN topics x ON x.id=d.topic_id WHERE x.state='active'
 AND d.speaker='owner' AND ((t.is_chat AND (x.is_chat OR d.dream_hint)) OR (NOT t.is_chat AND x.id=t.id AND NOT d.dream_hint))
 AND (b.dreamed_at IS NOT NULL OR t.is_chat OR d.created_at<=$1)
 AND (NOT EXISTS(SELECT FROM dream_sources ds WHERE ds.source=d.source)
 OR (d.topic_id=t.id AND d.created_at>$3
 AND EXISTS(SELECT FROM learning_outcomes o WHERE o.topic_id=t.id AND o.at>b.dreamed_at AND o.at<=$4 AND o.at>$3))))
 ORDER BY t.is_chat DESC,b.dreamed_at NULLS FIRST,t.id LIMIT 1`, now.Add(-48*time.Hour), now.Add(-30*time.Minute), now.Add(-14*24*time.Hour), now, now.Add(-pace), now.Add(-10*time.Minute)).Scan(&book, &main)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		mode := topicReview
		if main {
			mode = mainReview
		}
		_, err = queueDream(ctx, tx, book, now, mode)
		return err
	})
}

type dreamMode int

const (
	mainReview dreamMode = iota
	topicReview
	closingReview
)

// Main Chat reviews add evidence from flagged turns
// and recently consulted projects. Closing a topic reviews all visible turns,
// including earlier batches. Retain positions, never a second transcript.
func queueDream(ctx context.Context, tx pgx.Tx, topic string, now time.Time, mode dreamMode) (bool, error) {
	// New reactions can revisit the same request, including a dismissed
	// routine's examples. offerRoutine still blocks every previously used
	// source, even if the proposed wording changes.
	query := `WITH fresh_feedback AS (
 SELECT EXISTS(SELECT FROM learning_outcomes o JOIN chat_memory m ON m.chat_id=o.topic_id
 WHERE o.topic_id=$1 AND o.at>m.dreamed_at AND o.at>$2 AND o.at<=$3) AS fresh
 ), candidates AS (
 (SELECT d.* FROM dream_material d WHERE d.topic_id=$1 AND d.speaker='owner'
 AND ($4 OR NOT d.dream_hint) AND NOT EXISTS(SELECT FROM dream_sources s WHERE s.source=d.source)
 ORDER BY seq DESC LIMIT 10)
 UNION ALL
 (SELECT d.* FROM dream_material d JOIN topics t ON t.id=d.topic_id
 WHERE $4 AND NOT t.is_chat AND t.state='active' AND d.speaker='owner'
 AND (d.dream_hint OR EXISTS(SELECT FROM topic_consults tc JOIN inference_attempts i ON i.id=tc.attempt
 WHERE tc.topic_id=d.topic_id AND i.disposition='committed' AND tc.observed_at>$2))
 AND NOT EXISTS(SELECT FROM dream_sources s WHERE s.source=d.source) ORDER BY d.dream_hint DESC,d.seq DESC LIMIT 4)
 UNION ALL
 (SELECT d.* FROM dream_material d CROSS JOIN fresh_feedback f WHERE d.topic_id=$1 AND d.speaker='owner'
 AND ($4 OR NOT d.dream_hint) AND EXISTS(SELECT FROM dream_sources s WHERE s.source=d.source)
 AND (f.fresh AND d.created_at>$2 OR ($4 AND d.created_at>$5 AND NOT EXISTS(SELECT FROM routine_ideas i WHERE d.source=ANY(i.sources))))
 ORDER BY (f.fresh AND d.created_at>$2) DESC,d.seq DESC LIMIT 8)
 ) SELECT source::text,topic_id::text,body FROM candidates ORDER BY (topic_id=$1) DESC,seq`
	args := []any{topic, now.Add(-14 * 24 * time.Hour), now, mode == mainReview, now.Add(-30 * 24 * time.Hour)}
	if mode == closingReview {
		query = `SELECT source::text,topic_id::text,body FROM dream_material WHERE topic_id=$1 ORDER BY seq`
		args = args[:1]
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return false, err
	}
	type span struct {
		id, topic    string
		start, count int
	}
	var batches [][]span
	var batch []span
	size := 0
	for rows.Next() {
		var id, book, body string
		if err := rows.Scan(&id, &book, &body); err != nil {
			rows.Close()
			return false, err
		}
		if currentOnly(body) || !agenttools.ReviewablePreference(body) {
			continue
		}
		text := []rune(body)
		for start := 0; start < len(text); {
			end := min(start+2000, len(text))
			b, _ := json.Marshal(string(text[start:end]))
			if len(batch) > 0 && (size+len(b)+220 > 12000 || batch[len(batch)-1].id == id) {
				batches = append(batches, batch)
				batch = nil
				size = 0
			}
			batch = append(batch, span{id, book, start + 1, end - start})
			size += len(b) + 220
			start = end
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return false, err
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	if mode != closingReview {
		if _, err = tx.Exec(ctx, "UPDATE chat_memory SET dreamed_at=$2 WHERE chat_id=$1", topic, now); err != nil {
			return false, err
		}
	}
	for _, group := range batches {
		id := newID()
		objective := "Review past experiences and reusable lessons from Main Chat. Topic hints and consulted topics supply supporting evidence only."
		if mode == topicReview {
			objective = "This project is active. Propose only preferences and corrections local to this topic."
		}
		if mode == closingReview {
			objective = "The owner finished this topic. Review the outcome, corrections, and approaches worth reusing in future conversations. Avoid topic-only details."
		}
		if _, err = tx.Exec(ctx, `INSERT INTO agent_jobs(id,job_key,topic_id,kind,version,objective,expires_at)
   VALUES($1,$2,$3,'reflection','dreamer',$4,now()+interval '1 day')`, id, "dreamer:"+id, topic, objective); err != nil {
			return false, err
		}
		for _, part := range group {
			if _, err = tx.Exec(ctx, `INSERT INTO dream_sources(source,job_id,topic_id,start_at,chars) VALUES($1,$2,$3,$4,$5)`, part.id, id, part.topic, part.start, part.count); err != nil {
				return false, err
			}
		}
	}
	return len(batches) > 0, nil
}

func (j *Job) reviewEvidence(ctx context.Context, tx pgx.Tx) ([]reflectionSource, error) {
	p := j.private
	if p.version == condense {
		if len(p.refs) != 1 {
			return nil, ErrWorkInvalid
		}
		src := reflectionSource{ID: p.refs[0]}
		err := tx.QueryRow(ctx, `SELECT n.content_key,n.category FROM memory_records n JOIN topics t ON n.book=t.id
   WHERE n.book=$1 AND n.ref=$2 AND n.concise_key IS NULL AND NOT n.disputed AND t.state='active'
   AND n.area IN ('',topic_area(n.book)) AND (n.expires_at IS NULL OR n.expires_at>now())`, j.topic, src.ID).Scan(&src.Text, &src.Category)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrWorkChanged
		}
		if err != nil {
			return nil, err
		}
		if err = content.Memory.Load(&src.Text); err != nil {
			return nil, err
		}
		if currentOnly(src.Text) {
			return nil, ErrWorkChanged
		}
		return []reflectionSource{src}, nil
	}
	rows, err := tx.Query(ctx, `SELECT d.source::text,substring(d.body FROM r.start_at FOR r.chars),
 d.speaker||' · '||to_char(d.created_at AT TIME ZONE 'UTC','YYYY-MM-DD')||CASE WHEN t.is_chat THEN ' · main' WHEN d.dream_hint THEN ' · topic hint' ELSE ' · topic' END
 FROM dream_sources r JOIN dream_material d ON d.source=r.source AND r.topic_id=d.topic_id
 JOIN topics t ON t.id=d.topic_id WHERE r.job_id=$1 AND (t.state='active' OR t.id=$2)
 AND (SELECT learn FROM attention_settings) ORDER BY d.seq,r.start_at`, j.id, j.topic)
	if err != nil {
		return nil, err
	}
	src, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reflectionSource])
	if err != nil {
		return nil, err
	}
	var expected int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM dream_sources WHERE job_id=$1", j.id).Scan(&expected); err != nil {
		return nil, err
	}
	if len(src) == 0 || len(src) != expected || slices.ContainsFunc(src, func(s reflectionSource) bool { return !agenttools.ReviewablePreference(s.Text) }) {
		return nil, ErrWorkChanged
	}
	return src, nil
}

func (j *Job) finishReview(ctx context.Context, tx pgx.Tx, final string) error {
	sources, err := j.reviewEvidence(ctx, tx)
	if err != nil {
		return err
	}
	if j.private.version == condense {
		var out struct {
			Summary string `json:"summary"`
		}
		if json.Unmarshal([]byte(final), &out, json.RejectUnknownMembers(true)) != nil {
			return ErrWorkInvalid
		}
		text := strings.TrimSpace(agenttools.OneLine(out.Summary))
		if text == "" || len([]rune(text)) >= len([]rune(sources[0].Text)) {
			return nil
		}
		if len(text) > 512 || strings.ContainsRune(text, 0) || currentOnly(text) {
			return ErrWorkInvalid
		}
		key, err := content.Memory.Put(ctx, tx, []byte(text))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE memory_records SET concise_key=$1 WHERE ref=$2", key, sources[0].ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE chat_memory SET version=version+1 WHERE chat_id=$1", j.topic)
		return err
	}
	if len(j.private.trends) > 0 {
		current, e := outcomes(ctx, tx, j.topic, j.lease, 7)
		if e != nil {
			return e
		}
		if !slices.Equal(current, j.private.trends) {
			return ErrWorkChanged
		}
	}
	var out struct {
		Candidates []struct {
			Quote    string   `json:"quote"`
			Cadence  string   `json:"cadence"`
			Kind     string   `json:"kind"`
			Title    string   `json:"title"`
			Fact     string   `json:"fact"`
			Sources  []string `json:"sources"`
			Category string   `json:"category"`
		} `json:"candidates"`
	}
	if json.Unmarshal([]byte(final), &out, json.RejectUnknownMembers(true)) != nil || out.Candidates == nil || len(out.Candidates) > 3 {
		return ErrWorkInvalid
	}
	var main string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		return err
	}
	book := main
	if j.topic != main {
		var active bool
		if err := tx.QueryRow(ctx, "SELECT state='active' FROM topics WHERE id=$1", j.topic).Scan(&active); err != nil {
			return err
		}
		if active {
			book = j.topic
		}
	}
	m, err := readMemory(ctx, tx, book)
	if err != nil {
		return err
	}
	for _, c := range out.Candidates {
		if c.Kind == "" {
			c.Kind = "preference"
		}
		// Check every generated text before branching into notes, procedures
		// or routine proposals. None may carry a permission or secret.
		if !agenttools.ReviewablePreference(c.Fact) || !agenttools.ReviewablePreference(c.Title) || currentOnly(c.Title) {
			continue
		}
		if !slices.Contains([]string{"preference", "correction", "opportunity", "procedure", "episode"}, c.Kind) {
			continue
		}
		if !slices.Contains([]string{"travel", "lodging", "agenda", "work", "home", "general", "decisions", "delivery", "routines", "avoidance", "research", "communication"}, c.Category) || len(c.Sources) == 0 || len(c.Sources) > 8 || len(c.Fact) > 512 || currentOnly(c.Fact) {
			continue
		}
		distinct := map[string]bool{}
		valid := true
		var src reflectionSource
		for i, id := range c.Sources {
			at := slices.IndexFunc(sources, func(s reflectionSource) bool { return s.ID == id })
			if at < 0 || !strings.HasPrefix(sources[at].Category, "owner") || slices.Contains(c.Sources[:i], id) {
				valid = false
				break
			}
			src = sources[at]
			distinct[strings.ToLower(strings.TrimSpace(src.Text))] = true
		}
		if !valid || book != main && (c.Kind == "procedure" || c.Kind == "episode" || c.Kind == "opportunity") {
			continue
		}
		if c.Kind == "opportunity" {
			if err := offerRoutine(ctx, tx, c.Fact, c.Cadence, c.Sources); err != nil {
				return err
			}
			continue
		}
		if len(distinct) < 2 && c.Kind != "episode" {
			// One direct preference can be proposed with a supporting quote.
			// A topic-only statement cannot silently become a global rule.
			if c.Kind != "preference" || len(c.Sources) != 1 || strings.TrimSpace(c.Quote) == "" || len(c.Quote) > 320 {
				continue
			}
			if book == main && !strings.HasSuffix(src.Category, " · main") || strings.TrimSpace(src.Text) != strings.TrimSpace(c.Quote) {
				continue
			}
		}
		if strings.TrimSpace(c.Fact) == "" {
			continue
		}
		// Pip saves clear statements during the conversation. Do not ask the
		// owner to confirm the same thing again in other words.
		if (c.Kind == "preference" || c.Kind == "correction") && slices.ContainsFunc(m.Notes, func(n Note) bool { return agenttools.SameNote(c.Fact, n.Body) }) {
			continue
		}
		// The conversation outlives a reworded note. Never offer the old
		// version again from messages that came before the correction.
		if c.Kind == "preference" || c.Kind == "correction" {
			outdated, err := correctedSince(ctx, tx, book, c.Fact, c.Sources)
			if err != nil {
				return err
			}
			if outdated {
				continue
			}
		}
		if c.Kind == "preference" && len(c.Sources) == 1 {
			var saved bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM memory_records WHERE sources @> $1::uuid[])", c.Sources).Scan(&saved); err != nil {
				return err
			}
			if saved {
				continue
			}
		}
		if declined, err := declinedBefore(ctx, tx, c.Sources); err != nil {
			return err
		} else if declined {
			continue
		}
		if c.Kind == "procedure" {
			if err := j.dreamProcedure(ctx, tx, c.Title, c.Fact, c.Sources[0]); err != nil {
				return err
			}
			continue
		}
		var observed *time.Time
		var origin string
		if err := tx.QueryRow(ctx, `SELECT topic_id::text FROM dream_sources WHERE job_id=$1 AND source=ANY($2::uuid[]) ORDER BY (topic_id<>$3) DESC,source LIMIT 1`, j.id, c.Sources, main).Scan(&origin); err != nil {
			return err
		}
		if c.Kind == "episode" {
			if err := tx.QueryRow(ctx, "SELECT max(created_at) FROM messages WHERE id=ANY($1::uuid[])", c.Sources).Scan(&observed); err != nil {
				return err
			}
			c.Category = "general"
		}
		expires := time.Now().AddDate(0, 3, 0)
		err = m.apply(ctx, tx, MemoryChange{ChatID: book, Version: m.Version, Action: "add", ID: newID(), Body: c.Fact, Category: c.Category, lesson: c.Kind, recalledAt: observed, origin: "suggestion", sources: c.Sources, sourceTopic: origin, expires: &expires})
		if err != nil && !errors.Is(err, ErrMemoryDuplicate) && !errors.Is(err, ErrMemoryFull) {
			return err
		}
	}
	return nil
}

// correctedSince reports whether the owner reworded a note on the same subject
// after all of these messages.
func correctedSince(ctx context.Context, tx pgx.Tx, book, fact string, sources []string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT m.content_key FROM memory_records m JOIN topics t ON t.id=m.book
 WHERE (t.id=$1 OR t.is_chat) AND m.corrected_at>(SELECT max(created_at) FROM messages WHERE id=ANY($2::uuid[]))`, book, sources)
	if err != nil {
		return false, err
	}
	notes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, body := range notes {
		if err := content.Memory.Load(&body); err != nil {
			return false, err
		}
		if agenttools.SharesWord(fact, body) {
			return true, nil
		}
	}
	return false, nil
}

// Setup notes are already distilled. Never rewrite them a second time.
func queueCondensation(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,topic_id,kind,version,objective,refs,expires_at)
   SELECT 'condense:'||n.ref,n.book,'reflection','condense','Shorten one saved memory.',ARRAY[n.ref],now()+interval '1 day'
   FROM memory_records n JOIN topics t ON t.id=n.book
   WHERE t.state='active' AND (t.is_chat OR t.in_workspace)
   AND NOT n.disputed AND (n.expires_at IS NULL OR n.expires_at>now())
   AND n.category NOT IN ('identity','communication','about','example_prefer','example_avoid')
   AND n.lesson<>'episode' AND n.concise_key IS NULL AND n.observed_at<=$1 AND n.area IN ('',topic_area(n.book))
   AND NOT EXISTS(SELECT FROM agent_jobs j WHERE j.job_key='condense:'||n.ref)
   AND NOT EXISTS(SELECT FROM chat_entries e WHERE e.setup_role IS NOT NULL AND n.sources=ARRAY[e.message_id])
   ORDER BY n.observed_at LIMIT 1 ON CONFLICT DO NOTHING`, now)
	return err
}
