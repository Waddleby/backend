package chat

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// Exchange accepts inventory and events from an authenticated connector.
func (s *Store) Exchange(ctx context.Context, call connector.Call) (connector.Result, error) {
	a := call.Account
	var result connector.Result
	if !a.Valid() || call.Event != nil && !call.Event.Valid() {
		return result, ErrWorkInvalid
	}
	if len(call.Reports) > 100 {
		return result, ErrWorkInvalid
	}
	if len(call.Edges) > 0 || len(call.Reports) > 0 || !call.Captured.IsZero() || !call.Covered.IsZero() {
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
		if call.Event != nil || call.Heartbeat || call.Partial || call.Read != nil || call.Gap != "" {
			return result, ErrWorkInvalid
		}
		if a.ID == "homeassistant" {
			return s.watched(ctx, a)
		}
		return s.resume(ctx, a)
	}
	if call.Read != nil && (agenttools.Provider(a.ID) == "homeassistant" || call.Event != nil || call.Heartbeat || !call.Read.Valid(a)) || call.Heartbeat && call.Event != nil {
		return result, ErrWorkInvalid
	}
	if call.Gap != "" && call.Gap != "reconnect" && call.Gap != "overflow" && call.Gap != "read_failed" && call.Gap != "truncated" {
		return result, ErrWorkInvalid
	}
	if call.Partial && (a.ID != "homeassistant" || call.Captured.IsZero()) {
		return result, ErrWorkInvalid
	}
	if len(call.Withdrawn) > 0 && (a.ID != "homeassistant" || call.Partial || call.Event != nil) {
		return result, ErrWorkInvalid
	}
	if a.Resources == nil {
		a.Resources = []connector.Resource{}
	}
	changed := false
	err := s.withClock(ctx, "exchange", func(tx pgx.Tx) error {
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
		if len(call.Withdrawn) > 0 {
			if err := withdrawEvents(ctx, tx, a.ID, "", "", call.Withdrawn...); err != nil {
				return err
			}
			changed = true
		}
		if a.ID == "google" && call.Read != nil {
			changed, err = s.reconcileBookings(ctx, tx, a)
			if err != nil {
				return err
			}
		}
		changed = changed || call.Gap != ""
		if call.Event != nil {
			added, err := s.recordEvent(ctx, tx, a, *call.Event, time.Now())
			if err != nil {
				return err
			}
			changed = changed || added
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

// Time out interrupted work even if a sidecar was removed.
func (s *Store) expireConnectors(ctx context.Context) error {
	var expiredBatches int
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var changed bool
		var spent []string
		err := tx.QueryRow(ctx, `WITH old_hooks AS (DELETE FROM webhook_receipts WHERE received_at<now()-interval '7 days'),
 old_marks AS (DELETE FROM missed_updates WHERE recorded_at<now()-interval '30 days'),
 old_patterns AS (DELETE FROM wake_patterns WHERE updated_at<now()-interval '30 days'), uncertain AS (
 UPDATE inference_attempts SET disposition='uncertain',outcome=CASE WHEN outcome='pending' THEN 'unknown' ELSE outcome END,finished_at=coalesce(finished_at,now())
 WHERE disposition='' AND lease_at<=now()-interval '3 minutes'
   AND NOT EXISTS(SELECT FROM chat_entries e WHERE e.message_id=job_id AND e.state='running' AND e.claimed_at=lease_at AND e.renewed_at>now()-interval '3 minutes')
 ), forgotten AS (
 UPDATE connector_events SET body='' WHERE reason='triage_context' AND body<>'' AND received_at<=now()-interval '24 hours'
 ), ended AS (UPDATE chat_schedules SET due_at=NULL,cancelled=true,rev=rev+1 WHERE due_at IS NOT NULL AND expires_at<=now() RETURNING id), lost AS (
    UPDATE connector_events SET state='failed',finished_at=now(),body='',reason='expired' WHERE
      state='queued' AND held_at IS NULL AND received_at<now()-interval '24 hours' RETURNING id
   ), interrupted AS (
    -- No answer can still arrive, and recovery looked for a stored one until now.
    UPDATE connector_events e SET state='queued',started_at=NULL,failures=least(failures+CASE WHEN `+modelReady(eventRole)+` THEN 1 ELSE 0 END,3),reason='lease_expired',
     retry_at=now()+CASE WHEN failures=0 THEN interval '5 minutes' ELSE interval '1 hour' END
     WHERE state='running' AND started_at<now()-interval '3 minutes' RETURNING id,batch_id,failures
   ) SELECT EXISTS(SELECT FROM ended) OR EXISTS(SELECT FROM lost) OR count(*)>0,count(DISTINCT batch_id),
            coalesce(array_agg(id::text) FILTER (WHERE failures>2),'{}') FROM interrupted`).Scan(&changed, &expiredBatches, &spent)
		for _, id := range spent {
			if err == nil {
				err = s.passOn(ctx, tx, id)
			}
		}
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
	err := s.withClock(ctx, "background", func(tx pgx.Tx) error {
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
		case s.screening().Mode != "":
			route = "pending"
		}
		tag, err := tx.Exec(ctx, `INSERT INTO connector_events(connector,account,remote_id,body,batch_id,resource_id,resource_version,observed_at,priority,mail_sender,critical,triage,received_at,sample,cohort,prior_state,link,audience,earlier)
  SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),$11,$12,$13,$14,$15,$16,$17,$18,nullif($19::jsonb,'null') WHERE NOT EXISTS(SELECT FROM notification_preferences WHERE connector=$1 AND account=$2 AND subject=coalesce('from:'||nullif($10,''),$6) AND choice='mute') ON CONFLICT DO NOTHING`, a.ID, a.User, item.ID, item.Text, batch, item.Resource, item.Version, item.At, item.Priority || item.Critical, sender, item.Critical, route, received, item.Sample, item.Related, item.Previous, item.Origin.Link, item.Origin.Audience, item.Origin.Earlier)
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
		settled := false
		if tag.RowsAffected() > 0 {
			if settled, err = settleKnown(ctx, tx, a, item); err != nil {
				return false, err
			}
		}
		if wait := patience(a.ID, item); tag.RowsAffected() > 0 && !settled && wait > 0 {
			if _, err = tx.Exec(ctx, `UPDATE connector_events e SET check_by=e.received_at+CASE WHEN `+entryDevice+` THEN $4::interval ELSE $5::interval END
 FROM connector_accounts a WHERE a.id=e.connector AND a.account=e.account AND e.connector=$1 AND e.account=$2 AND e.remote_id=$3 AND e.triage='pending' AND NOT e.priority AND NOT `+expectedEvent, a.ID, a.User, item.ID, entryWait, wait); err != nil {
				return false, err
			}
		}
		changed = changed || tag.RowsAffected() > 0
	}
	// An earlier state from this same device no longer needs a model.
	// Priority edges remain evidence even if the device has recovered.
	if changed && a.ID == "homeassistant" {
		// A door that was opened and shut before its check keeps the opening.
		if _, err := tx.Exec(ctx, `WITH opened AS (
 SELECT DISTINCT ON (newer.id) newer.id,CASE WHEN old.prior_state<>'' THEN old.prior_state WHEN old.body LIKE '%`+connector.EarlierChange+`%' THEN split_part(old.body,'`+connector.EarlierChange+`',2)
   ELSE substring(old.body from 'At \S+ Home Assistant entity \S+ changed from "[^"]*" to "[^"]*"\.') END AS change
 FROM connector_events old JOIN connector_events newer ON newer.connector=old.connector AND newer.account=old.account AND newer.resource_id=old.resource_id AND newer.observed_at>old.observed_at
 WHERE old.connector=$1 AND old.account=$2 AND old.state='queued' AND newer.state='queued' AND newer.prior_state='' AND newer.body NOT LIKE '%`+connector.EarlierChange+`%' AND NOT old.priority
 AND old.resource_id ~ '^(alarm_control_panel|alert|binary_sensor|cover|lock|siren|valve)\.'
 ORDER BY newer.id,old.observed_at)
 UPDATE connector_events e SET prior_state=left(o.change,160) FROM opened o WHERE e.id=o.id AND o.change<>''`, a.ID, a.User); err != nil {
			return false, err
		}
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
