package chat

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

// A compact snapshot is available on demand, only inside the project. No
// file content, old versions or excerpts are placed in subsequent prompts.
func (j *Job) loadRecords(ctx context.Context, tx pgx.Tx) error {
	if j.main || j.task != "" || !j.interactive || j.event || j.scheduled || j.callback != "" || currentOnly(j.owner) {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT r.id::text,(r.resolved - ARRAY['quotes','question','expense','previous','task','commitment'])::text
 FROM project_records r JOIN messages m ON m.id=r.source_id
 WHERE r.topic_id=$1 AND r.status='current' AND m.erased_at IS NULL AND `+afterForgetting("r.source_id", "r.topic_id")+`
 ORDER BY r.changed_at DESC,r.id LIMIT 100`, j.topic)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item turn.SnapshotItem
		if err := rows.Scan(&item.ID, &item.State); err != nil {
			return err
		}
		j.records = append(j.records, item)
	}
	return rows.Err()
}

func (j *Job) searchRecords(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	var result turn.SnapshotPage
	if q.Offset < 0 || len(q.Query) > 640 || j.main || len(j.records) == 0 {
		return result, ErrWorkInvalid
	}
	term := strings.ToLower(strings.TrimSpace(q.Query))
	for _, r := range j.records {
		if !strings.Contains(strings.ToLower(r.State), term) && r.ID != term {
			continue
		}
		if result.Total >= q.Offset && len(result.Entities) < 6 {
			result.Entities = append(result.Entities, r)
		}
		result.Total++
	}
	if q.Offset+len(result.Entities) < result.Total {
		result.Next = q.Offset + len(result.Entities)
	}
	return result, nil
}

type recordSource struct {
	id, digest, text string
	clipped          bool
}

func (j *Job) recordSource(ctx context.Context, tx pgx.Tx) (recordSource, error) {
	var source recordSource
	if !j.interactive || j.task != "" || j.event || j.callback != "" || j.scheduled || currentOnly(j.owner) {
		return source, ErrWorkInvalid
	}
	var excerpts []string
	// In a steered turn the latest accepted statement can be a different
	// message. Never bind a quote to the assistant-generated prompt context.
	err := tx.QueryRow(ctx, `SELECT m.id::text,CASE WHEN f.id IS NULL THEN '' ELSE `+sourceDigest+` END,m.body,
 coalesce((SELECT bool_or(clipped) FROM chat_files WHERE message_id=m.id),false),
 ARRAY(SELECT excerpt_key FROM chat_files WHERE message_id=m.id ORDER BY position)
 FROM messages m JOIN chat_entries e ON e.message_id=m.id LEFT JOIN chat_files f ON f.id=m.id
 WHERE m.topic_id=$1 AND m.author='owner' AND m.erased_at IS NULL AND NOT e.private_input AND NOT e.memory_command
 AND CASE WHEN $4 THEN f.id=$2 ELSE (m.id=$2 OR e.steered_into=$2) AND m.body=$3 AND f.id IS NULL END
 ORDER BY e.seq DESC LIMIT 1`, j.topic, j.id, j.owner, j.file != nil).Scan(&source.id, &source.digest, &source.text, &source.clipped, &excerpts)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrWorkInvalid
	}
	if err != nil || source.digest == "" {
		return source, err
	}
	for i := range excerpts {
		if err := content.Excerpt.Load(&excerpts[i]); err != nil {
			return source, err
		}
	}
	source.text = turn.JoinPages(excerpts)
	return source, nil
}

func recordKey(r agenttools.Record) string {
	if r.Reference != "" {
		return "ref:" + strings.ToLower(r.Reference)
	}
	return "title:" + strings.ToLower(strings.Join(strings.Fields(r.Title), " "))
}

func (j *Job) captureRecords(ctx context.Context, tx pgx.Tx, reply, linked string, revs map[string]int64, policy SchedulePolicy) error {
	var source recordSource
	for _, p := range j.proposals {
		if p.Tool != "capture_record" {
			continue
		}
		if source.id == "" {
			var err error
			if source, err = j.recordSource(ctx, tx); err != nil {
				return err
			}
		}
		r := *p.Record
		pages, ok := r.Cite(source.text)
		if !ok {
			return ErrWorkInvalid
		}
		topic := linked
		if p.Target != "" {
			if !j.main && p.Target != j.topic || revs[p.Target] == 0 {
				return ErrWorkInvalid
			}
			topic = p.Target
		}
		if topic != j.topic && !j.main {
			return ErrWorkInvalid
		}
		if revs[topic] > 0 {
			if err := activeRevision(ctx, tx, topic, revs[topic]); err != nil {
				return err
			}
		} else if topic != j.topic && !slices.ContainsFunc(j.proposals, func(x agenttools.Proposal) bool { return x.Tool == "create_topic" }) {
			return ErrWorkInvalid
		}
		if j.main && topic != j.topic {
			if err := linkTopic(ctx, tx, reply, topic); err != nil {
				return err
			}
		}
		if r.Previous != "" && !slices.ContainsFunc(j.records, func(x turn.SnapshotItem) bool { return x.ID == r.Previous }) {
			return ErrWorkInvalid
		}
		if (r.Task != "" && j.taskTargets[r.Task] == 0) || (r.Commitment != "" && j.commitmentRevs[r.Commitment] == 0) {
			return ErrWorkInvalid
		}

		key := recordKey(r)
		// The same bytes under a different file name are one observation.
		// A single document may describe several independent items.
		if source.digest != "" {
			if j.file.Indexed {
				continue
			}
			var duplicate bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM project_records WHERE topic_id=$1 AND file_digest=$2 AND source_id<>$3 AND status NOT IN ('dismissed','undone'))`, topic, source.digest, source.id).Scan(&duplicate); err != nil {
				return err
			}
			if duplicate {
				continue
			}
		}
		incoming := recordChange{Topic: topic, Reading: r, Key: key, Question: r.Question, Source: source.id, Rev: 1, Status: "review"}
		if j.main && topic == j.topic {
			incoming.Question = "Which project does this belong to?"
		}
		if source.clipped && incoming.Question == "" {
			incoming.Question = "This extract is incomplete. Do the details match the original?"
		}
		if !r.Supported() && incoming.Question == "" {
			incoming.Question = "Can you verify the dates and amounts against the original?"
		}
		err := tx.QueryRow(ctx, `INSERT INTO project_records(topic_id,source_id,reply_id,file_digest,reading,pages,record_key,status,question)
  VALUES($1,$2,$3,nullif($4,''),$5,$6,$7,'review',$8) ON CONFLICT (source_id,record_key) DO NOTHING RETURNING id::text`,
			topic, source.id, reply, source.digest, r, pages, key, incoming.Question).Scan(&incoming.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if r.PriceSource != "" {
			for _, w := range j.projectWork {
				if w.ID == r.PriceSource && w.Topic == topic && w.Kind == "research" && w.State == "delivered" {
					incoming.Effects.PublicSource, incoming.Effects.SourceVersion = w.ID, w.version
					break
				}
			}
		}
		incoming.Effects.CapturedTask = j.taskTargets[r.Task]
		incoming.Effects.CapturedCommitment = j.commitmentRevs[r.Commitment]
		incoming.Effects.BudgetRev = j.costVersions[topic]
		if err := incoming.reconcile(ctx, tx, policy, false); err != nil {
			return err
		}
	}
	return nil
}

type recordChange struct {
	ID, Topic, Key, Status, Source, Question, Prior string
	Rev                                             int64
	Reading                                         agenttools.Record
	Resolved                                        agenttools.Record
	Effects                                         recordEffects
}
