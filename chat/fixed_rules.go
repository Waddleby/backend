package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

// guardedEvent is one the owner asked about in some way: a priority contact, a
// rule, a watch, a commitment or feedback. No fixed rule and no scorer settles it.
const guardedEvent = `(EXISTS(SELECT FROM adaptations h WHERE h.kind='priority' AND h.positive AND (h.connector='' OR h.connector=e.connector AND h.principal=e.account) AND h.subject=lower(e.mail_sender)) OR e.priority OR e.watch_id IS NOT NULL OR e.resource_id='' OR e.conflicting_evidence OR p.choice<>'' OR ` + matchingRule + `<>'' OR ` + linkedEvent + ` OR ` + recentMiss + ` OR ` + watchedEntity + ` OR EXISTS(SELECT FROM chat_commitments c WHERE ` + matchingCommitment + `))`

// Nobody home makes a lamp worth a look. Presence must be current.
const nobodyHome = `EXISTS(SELECT FROM jsonb_array_elements(a.resources) r WHERE r->>'id'='zone.home' AND r->>'state'='0')`

// settleKnown drops an update that needs no model, because a fact shows that it
// is nothing new for the owner. It runs on arrival, so that such an update never
// starts a check for the others that wait.
func settleKnown(ctx context.Context, tx pgx.Tx, a connector.Account, item connector.Observation) (bool, error) {
	overheard := item.Origin.Audience == connector.AudienceOthers
	lamp := item.Sample != nil && strings.HasPrefix(item.Sample.Kind, "light-")
	var why string
	switch {
	case overheard:
		// Slack would not notify the owner about a conversation between others.
	case item.Settled:
		why = "You merged or closed this yourself."
	case lamp:
		why = "A lamp changed, and your home was not known to be empty."
	default:
		return false, nil
	}
	var id string
	var owner connector.AccountContext
	var guarded, away bool
	err := tx.QueryRow(ctx, `SELECT e.id::text,a.owner_context,`+guardedEvent+`,`+nobodyHome+`
 FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account JOIN wake_preferences p ON p.id=e.id
 WHERE e.connector=$1 AND e.account=$2 AND e.remote_id=$3 AND e.state='queued' AND e.triage='pending'`, a.ID, a.User, item.ID).Scan(&id, &owner, &guarded, &away)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || guarded || lamp && away {
		return false, err
	}
	if people, projects := owner.Matches(item.Resource, item.Text); overheard && len(people)+len(projects) > 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE connector_events SET triage='local',state='silent',reason='triage_noise',explanation=$2,body='',finished_at=now(),counted=false,
 topic_id=(SELECT id FROM topics WHERE is_chat) WHERE id=$1`, id, why); err != nil {
		return false, err
	}
	return true, recordNotice(ctx, tx, id, "event", "silent", "triage_noise", nil)
}
