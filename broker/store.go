// Package broker stores the immutable supplier-week replay in PostgreSQL.
package broker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/week"
)

const fixtureID = "1f7dc061-658a-458e-8c08-aa7e368e9382"
const timestamp = "2006-01-02T15:04:05.000Z"

func Doctor(ctx context.Context, db *pgx.Conn) error {
	var ready bool
	err := db.QueryRow(ctx, `
        SELECT current_user='broker_login'
            AND (SELECT count(*) FROM schema_versions WHERE version IN (1,2) AND checksum IS NOT NULL)=2
            AND (SELECT count(*) FROM topics WHERE is_chat)=1`).Scan(&ready)
	if err != nil {
		return fmt.Errorf("check database bootstrap: %w", err)
	}
	if !ready {
		return errors.New("database bootstrap incomplete")
	}
	return nil
}

func Activity(ctx context.Context, db *pgx.Conn) ([]week.Decision, error) {
	rows, err := db.Query(ctx, `
        SELECT d.at_time, d.outcome, d.reason_code, d.coverage->>'status',
            (d.coverage->>'revision')::int, (d.coverage->>'assessed')::boolean,
            COALESCE(i.summary, d.coverage->>'summary'), d.coverage->>'nextCheck'
        FROM decisions d JOIN occurrences o ON d.occurrence_id=o.id
        LEFT JOIN items i ON d.item_id=i.id
        WHERE o.commitment_id=$1 ORDER BY d.at_time`, fixtureID)
	if err != nil {
		return nil, fmt.Errorf("query activity: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (week.Decision, error) {
		var d week.Decision
		var at time.Time
		err := row.Scan(&at, &d.Outcome, &d.Reason, &d.Coverage, &d.Revision, &d.Assessed, &d.Summary, &d.NextCheck)
		d.At = at.UTC().Format(timestamp)
		return d, err
	})
}

// Publish serializes one offline fixture, including its deterministic peer.
// Live inference must use separate leases outside the transaction.
func Publish(ctx context.Context, db *pgx.Conn, generate func(context.Context) ([]week.Decision, error)) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7112901)"); err != nil {
			return fmt.Errorf("lock supplier week: %w", err)
		}
		var topic string
		err := tx.QueryRow(ctx, `
            INSERT INTO commitments(id,topic_id,kind,origin,owner,state,objective,stop_condition,reporting)
            VALUES ($1,(SELECT id FROM topics WHERE is_chat),'brief','default','assistant','observing',
                    'Supplier week v1','End of fixture','every')
            ON CONFLICT(id) DO NOTHING RETURNING topic_id::text`, fixtureID).Scan(&topic)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("create commitment: %w", err)
		}
		decisions, err := generate(ctx)
		if err != nil {
			return fmt.Errorf("generate supplier week: %w", err)
		}
		if len(decisions) == 0 {
			return errors.New("supplier week has no decisions")
		}
		var at time.Time
		for _, d := range decisions {
			at, err = time.Parse(timestamp, d.At)
			if err != nil {
				return fmt.Errorf("parse decision time: %w", err)
			}
			if err := insertDecision(ctx, tx, topic, at, d); err != nil {
				return fmt.Errorf("publish decision at %s: %w", d.At, err)
			}
		}
		_, err = tx.Exec(ctx, "UPDATE commitments SET state='done',closed_at=$2 WHERE id=$1", fixtureID, at)
		return err
	})
}

func insertDecision(ctx context.Context, tx pgx.Tx, topic string, at time.Time, d week.Decision) error {
	key := "supplier-week:v1:" + d.At
	var occurrence string
	err := tx.QueryRow(ctx, `
        INSERT INTO occurrences(commitment_id,commitment_rev,trigger_key,cause,initiator,
            intended_at,due_at,state,disposition,reason)
        VALUES($1,1,$2,'schedule','fixture',$3,$3,'done',$4,$5) RETURNING id::text`,
		fixtureID, key, at, d.Outcome, d.Reason).Scan(&occurrence)
	if err != nil {
		return fmt.Errorf("insert occurrence: %w", err)
	}
	coverage := map[string]any{
		"status": d.Coverage, "revision": d.Revision, "assessed": d.Assessed, "nextCheck": d.NextCheck,
	}
	var item *string
	switch d.Outcome {
	case "brief":
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(data)
		err = tx.QueryRow(ctx, `
            INSERT INTO items(commitment_id,topic_id,decision_key,material_hash,outcome,kind,
                summary,reason,needs_input,created_at,earliest_at)
            VALUES($1,$2,$3,$4,'brief','morning',$5,$6,false,$7,$7) RETURNING id::text`,
			fixtureID, topic, key, hash[:], d.Summary, d.Reason, at).Scan(&item)
		if err != nil {
			return fmt.Errorf("insert brief: %w", err)
		}
	case "record":
		coverage["summary"] = d.Summary
	}
	_, err = tx.Exec(ctx, `
        INSERT INTO decisions(occurrence_id,item_id,outcome,reason_code,coverage,policy_rev,at_time)
        VALUES($1,$2,$3,$4,$5,1,$6)`,
		occurrence, item, d.Outcome, d.Reason, coverage, at)
	return err
}
