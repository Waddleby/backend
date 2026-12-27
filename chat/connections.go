package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

type Connection struct {
	Area       string            `json:"area,omitempty"`
	Reads      string            `json:"reads,omitempty"`
	Actions    map[string]string `json:"actions,omitempty"`
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Address    string            `json:"address,omitempty"`
	Status     string            `json:"status"`
	Since      *time.Time        `json:"since,omitempty"`
	Recovered  *time.Time        `json:"recoveredAt,omitempty"`
	LastRead   *time.Time        `json:"readAt,omitempty"`
	Seen       *time.Time        `json:"seenAt,omitempty"`
	Gaps       int               `json:"gaps"`
	Operations []string          `json:"operations"`
}

const visibleConnections = `(SELECT jsonb_agg(jsonb_build_object('id',h.source,'area',coalesce(a.owner_context->>'area',''),
 'address',CASE WHEN a.address<>'' THEN a.address WHEN a.account ~ '^[^@[:space:]]+@[^@[:space:]]+$' THEN a.account ELSE '' END,'name',CASE h.source WHEN 'google' THEN 'Google Workspace'
 WHEN 'github' THEN 'GitHub' WHEN 'homeassistant' THEN 'Home Assistant' ELSE coalesce(nullif(a.display_label,''),initcap(h.source)) END,'status',h.status,
 'since',date_trunc('second',h.since),'recoveredAt',date_trunc('second',h.recovered_at),
 'readAt',date_trunc('second',a.read_at),'seenAt',date_trunc('second',a.seen_at),'gaps',coalesce(a.gaps,0),
 'operations',coalesce(a.operations,'{}'::text[])) ORDER BY h.source)
 FROM (
   SELECT source,status,since,recovered_at FROM connection_health
   UNION ALL
   SELECT x.id, CASE WHEN x.account LIKE 'mcp:%' THEN
       CASE WHEN poll.failed THEN 'read_failed' WHEN poll.late THEN 'delayed'
            WHEN poll.partial THEN 'partial' ELSE 'online' END
       WHEN x.last_gap='read_failed' AND x.gap_at>x.read_at THEN 'read_failed'
       WHEN x.read_at<now()-CASE WHEN x.account LIKE 't3code:%' THEN interval '12 minutes' ELSE interval '5 minutes' END THEN 'delayed'
       WHEN s.status='partial' THEN 'partial' ELSE 'online' END, NULL,NULL
   FROM connector_accounts x LEFT JOIN connector_sync s ON s.connector=x.id AND s.account=x.account
   LEFT JOIN LATERAL (SELECT count(*)>0 AS active,bool_or(p.failures>0) AS failed,
    bool_or(p.next_check<now()-interval '2 minutes') AS late,bool_or(p.reason='catch_up') AS partial
    FROM mcp_polls p WHERE p.connector=x.id AND p.principal=x.account) poll ON true
   WHERE x.display_label<>'' AND CASE WHEN x.account LIKE 'mcp:%' THEN poll.active
    WHEN x.account LIKE 't3code:%' THEN x.seen_at>now()-interval '30 minutes' ELSE x.seen_at>now()-interval '60 seconds' END
 ) h LEFT JOIN connector_accounts a ON a.id=h.source)`

// Only worker startup can change this list. A previously connected account
// may remain on disk for recovery without being an enabled connection.
func (s *Store) ConfigureConnections(ctx context.Context, configured map[string]bool) error {
	enabled := []string{}
	for id, on := range configured {
		if id == "demo" || connector.Capability(id).Name == "" {
			return errors.New("unknown configured connector")
		}
		if on {
			enabled = append(enabled, id)
		}
	}
	slices.Sort(enabled)
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `DELETE FROM brief_items b USING connection_health h WHERE b.kind='connection'
 AND b.source_id=h.incident AND NOT(h.source=ANY($1::text[]))`, enabled); err != nil {
			return false, err
		}
		removed, err := tx.Exec(ctx, `DELETE FROM connection_health WHERE NOT(source=ANY($1::text[]))`, enabled)
		if err != nil {
			return false, err
		}
		added, err := tx.Exec(ctx, `INSERT INTO connection_health(source) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING`, enabled)
		return added.RowsAffected()+removed.RowsAffected() > 0, err
	})
}

type connectionCheck struct {
	source, previous, status, incident string
	since, reported                    *time.Time
}

