package chat

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

// Resume never registers an identity or issues a claim. If the connector
// died after announcing a page, replay that same page before reading again.
func (s *Store) resume(ctx context.Context, a connector.Account) (connector.Result, error) {
	var p connector.Checkpoint
	err := s.db.QueryRow(ctx, `SELECT s.cursor_value,
		CASE WHEN s.status='partial' THEN coalesce(s.covered_from,s.read_at) ELSE s.read_at END,
		c.resources,s.expected
	FROM connector_sync s JOIN connector_accounts c ON c.id=s.connector AND c.account=s.account
	WHERE c.id=$1 AND c.account=$2`, a.ID, a.User).Scan(&p.Cursor, &p.At, &p.Resources, &p.Expected)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return connector.Result{}, err
	}
	return connector.Result{OK: true, Checkpoint: &p}, nil
}

func gap(ctx context.Context, tx pgx.Tx, source, reason string) error {
	_, err := tx.Exec(ctx, `UPDATE connector_accounts SET gaps=gaps+1,last_gap=$2,gap_at=now() WHERE id=$1`, source, reason)
	return err
}

func registerRead(ctx context.Context, tx pgx.Tx, call connector.Call) error {
	a, r := call.Account, call.Read
	// A partial listing still has durable observations, but its timestamp
	// cannot become the lower bound for the next search.
	status := r.Status
	if call.Gap == "truncated" {
		status = "partial"
	}
	if r.Expected == nil {
		r.Expected = []connector.Change{}
	}
	tag, err := tx.Exec(ctx, `INSERT INTO connector_sync(connector,account,next_cursor,expected,read_at,covered_from,status,filtered)
	SELECT $1,$2,$3,$4,$5,$6,$7,$8 WHERE $9='' OR EXISTS(SELECT FROM connector_sync WHERE connector=$1 AND account=$2)
	ON CONFLICT(connector,account) DO UPDATE SET next_cursor=excluded.next_cursor,expected=excluded.expected,read_at=excluded.read_at,
	covered_from=excluded.covered_from,status=excluded.status,filtered=excluded.filtered
	WHERE connector_sync.cursor_value=$9 AND connector_sync.expected='[]' AND connector_sync.read_at<=excluded.read_at`,
		a.ID, a.User, r.Next, r.Expected, r.At, optionalTime(r.From), status, r.Filtered, r.Previous)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	if r.Status == "reset" {
		if err = gap(ctx, tx, a.ID, "cursor_reset"); err != nil {
			return err
		}
	}
	return advanceCursor(ctx, tx, a)
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Redelivery can match a committed ID or another ID for the same revision.
// Only advance after every lane has an SQL disposition, including exclusions.
func advanceCursor(ctx context.Context, tx pgx.Tx, a connector.Account) error {
	_, err := tx.Exec(ctx, `UPDATE connector_sync s SET cursor_value=next_cursor,expected='[]'
	WHERE s.connector=$1 AND s.account=$2 AND NOT EXISTS (
	SELECT FROM jsonb_array_elements(s.expected) x WHERE
	NOT EXISTS(SELECT FROM connector_events e WHERE e.connector=$1 AND e.account=$2
	  AND (e.remote_id=x->>'id' OR e.resource_id=x->>'resource' AND e.resource_version=x->>'version'))
	AND NOT EXISTS(SELECT FROM connector_exclusions e WHERE e.connector=$1 AND e.account=$2 AND e.remote_id=x->>'id'))`, a.ID, a.User)
	return err
}

// read_at records provider contact. A poll for work must never replace the
// evidence snapshot or move its timestamp, even when the connector restarts.
// An event without resources says nothing about the inventory either.
func updateInventory(ctx context.Context, tx pgx.Tx, call connector.Call) (bool, error) {
	a := call.Account
	event := call.Event != nil && len(a.Resources) == 0
	if call.Heartbeat || call.Partial || event {
		tag, err := tx.Exec(ctx, `UPDATE connector_accounts SET seen_at=now(),display_label=coalesce(nullif($3,''),display_label) WHERE id=$1 AND account=$2`, a.ID, a.User, a.Label)
		known := err == nil && tag.RowsAffected() > 0
		if err == nil && !known && !event {
			return false, ErrWorkChanged
		}
		if known && call.Gap != "" {
			err = gap(ctx, tx, a.ID, call.Gap)
		}
		if err != nil || known {
			return call.Partial, err
		}
		// The first event of a new account creates it below.
	}
	var old string
	err := tx.QueryRow(ctx, `SELECT account FROM connector_accounts WHERE id=$1`, a.ID).Scan(&old)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	switched := old != "" && old != a.User
	if switched {
		if a.ID == "google" {
			if _, err = tx.Exec(ctx, `WITH old AS (
				UPDATE booking_findings SET state='unverified',generation=generation+1,mode='off',updated_at=now(),members='[]'
				WHERE account=$1 RETURNING draft_id
			) UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending' AND id IN (SELECT draft_id FROM old)`, old); err != nil {
				return false, err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO retired_connectors(connector,account) VALUES($1,$2) ON CONFLICT DO NOTHING`, a.ID, old); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM retired_connectors WHERE connector=$1 AND account=$2`, a.ID, a.User); err != nil {
			return false, err
		}
		if err = withdrawEvents(ctx, tx, a.ID, "", a.User); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM connector_sync WHERE connector=$1`, a.ID); err != nil {
			return false, err
		}
	}
	at := time.Now()
	if call.Read != nil {
		at = call.Read.At
	}
	tag, err := tx.Exec(ctx, `INSERT INTO connector_accounts(id,account,resources,read_at,display_label,owner_context) VALUES($1,$2,coalesce($3::jsonb,'[]'),$4,$6,$7)
   ON CONFLICT(id) DO UPDATE SET address=CASE WHEN connector_accounts.account=excluded.account THEN connector_accounts.address ELSE '' END,owner_context=excluded.owner_context,display_label=excluded.display_label,account=excluded.account,resources=excluded.resources,seen_at=now(),read_at=excluded.read_at
   WHERE $5 OR connector_accounts.owner_context<>excluded.owner_context OR connector_accounts.display_label<>excluded.display_label OR connector_accounts.seen_at<now()-interval '10 seconds' OR connector_accounts.account<>excluded.account OR connector_accounts.resources<>excluded.resources`, a.ID, a.User, a.Resources, at, call.Read != nil || call.Gap != "" || len(call.Edges) > 0, a.Label, a.Context)
	if err != nil {
		return false, err
	}
	if switched {
		err = gap(ctx, tx, a.ID, "account_changed")
	}
	if err == nil && call.Gap != "" {
		err = gap(ctx, tx, a.ID, call.Gap)
	}
	if err == nil && call.Read != nil {
		err = registerRead(ctx, tx, call)
	}
	return tag.RowsAffected() > 0, err
}
