package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Expose only the progress of a requested group. Objectives and reports
// stay private. The speaker can still be working after every child is done.
type Investigation struct {
	Rev      int64          `json:"rev"`
	Running  int            `json:"running"`
	Summary  *MessageAnchor `json:"summary,omitempty"`
	Topic    string         `json:"topicId"`
	Message  string         `json:"messageId"`
	Total    int            `json:"total"`
	Finished int            `json:"finished"`
	Missing  int            `json:"missing"`
	ReturnAt time.Time      `json:"returnAt"`
	State    string         `json:"state"`
}

const investigationProgress = `(SELECT jsonb_agg(jsonb_build_object(
 'topicId',p.topic_id,'messageId',p.origin_id,'returnAt',date_trunc('second',p.ready_at),
 'state',CASE WHEN p.state='ready' THEN 'collecting' ELSE e.state END,
 'rev',p.revision,'running',parts.running,'summary',(SELECT jsonb_build_object('id',m.id,'seq',se.seq) FROM messages m JOIN chat_entries se ON se.message_id=m.id WHERE m.reply_to=coalesce(e.steered_into,e.message_id) AND m.erased_at IS NULL AND m.author='assistant' AND m.topic_id=p.topic_id LIMIT 1),
 'total',parts.total,'finished',parts.finished,'missing',parts.missing))
 FROM agent_jobs p JOIN topics t ON t.id=p.topic_id AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 JOIN messages src ON src.id=p.origin_id AND src.erased_at IS NULL
 LEFT JOIN agent_callbacks a ON a.job_id=p.id AND a.revision=p.revision
 LEFT JOIN chat_entries e ON e.message_id=a.message_id
 CROSS JOIN LATERAL (
    SELECT count(*) AS total,count(*) FILTER(WHERE c.state='running') AS running,count(*) FILTER(WHERE c.state='done') AS finished,
           count(*) FILTER(WHERE c.state IN ('failed','cancelled')) AS missing
    FROM agent_jobs c WHERE c.parent_id=p.id AND c.review_part>0
 ) parts
 WHERE p.review_part=0 AND p.origin_id IS NOT NULL AND p.expires_at>now()
 AND (p.state='ready' OR (p.state='done' AND e.state IN ('queued','running','failed','completed'))))`

