package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// Exchange accepts inventory from an authenticated connector. Approval and
// the payload of any claimed write come from the store, never the connector.
func (s *Store) Exchange(ctx context.Context, call connector.Call) (connector.Result, error) {
	a := call.Account
	var result connector.Result
	if !a.Valid() || call.Event != nil && (call.Receipt != nil || !call.Event.Valid()) {
		return result, ErrWorkInvalid
	}
	if len(call.Reports) > 100 {
		return result, ErrWorkInvalid
	}
	if len(call.Edges) > 0 || len(call.Reports) > 0 || !call.Captured.IsZero() {
		now := time.Now()
		if agenttools.Provider(a.ID) != "homeassistant" || call.Captured.Before(now.Add(-time.Minute)) || call.Captured.After(now.Add(time.Minute)) || len(call.Edges) > connector.EdgeLimit || call.Heartbeat || call.Event != nil {
			return result, ErrWorkInvalid
		}
		for i, e := range call.Edges {
			if !e.Valid(now) || e.At.After(call.Captured) || i > 0 && e.At.Before(call.Edges[i-1].At) {
				return result, ErrWorkInvalid
			}
		}
	}
	if call.Resume {
		if call.Receipt != nil || call.Event != nil || call.Heartbeat || call.Read != nil || call.Gap != "" || agenttools.Provider(a.ID) == "homeassistant" {
			return result, ErrWorkInvalid
		}
		return s.resume(ctx, a)
	}
	if call.Read != nil && (agenttools.Provider(a.ID) == "homeassistant" || call.Event != nil || call.Receipt != nil || call.Heartbeat || !call.Read.Valid(a)) || call.Heartbeat && call.Event != nil {
		return result, ErrWorkInvalid
	}
	if call.Gap != "" && call.Gap != "reconnect" && call.Gap != "overflow" && call.Gap != "read_failed" && call.Gap != "truncated" {
		return result, ErrWorkInvalid
	}
	if a.Resources == nil {
		a.Resources = []connector.Resource{}
	}
	changed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockClock(ctx, tx); err != nil {
			return err
		}
		snapshot, err := updateInventory(ctx, tx, call)
		if err != nil {
			return err
		}
		if a.ID == "homeassistant" && (snapshot || len(call.Edges) > 0 || len(call.Reports) > 0) {
			changed, err = s.checkWatches(ctx, tx, call, &result)
			if err != nil {
				return err
			}
		}
		if a.ID == "google" && call.Read != nil {
			changed, err = s.reconcileBookings(ctx, tx, a, call.Read.Status == "baseline" || call.Read.Status == "reset")
			if err != nil {
				return err
			}
		}
		changed = changed || call.Gap != ""
		if snapshot {
			retired, err := retireStale(ctx, tx)
			if err != nil {
				return err
			}
			changed = changed || retired
		}
		switch {
		case call.Read != nil || call.Gap != "":
			// Publishing a snapshot cannot spend an approval.
		case call.Event != nil:
			added, err := s.recordEvent(ctx, tx, a, *call.Event, time.Now())
			if err != nil {
				return err
			}
			changed = changed || added
		case call.Receipt != nil:
			r := call.Receipt
			if !validReceipt(a.ID, *r) || !ValidID(r.ID) || (r.Outcome != "completed" && r.Outcome != "failed" && r.Outcome != "unknown") {
				return ErrWorkInvalid
			}
			tag, err := tx.Exec(ctx, `UPDATE connector_writes SET state=$4,receipt_reason=nullif($5,''),observation=nullif($6,''),changed_at=now() WHERE request_id=$1 AND connector=$2 AND account=$3 AND state='executing'`, r.ID, a.ID, a.User, r.Outcome, r.Reason, r.Observed)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 && r.Outcome == "completed" {
				if err := waitForOutcome(ctx, tx, *r, s.schedule.now()); err != nil {
					return err
				}
			}
			changed = changed || tag.RowsAffected() > 0
		default:
			if err = claimWrite(ctx, tx, a, &result); err != nil {
				return err
			}
			changed = changed || result.Write != nil
		}
		if changed {
			return publishWork(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return connector.Result{}, err
	}
	if changed {
		s.changes.notify()
	}
	result.OK = true
	return result, nil
}

func (j *Job) proposeWrite(ctx context.Context, tx pgx.Tx, message string, p agenttools.Proposal, quiet bool) error {
	var account, version string
	for _, a := range j.connectors {
		if a.ID == p.Integration && slices.Contains(a.Operations, p.Operation) {
			account = a.User
			if agenttools.Provider(a.ID) != "google" && (len(a.Resources) > 0 || agenttools.Provider(a.ID) == "homeassistant") {
				for _, r := range a.Resources {
					if r.ID == p.Destination && r.Writable && p.AllowedAction(r.Actions) {
						version = r.Version
					}
				}
				if version == "" {
					return ErrWorkInvalid
				}
			}
		}
	}
	if !j.interactive || account == "" || j.scheduled || j.task != "" || !p.Valid() || p.Tool != "connector_write" {
		return ErrWorkInvalid
	}
	return requestWrite(ctx, tx, j.topic, message, p, account, version, quiet)
}

// Staging an exact draft never grants permission to deliver it.
func requestWrite(ctx context.Context, tx pgx.Tx, topic, message string, p agenttools.Proposal, account, version string, quiet bool) error {
	return stageWrite(ctx, tx, topic, message, p, account, version, quiet, connector.Binding{})
}

func (c WorkChange) decideWrite(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Rev != 0 || (c.Action != "confirm_write" && c.Action != "decline") {
		return ErrWorkInvalid
	}
	state := "declined"
	if c.Action == "confirm_write" {
		// Compare the exact payload again, even if a pending row has been
		// rewritten underneath an older client.
		var source, account, version string
		var proposal agenttools.Proposal
		var binding connector.Binding
		err := tx.QueryRow(ctx, `SELECT w.connector,w.account,w.resource_version,w.binding,r.proposal
		FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id
		WHERE w.request_id=$1 AND w.state='pending' AND r.state='pending' AND w.digest=$2
		FOR UPDATE OF w,r`, c.Target, c.Digest).Scan(&source, &account, &version, &binding, &proposal)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		if err != nil {
			return err
		}
		if c.Digest == "" || !connector.Supports(source, proposal.Operation) || proposal.Integration != source || !proposal.Valid() ||
			action(c.Target, version, proposal, binding).Fingerprint(source, account) != c.Digest {
			return ErrWorkChanged
		}
		state = "approved"
	}
	tag, err := tx.Exec(ctx, `UPDATE connector_writes w SET state=$2,changed_at=now()
 WHERE w.request_id=$1 AND w.state='pending' AND ($2='declined' OR
	(w.digest=$3 AND EXISTS(SELECT FROM approval_status WHERE request_id=w.request_id AND reason='')))`, c.Target, state, c.Digest)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	_, err = tx.Exec(ctx, "UPDATE chat_requests SET state=$2,resolved_at=now() WHERE id=$1", c.Target, state)
	return err
}

// Time out unclaimed approvals and interrupted work even if a sidecar was removed.
func (s *Store) expireConnectors(ctx context.Context) error {
	var expiredBatches int
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var changed bool
		err := tx.QueryRow(ctx, `WITH old_hooks AS (DELETE FROM webhook_receipts WHERE received_at<now()-interval '7 days'),
 old_marks AS (DELETE FROM missed_updates WHERE recorded_at<now()-interval '30 days'),
 old_patterns AS (DELETE FROM wake_patterns WHERE updated_at<now()-interval '30 days'), uncertain AS (
 UPDATE inference_attempts SET disposition='uncertain',outcome=CASE WHEN outcome='pending' THEN 'unknown' ELSE outcome END,finished_at=coalesce(finished_at,now())
 WHERE disposition='' AND lease_at<=now()-interval '3 minutes'
 ), forgotten AS (
 UPDATE connector_events SET body='' WHERE reason='triage_context' AND body<>'' AND received_at<=now()-interval '24 hours'
 ), expired AS (
    UPDATE connector_writes SET state=CASE WHEN state='executing' THEN 'unknown' ELSE 'expired' END,changed_at=now()
    WHERE (state='pending' AND changed_at<=now()-interval '24 hours')
       OR (state='approved' AND changed_at<=now()-interval '2 minutes')
       OR (state='executing' AND changed_at<=now()-interval '1 minute') RETURNING request_id
   ), closed AS (
    UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE id IN (SELECT request_id FROM expired) AND state='pending'
   ), ended AS (UPDATE chat_schedules SET due_at=NULL,cancelled=true,rev=rev+1 WHERE due_at IS NOT NULL AND expires_at<=now() RETURNING id), lost AS (
    UPDATE connector_events SET state='failed',finished_at=now(),body='',reason=CASE WHEN state='queued' THEN 'expired' ELSE 'lease_expired' END WHERE
      (state='running' AND started_at<now()-interval '3 minutes') OR (state='queued' AND received_at<now()-interval '24 hours') RETURNING batch_id,reason
   ) SELECT EXISTS(SELECT FROM expired) OR EXISTS(SELECT FROM ended) OR count(*)>0,
            count(DISTINCT batch_id) FILTER (WHERE reason='lease_expired') FROM lost`).Scan(&changed, &expiredBatches)
		return changed, err
	})
	if err == nil {
		s.Metrics.AddFailures("event", expiredBatches)
		return s.pruneRefusals(ctx)
	}
	return err
}

