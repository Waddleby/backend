package chat

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

var changeRoute = regexp.MustCompile(`^(?:google_[0-9a-f]{16}\.(?:gmail|calendar|drive)|github_[0-9a-f]{16})$`)

// SourceChanged brings one permitted Google or GitHub check forward. The caller names
// the account and nothing else. Several changes before the check become one.
func (s *Store) SourceChanged(ctx context.Context, route, principal string) error {
	if !changeRoute.MatchString(route) || !strings.HasPrefix(principal, "mcp:") {
		return ErrWorkInvalid
	}
	tag, err := s.db.Exec(ctx, "UPDATE mcp_polls SET webhook_due=true WHERE route=$1 AND principal=$2 AND NOT webhook_due", route, principal)
	switch {
	case err != nil:
		s.Metrics.Count("webhook", "failed")
	case tag.RowsAffected() == 0:
		s.Metrics.Count("webhook", "duplicate")
	default:
		s.Metrics.Count("webhook", "new")
		s.checkSoon()
	}
	return err
}

// checkSoon runs due checks without waiting for the next tick.
func (s *Store) checkSoon() {
	select {
	case s.pollNow <- struct{}{}:
	default:
	}
}

// A signed change can bring an already-authorized check forward. It cannot
// supply query parameters, bypass rate limits or invent a notification.
func (s *Store) Webhook(ctx context.Context, a connector.Account, delivery, kind, entity string, origin connector.Origin, at time.Time) error {
	if !a.Valid() || delivery == "" || !strings.HasPrefix(a.User, "mcp:") {
		return ErrWorkInvalid
	}
	service := agenttools.Provider(a.ID)
	if service != "github" && service != "linear" && service != "notion" && service != "slack" {
		return ErrWorkInvalid
	}
	var inserted bool
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		now := s.schedule.now()
		digest := pollHash(a.User + "|" + delivery)
		tag, err := tx.Exec(ctx, `INSERT INTO webhook_receipts(route,digest) VALUES($1,$2) ON CONFLICT DO NOTHING`, a.ID, digest)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		inserted = true
		if service == "github" || service == "linear" {
			// No first poll yet? The imminent baseline will cover this account.
			_, err = tx.Exec(ctx, `UPDATE mcp_polls SET webhook_due=true WHERE route=$1 AND principal=$2`, a.ID, a.User)
			return false, err
		}
		if (service == "notion" && !ValidID(entity)) || (service == "slack" && (entity == "" || len(kind) > 3072 || kind == "")) || at.IsZero() {
			return false, ErrWorkInvalid
		}
		if err := tx.QueryRow(ctx, "SELECT mcp_area($1,$2)", a.ID, a.User).Scan(&a.Context.Area); err != nil {
			return false, err
		}
		text := "Notion " + strings.NewReplacer(".", " ", "_", " ").Replace(kind) + " · " + entity
		title := "Notion update"
		if service == "slack" {
			text = "Slack " + entity + " · " + kind
			title = "Slack update"
		}
		item := connector.Observation{ID: digest, Resource: service + ":" + entity, Version: digest, At: at, Text: text, Origin: origin.Clean(), Later: hookCanWait(service, kind, origin)}
		e := connector.Event{ID: digest, Text: title, Items: []connector.Observation{item}}
		if !e.Valid() {
			return false, ErrWorkInvalid
		}
		if _, err := updateInventory(ctx, tx, connector.Call{Account: a, Event: &e}); err != nil {
			return false, err
		}
		return s.recordEvent(ctx, tx, a, e, now)
	})
	if err != nil {
		s.Metrics.Count("webhook", "failed")
	} else if inserted {
		s.Metrics.Count("webhook", "new")
		if service == "github" || service == "linear" {
			s.checkSoon()
		}
	} else {
		s.Metrics.Count("webhook", "duplicate")
	}
	return err
}