// The parent slot is never submitted to inference. The topic speaker
// evaluates the collected reports once, when due and all leases are settled.
func (j *Job) startReviews(ctx context.Context, tx pgx.Tx, message string, p agenttools.Proposal, at *time.Time) error {
	for _, part := range p.Parts {
		if err := validateDelegation(ctx, tx, j, part, ""); err != nil {
			return err
		}
	}
	var parent string
	err := tx.QueryRow(ctx, `INSERT INTO agent_jobs(job_key,topic_id,origin_id,kind,state,objective,refs,routing_label,ready_at,review_part)
 VALUES($1,$2,$3,'worker','ready',$4,coalesce($5::uuid[],'{}'),$6,coalesce($7,now()),0) RETURNING id::text`,
		"reviews:"+message+":"+fingerprint(p.Detail), j.topic, message, p.Detail, p.Refs, p.Goal, at).Scan(&parent)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,parent_id,origin_id,topic_id,kind,depth,objective,fact,refs,section,expires_at,review_part)
 SELECT 'review:'||p.id||':'||q.n,p.id,p.origin_id,p.topic_id,'worker',1,q.task||chr(10)||p.objective,$3,p.refs,$4,p.expires_at,q.n
 FROM agent_jobs p CROSS JOIN unnest($2::text[]) WITH ORDINALITY q(task,n) WHERE p.id=$1`, parent, p.Parts, p.Title, p.Section)
	return err
}

func combinedReport(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var report string
	err := tx.QueryRow(ctx, `SELECT left(p.objective,800)||chr(10)||string_agg(
  split_part(c.objective,chr(10),1)||' — '||CASE WHEN c.state='done' THEN left(c.result,600) ELSE 'No verified result.' END,
  chr(10) ORDER BY c.review_part)
 FROM agent_jobs p JOIN agent_jobs c ON c.parent_id=p.id WHERE p.id=$1 AND c.review_part>0 GROUP BY p.id`, id).Scan(&report)
	return "Consolidate these independent reviews into one recommendation. Honor the requested interruption threshold. State any gaps.\n" + report, err
}

// Only an explicit owner request opens child findings. Keep every private
// prompt, memory and report out of workspace broadcasts and activity logs.
type ReviewPart struct {
	Retryable   bool     `json:"retryable,omitempty"`
	Prioritized bool     `json:"prioritized,omitempty"`
	ID          string   `json:"id"`
	Rev         int64    `json:"rev"`
	Name        string   `json:"name"`
	State       string   `json:"state"`
	Finding     string   `json:"finding,omitempty"`
	Sources     []string `json:"sources,omitempty"`
	Editable    bool     `json:"editable"`
}

func (s *Store) ReviewParts(ctx context.Context, message string) (Page, error) {
	if !ValidID(message) {
		return Page{}, ErrWorkInvalid
	}
	page := Page{Mode: ProtocolMode, Messages: []Message{}}
	err := s.db.QueryRow(ctx, `SELECT (SELECT id FROM topics WHERE is_chat)::text,
 jsonb_agg(jsonb_build_object('id',c.id,'rev',c.revision,'name',coalesce(nullif(split_part(c.objective,chr(10),1),''),'Review '||c.review_part),
 'state',c.state,'retryable',c.state='failed' AND c.objective<>'' AND c.expires_at>now() AND (p.state='ready' OR p.state='done' AND EXISTS(SELECT FROM agent_callbacks a JOIN chat_entries e ON e.message_id=a.message_id WHERE a.job_id=p.id AND a.revision=p.revision AND e.state IN ('failed','completed'))),'prioritized',c.prioritized,'editable',p.state='ready' AND c.state NOT IN ('failed','cancelled'),
 'finding',CASE WHEN c.state='done' AND NOT EXISTS(SELECT FROM unnest(c.refs) ref WHERE NOT EXISTS
   (SELECT FROM memory_records m WHERE m.ref=ref.ref AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now()))) THEN c.result ELSE '' END,
 'sources',ARRAY(SELECT DISTINCT n.category FROM inference_attempts i JOIN memory_reads mr ON mr.attempt=i.id
   JOIN memory_records n ON n.ref=mr.ref WHERE i.job_id=c.id AND i.disposition='committed' AND mr.opened AND NOT n.disputed
   AND (n.expires_at IS NULL OR n.expires_at>now()) AND c.state='done' ORDER BY n.category))
 ORDER BY c.review_part)
 FROM agent_jobs p JOIN agent_jobs c ON c.parent_id=p.id JOIN topics t ON t.id=p.topic_id JOIN messages src ON src.id=p.origin_id
 WHERE p.review_part=0 AND p.origin_id=$1 AND src.erased_at IS NULL AND c.review_part>0 AND c.topic_id=p.topic_id
 AND p.state IN ('ready','done') AND p.expires_at>now() AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)`, message).Scan(&page.ChatID, &page.ReviewParts)
	if err == nil && len(page.ReviewParts) == 0 {
		return Page{}, ErrWorkChanged
	}
	return page, err
}

func (c WorkChange) changeReviewPart(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev <= 0 || c.Title != "" || c.Status != "" || c.At != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	var parent string
	err := tx.QueryRow(ctx, `SELECT p.id::text FROM agent_jobs c JOIN agent_jobs p ON c.parent_id=p.id JOIN topics t ON t.id=p.topic_id
 WHERE c.id=$1 AND c.revision=$2 AND c.review_part>0 AND p.review_part=0 AND p.state='ready' AND p.expires_at>now()
 AND c.state NOT IN ('failed','cancelled') AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)`, c.Target, c.Rev).Scan(&parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Action == "cancel_review_part" && c.Answer == "" {
		err = cancelTree(ctx, tx, c.Target)
	} else if (c.Action == "prioritize_review_part" || c.Action == "reset_review_priority") && c.Answer == "" {
		tag, e := tx.Exec(ctx, `UPDATE agent_jobs SET prioritized=$3, revision=revision+1,updated_at=now()
            WHERE id=$1 AND revision=$2 AND state='queued' AND prioritized<>$3`, c.Target, c.Rev, c.Action == "prioritize_review_part")
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
	} else if c.Action == "steer_review_part" && agenttools.Text(strings.TrimSpace(c.Answer), 512) {
		err = signalOne(ctx, tx, c.Target, "owner", strings.TrimSpace(c.Answer))
	} else {
		return ErrWorkInvalid
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE agent_jobs SET revision=revision+1,updated_at=now() WHERE id=$1", parent)
	return err
}

// Only an explicit owner command can retry a failed assignment. Reopen the
// parent at a new revision so a previous summary can never be delivered twice.
func (c WorkChange) controlReviews(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || !ValidID(c.Target) || c.Rev < 1 || c.Title != "" || c.Status != "" || c.At != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	if c.Action == "retry_review_part" {
		if c.Answer != "" {
			return ErrWorkInvalid
		}
		tag, err := tx.Exec(ctx, `WITH eligible AS (
    SELECT p.id AS parent,c.id FROM agent_jobs c JOIN agent_jobs p ON p.id=c.parent_id
    JOIN topics t ON t.id=p.topic_id JOIN messages src ON src.id=p.origin_id
    WHERE c.id=$1 AND c.revision=$2 AND c.review_part>0 AND p.review_part=0 AND c.state='failed'
      AND c.expires_at>now() AND p.expires_at>now() AND src.erased_at IS NULL AND c.objective<>''
      AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
      AND (p.state='ready' OR p.state='done' AND EXISTS(SELECT FROM agent_callbacks a JOIN chat_entries e ON e.message_id=a.message_id
          WHERE a.job_id=p.id AND a.revision=p.revision AND e.state IN ('failed','completed')))
  ), retried AS (
    UPDATE agent_jobs j SET state='queued',revision=revision+1,ready_at=now(),updated_at=now(),result='',inputs='{}'
    FROM eligible k WHERE j.id=k.id RETURNING k.parent)
    UPDATE agent_jobs SET revision=revision+1,state='ready',result='',updated_at=now() WHERE id IN(SELECT parent FROM retried)`, c.Target, c.Rev)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT p.id::text FROM agent_jobs p JOIN topics t ON t.id=p.topic_id JOIN messages src ON src.id=p.origin_id
 WHERE p.origin_id=$1 AND p.revision=$2 AND p.review_part=0 AND p.state='ready' AND p.expires_at>now()
 AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible) AND src.erased_at IS NULL`, c.Target, c.Rev).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	switch c.Action {
	case "cancel_reviews":
		if c.Answer == "" {
			return cancelTree(ctx, tx, id)
		}
	case "steer_reviews":
		if agenttools.Text(strings.TrimSpace(c.Answer), 512) {
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM agent_jobs WHERE parent_id=$1 AND review_part>0 AND state NOT IN ('failed','cancelled')", id).Scan(&count); err != nil {
				return err
			}
			if count == 0 {
				return ErrWorkChanged
			}
			return signalWorker(ctx, tx, id, "owner", strings.TrimSpace(c.Answer))
		}
	}
	return ErrWorkInvalid
}