func (s *Store) connectorChange(ctx context.Context, fn func(pgx.Tx) (bool, error)) error {
	var changed bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockClock(ctx, tx); err != nil {
			return err
		}
		var err error
		changed, err = fn(tx)
		if err == nil && changed {
			return publishWork(ctx, tx)
		}
		return err
	})
	if err == nil && changed {
		s.changes.notify()
	}
	return err
}

// A retry creates a fresh approval with the latest state and revision. It
// never reopens the original decision or resubmits an uncertain outcome.
func (c WorkChange) retryHome(ctx context.Context, tx pgx.Tx, quiet bool) error {
	if c.Target == "" || c.Booking != nil || c.Rev != 0 || c.Restore != 0 || c.Title != "" || c.Answer != "" || c.At != "" || c.Status != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	var topic, account string
	var p agenttools.Proposal
	var r connector.Resource
	err := tx.QueryRow(ctx, `SELECT q.topic_id::text,w.account,q.proposal,r.value
 FROM connector_writes w JOIN chat_requests q ON q.id=w.request_id
 JOIN connector_accounts a ON a.id=w.connector AND a.account=w.account
 CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE q.id=$1 AND w.connector='homeassistant' AND (w.state='failed' OR w.state='expired' AND w.receipt_reason='changed') AND NOT w.retried
 AND a.seen_at>now()-interval '60 seconds' AND r.value->>'id'=q.proposal->>'destination'`, c.Target).Scan(&topic, &account, &p, &r)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if !r.Writable || !p.Valid() || !p.AllowedAction(r.Actions) || r.Version == "" {
		return ErrWorkChanged
	}
	mid := newID()
	if _, err = appendMessage(ctx, tx, topic, mid, "Review the current device state before trying again.", nil, nil); err != nil {
		return err
	}
	if err = requestWrite(ctx, tx, topic, mid, p, account, r.Version, quiet); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE connector_writes SET retried=true WHERE request_id=$1", c.Target)
	return err
}

