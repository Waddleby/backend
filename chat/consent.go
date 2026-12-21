package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func action(id, version string, p agenttools.Proposal, b connector.Binding) connector.Write {
	return connector.Write{Goal: p.Goal, FollowUp: p.FollowUp, ID: id, Version: version, Operation: p.Operation, Destination: p.Destination, Title: p.Title, Body: p.Detail, Binding: b}
}

// The clock is locked. Withdraw stale proposals and unspent approvals
// together. An executing request is never made claimable again.
func retireStale(ctx context.Context, tx pgx.Tx) (bool, error) {
	tag, err := tx.Exec(ctx, `WITH retired AS (
		UPDATE connector_writes w SET state='expired',receipt_reason='changed',changed_at=now()
		FROM approval_status s WHERE s.request_id=w.request_id AND s.reason='changed' RETURNING w.request_id
	), cancelled AS (
		UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending' AND id IN(SELECT request_id FROM retired)
	) SELECT request_id FROM retired`)
	return tag.RowsAffected() > 0, err
}

// A linked comment can depend on another connector. Each sidecar sees
// only a request to poll its own provider. Never wait for network I/O
// inside the claim transaction.
func claimWrite(ctx context.Context, tx pgx.Tx, a connector.Account, result *connector.Result) error {
	if agenttools.Provider(a.ID) != "homeassistant" {
		err := tx.QueryRow(ctx, `SELECT EXISTS (
		  SELECT FROM connector_sync s JOIN connector_writes w
		    ON w.state='approved' AND w.changed_at>now()-interval '2 minutes'
		   AND ((w.connector=s.connector AND w.account=s.account)
		     OR w.binding->'evidence' @> jsonb_build_array(jsonb_build_object('source',s.connector,'account',s.account)))
		  WHERE s.connector=$1 AND s.account=$2 AND s.read_at<=w.changed_at)`, a.ID, a.User).Scan(&result.Refresh)
		if err != nil || result.Refresh {
			return err
		}
	}
	if len(a.Operations) == 0 {
		return nil
	}
	var id, version, digest string
	var p agenttools.Proposal
	var binding connector.Binding
	err := tx.QueryRow(ctx, `SELECT w.request_id::text,w.resource_version,w.digest,w.binding,r.proposal
		FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id
		JOIN approval_status guard ON guard.request_id=w.request_id
		WHERE w.connector=$1 AND w.account=$2 AND w.state='approved' AND r.state='approved' AND guard.reason=''
		AND r.proposal->>'operation'=ANY($3::text[]) AND w.changed_at>now()-interval '2 minutes'
		AND NOT EXISTS(SELECT FROM connector_sync s
			WHERE (s.read_at<=w.changed_at OR s.expected<>'[]') AND
			((w.connector=s.connector AND w.account=s.account)
			  OR w.binding->'evidence' @> jsonb_build_array(jsonb_build_object('source',s.connector,'account',s.account))))
		ORDER BY w.changed_at LIMIT 1 FOR UPDATE OF w`, a.ID, a.User, a.Operations).Scan(&id, &version, &digest, &binding, &p)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	w := action(id, version, p, binding)
	w.Digest = digest
	now := time.Now()
	w.Deadline = now.Add(45 * time.Second)
	if expires := time.Unix(binding.Expires, 0); expires.Before(w.Deadline) {
		w.Deadline = expires
	}
	if !w.Authorized(a.ID, a.User, now) || !p.Valid() || p.Integration != a.ID || p.Tool != "connector_write" || !slices.Contains(a.Operations, w.Operation) {
		return ErrWorkChanged
	}
	if _, err = tx.Exec(ctx, `UPDATE connector_writes SET state='executing',changed_at=now() WHERE request_id=$1`, id); err != nil {
		return err
	}
	result.Write = &w
	return nil
}

type reviewDelivery int

const (
	reviewNow reviewDelivery = iota
	reviewQuiet
	reviewInBrief
)

func stageWrite(ctx context.Context, tx pgx.Tx, topic, message string, p agenttools.Proposal, account, version string, quiet bool, b connector.Binding) error {
	when := reviewNow
	if quiet {
		when = reviewQuiet
	}
	return stageReview(ctx, tx, topic, message, p, account, version, when, b)
}

func stageReview(ctx context.Context, tx pgx.Tx, topic, message string, p agenttools.Proposal, account, version string, when reviewDelivery, b connector.Binding) error {
	if err := activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	if p.Operation == "create_email" && b.Follows == "" && (b.Reference != "" || b.Investigation != "") && p.Goal == "" && len(p.Destination) <= 160 {
		p.Goal = "Confirm the booking correction"
		p.FollowUp = "Hello, could you confirm the updated booking date in writing? Thank you."
	}
	if p.Tool != "connector_write" || !p.Valid() || !connector.Supports(p.Integration, p.Operation) {
		return ErrWorkInvalid
	}
	if b.Revision == 0 {
		b.Revision = 1
	}
	b.Message = message
	b.Expires = time.Now().Add(24 * time.Hour).Unix()
	if version != "" {
		b.Evidence = append(b.Evidence, connector.Evidence{Source: p.Integration, Account: account, Resource: p.Destination, Version: version})
	}
	id := newID()
	digest := action(id, version, p, b).Fingerprint(p.Integration, account)
	if digest == "" {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `INSERT INTO chat_requests(id,topic_id,message_id,proposal,target_rev)
 SELECT $1,$2,$3,$4,0 FROM connector_accounts WHERE id=$5 AND account=$6 AND $7=ANY(operations)
 AND seen_at>now()-interval '60 seconds' AND read_at>now()-interval '5 minutes'`, id, topic, message, p, p.Integration, account, p.Operation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	_, err = tx.Exec(ctx, `INSERT INTO connector_writes(request_id,connector,account,resource_version,before_state,binding,digest) VALUES($1,$2,$3,$4,
 CASE WHEN split_part($2,'_',1)='homeassistant' THEN (SELECT r->>'state' FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.id=$2 AND r->>'id'=$5 AND r->>'version'=$4) END,$6,$7)`, id, p.Integration, account, version, p.Destination, b, digest)
	if err != nil {
		return err
	}
	var reason string
	if err = tx.QueryRow(ctx, "SELECT reason FROM approval_status WHERE request_id=$1", id).Scan(&reason); err != nil {
		return err
	}
	if reason != "" {
		return ErrWorkChanged
	}
	if when == reviewQuiet {
		if err = recordNotice(ctx, tx, id, "approval", "deferred", "quiet_hours", nil); err != nil {
			return err
		}
		return holdForBrief(ctx, tx, id, "approval", topic, "", nil)
	}
	if err = recordNotice(ctx, tx, id, "approval", "delivered", "review", &message); err != nil {
		return err
	}
	if when == reviewInBrief {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO chat_push(request_id,device_id) SELECT $1,id FROM push_devices`, id)
	return err
}
