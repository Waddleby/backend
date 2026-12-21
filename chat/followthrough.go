package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// Start the clock only in the transaction accepting a successful receipt.
// This is local bookkeeping. Only a fresh, explicitly approved proposal can
// create another delivery.
func waitForOutcome(ctx context.Context, tx pgx.Tx, r connector.Receipt, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO chat_commitments(topic_id,origin,title,due_at,source,account,cue,write_id,sent_id,reply_thread,created_at)
        SELECT q.topic_id,q.message_id,q.proposal->>'goal',$2,w.connector,w.account,
               q.proposal->>'destination',w.request_id,$3,$4,$5
        FROM connector_writes w JOIN chat_requests q ON q.id=w.request_id
        WHERE w.request_id=$1 AND w.state='completed' AND q.state='approved'
          AND q.proposal->>'operation' IN ('create_email','create_comment')
          AND q.proposal->>'goal'<>'' AND q.proposal->>'followUp'<>''
        ON CONFLICT(write_id) DO NOTHING`, r.ID, now.Add(48*time.Hour), r.Sent, r.Thread, now)
	return err
}

// Silence, a cancellation and an ambiguous response cannot establish a
// corrected reservation. Require a newer matching confirmation and calendar.
func confirmCorrection(ctx context.Context, tx pgx.Tx, account, ref, day string, generation int64) error {
	_, err := tx.Exec(ctx, `WITH resolved AS (
       UPDATE chat_commitments c SET state='done',revision=revision+1,updated_at=now(),
          evidence='Confirmation and calendar both show '||$3::text||'.'
       FROM connector_writes w
       WHERE w.request_id=c.write_id AND c.state IN ('waiting','due')
         AND c.source='google' AND c.account=$1 AND w.binding->>'reference'=$2
         AND (w.binding->>'generation')::bigint<$4 RETURNING c.id
     ) DELETE FROM brief_items WHERE kind='commitment' AND source_id IN(SELECT id FROM resolved)`, account, ref, day, generation)
	return err
}

const followupProjection = `(SELECT jsonb_build_object('destination',f.destination,'draft',f.draft,
    'reviewable',NOT f.binding ? 'investigation' AND f.operation=ANY(a.operations))
 FROM pending_followups f JOIN connector_accounts a ON a.id=f.connector
 WHERE f.id=c.id AND NOT EXISTS(SELECT FROM connector_writes w WHERE w.binding->>'follows'=c.id::text AND w.binding->>'revision'=c.revision::text))`

func (c WorkChange) reviewFollowup(ctx context.Context, tx pgx.Tx, quiet bool) error {
	if c.fromProposal || c.Booking != nil || c.Restore != 0 || c.Target == "" || c.Rev <= 0 || c.Title != "" || c.Status != "" || c.Cooldown != "" || c.At != "" || strings.TrimSpace(c.Answer) == "" {
		return ErrWorkInvalid
	}
	var topic, account, version string
	p := agenttools.Proposal{Tool: "connector_write", Detail: c.Answer}
	var binding connector.Binding
	err := tx.QueryRow(ctx, `SELECT f.topic_id::text,f.account,f.connector,f.operation,f.destination,f.subject,
             f.binding,f.sent_id,f.reply_thread,coalesce((SELECT e->>'version' FROM jsonb_array_elements(a.resources) e
               WHERE e->>'id'=f.destination AND e->>'writable'='true' LIMIT 1),'')
         FROM pending_followups f JOIN connector_accounts a ON a.id=f.connector
         WHERE f.id=$1 AND f.revision=$2 AND NOT f.binding ? 'investigation'
         AND NOT EXISTS(SELECT FROM connector_writes w WHERE w.binding->>'follows'=f.id::text AND w.binding->>'revision'=f.revision::text)`, c.Target, c.Rev).
		Scan(&topic, &account, &p.Integration, &p.Operation, &p.Destination, &p.Title, &binding, &binding.Sent, &binding.ReplyThread, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if p.Integration != "google" {
		if version == "" {
			return ErrWorkChanged
		}
		binding.Evidence = nil
	}
	binding.Follows = c.Target
	binding.Revision = c.Rev
	id := newID()
	if _, err = appendMessage(ctx, tx, topic, id, "Review this follow-up before sending.", nil, nil); err != nil {
		return err
	}
	return stageWrite(ctx, tx, topic, id, p, account, version, quiet, binding)
}