func validReceipt(source string, r connector.Receipt) bool {
	if r.Sent != "" || r.Thread != "" {
		if agenttools.Provider(source) != "google" || r.Outcome != "completed" || !agenttools.Text(r.Sent, 80) || !agenttools.Text(r.Thread, 80) {
			return false
		}
	}
	if len(r.Observed) > 256 || strings.ContainsAny(r.Observed, "\r\n\x00") {
		return false
	}
	if r.Reason == "" {
		return r.Observed == ""
	}
	if agenttools.Provider(source) != "homeassistant" {
		return false
	}
	switch r.Reason {
	case "verified":
		return r.Outcome == "completed" && r.Observed != ""
	case "accepted":
		return r.Outcome == "completed" && r.Observed == ""
	case "changed", "unavailable", "rejected":
		return r.Outcome == "failed" && r.Observed == ""
	case "unconfirmed":
		return r.Outcome == "unknown"
	}
	return false
}

// Ingest does not refresh credentials, writable resources or the live snapshot.
// The first heartbeat may race delivery. Leave the event in JetStream until
// the connector has established its principal.
func (s *Store) Ingest(ctx context.Context, a connector.Account, e connector.Event, received time.Time) error {
	if !a.Valid() || !e.Valid() {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var current string
		if err := tx.QueryRow(ctx, "SELECT account FROM connector_accounts WHERE id=$1", a.ID).Scan(&current); err != nil {
			return false, err
		}
		if current != a.User {
			var retired bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM retired_connectors WHERE connector=$1 AND account=$2)`, a.ID, a.User).Scan(&retired); err != nil {
				return false, err
			}
			if retired {
				return false, connector.ErrRetired
			}
			return false, ErrWorkChanged
		}
		changed, err := s.recordEvent(ctx, tx, a, e, received)
		if err == nil && agenttools.Provider(a.ID) != "homeassistant" {
			err = advanceCursor(ctx, tx, a)
		}
		return changed, err
	})
}
func (s *Store) recordEvent(ctx context.Context, tx pgx.Tx, a connector.Account, event connector.Event, received time.Time) (bool, error) {
	changed := false
	items := event.Items
	if len(items) == 0 {
		items = []connector.Observation{{ID: event.ID, Text: event.Text, Critical: event.Critical}}
	}
	batch := newID()
	for _, item := range items {
		var sender string
		if agenttools.Provider(a.ID) == "google" && strings.HasPrefix(item.Resource, "mail:") {
			for _, r := range a.Resources {
				if r.ID != item.Resource || r.Version != item.Version {
					continue
				}
				if addr, _, ok := strings.Cut(r.State, " · "); ok && agenttools.Mailbox(addr) {
					sender = addr
				}
			}
		}
		route := ""
		switch {
		case item.Critical:
			route = "direct"
		case item.Priority:
			route = "priority"
		case s.triage.Mode != "":
			route = "pending"
		}
		tag, err := tx.Exec(ctx, `INSERT INTO connector_events(connector,account,remote_id,body,batch_id,resource_id,resource_version,observed_at,priority,mail_sender,critical,triage,received_at,sample,cohort)
  SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),$11,$12,$13,$14,$15 WHERE NOT EXISTS(SELECT FROM notification_preferences WHERE connector=$1 AND account=$2 AND subject=coalesce('from:'||nullif($10,''),$6) AND choice='mute') ON CONFLICT DO NOTHING`, a.ID, a.User, item.ID, item.Text, batch, item.Resource, item.Version, item.At, item.Priority || item.Critical, sender, item.Critical, route, received, item.Sample, item.Related)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 0 && agenttools.Provider(a.ID) != "homeassistant" {
			_, err = tx.Exec(ctx, `INSERT INTO connector_exclusions(connector,account,remote_id,reason)
			SELECT $1,$2,$3,'muted' WHERE NOT EXISTS(SELECT FROM connector_events WHERE connector=$1 AND account=$2 AND remote_id=$3)
			ON CONFLICT DO NOTHING`, a.ID, a.User, item.ID)
			if err != nil {
				return false, err
			}
		}
		changed = changed || tag.RowsAffected() > 0
	}
	if changed && a.ID == "google" {
		if err := consumeBookingEvents(ctx, tx); err != nil {
			return false, err
		}
	}
	// An earlier state from this same device no longer needs a model.
	// Priority edges remain evidence even if the device has recovered.
	if changed && a.ID == "homeassistant" {
		_, err := tx.Exec(ctx, `UPDATE connector_events old SET state='silent',reason='replaced',body='',finished_at=now(),counted=false
 WHERE connector=$1 AND account=$2 AND state='queued' AND resource_id<>'' AND NOT priority
 AND EXISTS(SELECT FROM connector_events newer WHERE newer.connector=old.connector AND newer.account=old.account
 AND newer.resource_id=old.resource_id AND newer.observed_at>old.observed_at)`, a.ID, a.User)
		if err != nil {
			return false, err
		}
	}

	return changed, nil
}