// Reading the provider and keeping a local process alive are independent.
// A sustained incident has one identity, even through restarts and changes
// of symptom. Wait through two ordinary polls before interrupting the owner.
func (s *Store) checkConnections(ctx context.Context, now time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, `SELECT h.source,h.status,coalesce(h.incident::text,''),h.since,h.reported_at,
 CASE WHEN (a.id IS NULL OR a.seen_at<h.enabled_at) AND h.enabled_at>$1::timestamptz-interval '90 seconds' THEN 'starting'
 WHEN a.id IS NULL OR a.seen_at<$1-interval '90 seconds' THEN 'offline'
 WHEN a.last_gap='read_failed' AND (a.read_at IS NULL OR a.gap_at>a.read_at) THEN 'read_failed'
 WHEN a.read_at IS NULL OR a.read_at<$1-interval '5 minutes' THEN 'delayed'
 WHEN c.status='partial' THEN 'partial' ELSE 'online' END
 FROM connection_health h LEFT JOIN connector_accounts a ON a.id=h.source
 LEFT JOIN connector_sync c ON c.connector=a.id AND c.account=a.account ORDER BY h.source`, now)
		if err != nil {
			return false, err
		}
		checks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (connectionCheck, error) {
			var c connectionCheck
			err := row.Scan(&c.source, &c.previous, &c.incident, &c.since, &c.reported, &c.status)
			return c, err
		})
		if err != nil {
			return false, err
		}
		changed := false
		for _, c := range checks {
			if c.status != c.previous {
				changed = true
				if c.status == "online" || c.status == "starting" {
					if c.incident != "" {
						if _, err = tx.Exec(ctx, "DELETE FROM brief_items WHERE kind='connection' AND source_id=$1", c.incident); err != nil {
							return false, err
						}
					}
					_, err = tx.Exec(ctx, `UPDATE connection_health SET status=$2,
 recovered_at=CASE WHEN incident IS NOT NULL THEN $3 ELSE recovered_at END,
 since=NULL,incident=NULL,reported_at=NULL WHERE source=$1`, c.source, c.status, now)
				} else {
					_, err = tx.Exec(ctx, `UPDATE connection_health SET status=$2,incident=coalesce(incident,gen_random_uuid()),
 since=coalesce(since,$3) WHERE source=$1`, c.source, c.status, now)
				}
				if err != nil {
					return false, err
				}
			}
			if c.since == nil || c.reported != nil || now.Before(c.since.Add(4*time.Minute)) || c.status == "online" || c.status == "starting" {
				continue
			}
			var paused bool
			var topic string
			if err := tx.QueryRow(ctx, "SELECT paused,(SELECT id FROM topics WHERE is_chat) FROM chat_automation").Scan(&paused, &topic); err != nil {
				return false, err
			}
			if paused {
				continue
			}
			if err := s.reportConnection(ctx, tx, c, topic, now); err != nil {
				return false, err
			}
			changed = true
		}
		return changed, nil
	})
}

func (s *Store) reportConnection(ctx context.Context, tx pgx.Tx, c connectionCheck, topic string, now time.Time) error {
	body := "I’m missing updates from " + connector.Capability(c.source).Name + ". "
	switch c.status {
	case "read_failed":
		body += "The last read failed. Check the account access and permissions on your server."
	case "offline":
		body += "The connector hasn’t checked in. Check the container and its connection settings."
	case "partial":
		body += "The provider returned only part of the feed. Some changes may be missing."
	default:
		body += "The connector is online but its data is out of date. Check the last successful read in Connections."
	}
	// A connection that keeps dropping starts a new incident each time.
	// Interrupt once a day and leave the repeats for the brief.
	var repeated bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM connection_notices WHERE source=$1 AND message_id IS NOT NULL AND created_at>$2::timestamptz-interval '24 hours')", c.source, now).Scan(&repeated)
	if err != nil {
		return err
	}
	var message *string
	if s.schedule.quiet(now) || repeated {
		release := s.schedule.nextMorning(now)
		if err = holdForBrief(ctx, tx, c.incident, "connection", topic, body, &release); err != nil {
			return err
		}
	} else {
		id := newID()
		message = &id
		if _, err = appendMessage(ctx, tx, topic, id, body, nil, nil); err != nil {
			return err
		}
		if err = queueAlert(ctx, tx, id, "update"); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, "INSERT INTO connection_notices(incident,source,message_id,created_at) VALUES($1,$2,$3,$4)", c.incident, c.source, message, now); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE connection_health SET reported_at=$2 WHERE source=$1", c.source, now)
	return err
}
