package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// How long an update waits for others before one shared check. Alarms and
// other critical events never get here.
const (
	// Someone wrote to the owner. Several short messages in a row become one
	// check, this long after the last one.
	directWait = 20 * time.Second
	// A conversation that never pauses is checked anyway.
	directLimit = time.Minute
	// Nobody waits for the owner: newsletters, builds, edits, sensors.
	routineWait = 15 * time.Minute
	// What happened to the owner's own pull request without a comment. Mostly
	// they merged it themselves. An approval looks the same, so it still counts.
	ownWait = time.Hour
	// Doors, windows and locks, which may matter soon.
	entryWait = 3 * time.Minute
	// A brief is a deadline. What misses it can wait for the next day.
	briefLead = 5 * time.Minute
	// A changed appointment that starts within this time is urgent enough.
	soonStart = 24 * time.Hour
)

// expectedEvent is one that the owner waits for, whoever sent it.
const expectedEvent = `(EXISTS(SELECT FROM adaptations h WHERE h.kind='priority' AND h.positive AND (h.connector='' OR h.connector=e.connector AND h.principal=e.account) AND h.subject=lower(e.mail_sender))
 OR EXISTS(SELECT FROM chat_commitments c WHERE ` + matchingCommitment + `))`

// canWait tells whether a polled change can wait for others. What a service
// does not say counts as urgent.
func (c *pollClaim) canWait(r connector.Resource, now time.Time, zone *time.Location) bool {
	switch c.source.Service {
	case "gmail", "github":
		return c.cursor.Later[r.ID]
	case "calendar":
		v, ok := parseAppointment(r.State, zone)
		return ok && v.start.Sub(now) > soonStart
	case "weather":
		return strings.HasPrefix(r.ID, "weather:forecast:") // Not a storm warning.
	case "linear", "drive", "tasks", "homeassistant", "holidays", "feeds":
		return true
	}
	return false
}

// keepWaiting keeps the records whose update still waits for its check. Reading
// another service of the account, or a list of recent changes, says nothing
// about them. Only a complete list without the record means that it is gone.
func (c *pollClaim) keepWaiting(ctx context.Context, tx pgx.Tx, rows, prior []connector.Resource) ([]connector.Resource, error) {
	var waiting []string
	if err := tx.QueryRow(ctx, "SELECT ARRAY(SELECT DISTINCT resource_id FROM connector_events WHERE connector=$1 AND account=$2 AND state IN ('queued','running'))", c.id, c.principal).Scan(&waiting); err != nil {
		return nil, err
	}
	service := c.source.Service
	complete := map[string]string{"gmail": "mail:", "calendar": "calendar:", "tasks": "task:", "linear": "issue:"}[service]
	if complete == "" {
		complete = service + ":"
	}
	if service == "github" || service == "drive" {
		complete = "" // Only what changed recently.
	}
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		seen[r.ID] = true
	}
	for _, r := range prior {
		if !seen[r.ID] && slices.Contains(waiting, r.ID) && (complete == "" || !strings.HasPrefix(r.ID, complete)) {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// hookCanWait does the same as canWait for an event that a service sent by itself.
func hookCanWait(service, kind string, o connector.Origin) bool {
	switch service {
	case "slack":
		// A reaction to the owner's message is addressed to them, but says nothing new.
		return o.Audience == connector.AudienceThread || o.Audience == connector.AudienceOthers || strings.HasPrefix(kind, "reaction_")
	case "notion":
		return !strings.HasPrefix(kind, "comment.")
	}
	return false
}

// A GitHub notification for one of these reasons follows a thread or a build.
// Any other one, such as a mention or a review request, names the owner.
func githubCanWait(reason string) bool {
	switch reason {
	case "author", "ci_activity", "comment", "manual", "state_change", "subscribed", "your_activity":
		return true
	}
	return false
}

// dueGroup says which waiting updates to check now: all of them, or only those
// of the accounts where someone wrote to the owner.
type dueGroup struct {
	all                  bool
	connectors, accounts []string
}

func (s *Store) dueGroup(ctx context.Context, now time.Time, limit int) (g dueGroup, due bool, err error) {
	var paused, stuck, full bool
	var checkBy, oldest *time.Time
	err = s.db.QueryRow(ctx, `WITH waiting AS (SELECT e.connector,e.account,e.resource_id,e.check_by,e.received_at`+pendingTriage+`),
 direct AS (SELECT DISTINCT connector,account FROM waiting WHERE check_by IS NULL GROUP BY connector,account,resource_id HAVING max(received_at)<=$1 OR min(received_at)<=$2)
 SELECT (SELECT paused FROM chat_automation),
 EXISTS(SELECT FROM connector_events WHERE state='queued' AND triage='checking' AND triage_at<now()-interval '30 seconds'),
 (SELECT count(*)>=$3 FROM waiting),(SELECT min(check_by) FROM waiting),(SELECT min(received_at) FROM waiting WHERE check_by IS NOT NULL),
 ARRAY(SELECT connector FROM direct ORDER BY connector,account),ARRAY(SELECT account FROM direct ORDER BY connector,account)`,
		now.Add(-directWait), now.Add(-directLimit), limit).Scan(&paused, &stuck, &full, &checkBy, &oldest, &g.connectors, &g.accounts)
	if err != nil || paused {
		return g, false, err
	}
	g.all = full
	if oldest != nil && !g.all {
		g.all = !checkBy.After(now)
		if !g.all && now.Sub(*oldest) >= directWait {
			if g.all, err = s.briefSoon(ctx, now); err != nil {
				return g, false, err
			}
		}
	}
	return g, stuck || g.all || len(g.connectors) > 0, nil
}

// briefSoon tells whether a time at which updates are handed over is close.
func (s *Store) briefSoon(ctx context.Context, now time.Time) (bool, error) {
	end := now.Add(briefLead)
	if !s.schedule.nextMorning(now).After(end) {
		return true, nil
	}
	var cfg Attention
	var planned bool
	if err := s.db.QueryRow(ctx, "SELECT "+attentionJSON+",EXISTS(SELECT FROM brief_plans WHERE next_at>$1 AND next_at<=$2)", now, end).Scan(&cfg, &planned); err != nil || planned {
		return planned, err
	}
	for _, area := range cfg.Areas {
		if cfg.HoursSet && area.Mode == "work_briefs" {
			return !workBatch(now.In(s.schedule.zone), cfg).After(end), nil
		}
	}
	return false, nil
}

// patience is how long an event may wait for others. Zero means that it is
// addressed to the owner.
func patience(source string, item connector.Observation) time.Duration {
	switch {
	case item.Own:
		return ownWait
	case item.Later || agenttools.Provider(source) == "homeassistant":
		return routineWait
	}
	return 0
}
