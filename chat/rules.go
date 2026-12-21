package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type DeliveryRule struct {
	ID        string `json:"id"`
	Connector string `json:"connector"`
	Scope     string `json:"scope"`
	Delivery  string `json:"delivery"`
	Rev       int64  `json:"rev"`
}

const visibleRules = `(SELECT coalesce(jsonb_agg(jsonb_build_object('id',r.id,'connector',connector,'scope',scope,'delivery',delivery,'rev',rev) ORDER BY connector,scope),'[]') FROM delivery_rules r JOIN connector_accounts a ON a.id=r.connector AND a.account=r.account)`

// Device feedback is more specific than an account-wide preference.
// Local watches are explicit owner instructions and keep their own rules.
const matchingRule = `coalesce((SELECT delivery FROM delivery_rules dr WHERE dr.connector=e.connector AND dr.account=e.account AND e.watch_id IS NULL
 AND (dr.scope='all' OR dr.scope='updates' AND e.resource_id LIKE 'update.%' OR dr.scope='repairs' AND e.resource_id LIKE 'repair.%')
 ORDER BY (dr.scope='all') LIMIT 1),'')`

func (j *Job) setRule(ctx context.Context, tx pgx.Tx, p agenttools.Proposal) error {
	if !j.interactive || !j.main || j.task != "" || j.scheduled || j.event {
		return ErrWorkInvalid
	}
	for _, c := range j.connectors {
		if c.ID != p.Integration {
			continue
		}
		var active bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM connector_accounts WHERE id=$1 AND account=$2)", c.ID, c.User).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrWorkChanged
		}
		if p.Status == "default" {
			_, err := tx.Exec(ctx, "DELETE FROM delivery_rules WHERE connector=$1 AND account=$2 AND scope=$3", c.ID, c.User, p.Destination)
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO delivery_rules(connector,account,scope,delivery) VALUES($1,$2,$3,$4) ON CONFLICT(connector,account,scope) DO UPDATE SET delivery=excluded.delivery,rev=delivery_rules.rev+1`, c.ID, c.User, p.Destination, p.Status)
		return err
	}
	return ErrWorkInvalid
}

func (c WorkChange) editRule(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	query := `UPDATE delivery_rules r SET rev=rev+1,delivery=$3 WHERE r.id=$1 AND r.rev=$2 AND EXISTS(SELECT FROM connector_accounts a WHERE a.id=r.connector AND a.account=r.account)`
	switch c.Status {
	case "default":
		query = `DELETE FROM delivery_rules r WHERE r.id=$1 AND r.rev=$2 AND $3::text='default' AND EXISTS(SELECT FROM connector_accounts a WHERE a.id=r.connector AND a.account=r.account)`
	case "brief", "important", "sunday", "important_sunday":
	default:
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, query, c.Target, c.Rev, c.Status)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	return err
}

func (p SchedulePolicy) sunday(now time.Time) time.Time {
	next := p.nextMorning(now)
	return next.AddDate(0, 0, (7-int(next.Weekday()))%7)
}
