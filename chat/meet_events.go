package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// An event can only accelerate the exact occurrence that Calendar already
// authorized. No event text, participant names or meeting titles cross into
// the subscription manager.
type meetCandidate struct {
	check *assistantCheck
	title string
}

func (s *Store) meetCandidates(ctx context.Context, tx pgx.Tx, a turn.ToolAccount, now time.Time) ([]meetCandidate, error) {
	if s.schedule.scheduleLimit == 0 || a.Service != "calendar" || a.Revision == "" || !a.Poll || !strings.HasSuffix(a.Notes, ".meet") || a.NotesRev == "" {
		return nil, nil
	}
	principal := "mcp:" + a.Principal
	var resources []connector.Resource
	var area string
	var muted []string
	err := tx.QueryRow(ctx, `SELECT c.resources,mcp_area(p.route,p.principal),
 ARRAY(SELECT subject FROM notification_preferences WHERE connector=p.connector AND account=p.principal AND choice='mute')
 FROM mcp_polls p JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
 WHERE p.route=$1 AND p.revision=$2 AND p.principal=$3 AND p.last_success IS NOT NULL
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)`, a.ID, a.Revision, principal).Scan(&resources, &area, &muted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	blocked := map[string]bool{}
	for _, id := range muted {
		blocked[id] = true
	}
	var result []meetCandidate
	for _, r := range resources {
		if blocked[r.ID] || r.Excluded || r.Meeting == nil || r.Meeting.Join == "" || !r.Meeting.Valid() {
			continue
		}
		event, ok := parseAppointment(r.State, s.schedule.zone)
		if !ok || !event.busy || event.allDay || event.start.After(now.Add(6*time.Hour)) || event.end.Before(now.Add(-4*time.Hour)) {
			continue
		}
		a.Area = area
		check := calendarCheck(a, principal, r, event)
		result = append(result, meetCandidate{check, event.title})
	}
	// The completed poll drops past events. Pending one-shot checks retain the
	// original access revisions and are the source of truth after that point.
	rows, err := tx.Query(ctx, `SELECT assistant_check FROM chat_schedules WHERE assistant_check->>'calendar'=$1
 AND assistant_check->'meet'->>'account'=$2 AND NOT cancelled AND due_at IS NOT NULL
 AND anchor>=$3 ORDER BY anchor DESC LIMIT 100`, a.ID, a.Notes, now.Add(-4*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var check assistantCheck
		if err := rows.Scan(&check); err != nil {
			return nil, err
		}
		if check.Meet != nil && check.Routes[a.ID] == a.Revision && check.Routes[a.Notes] == a.NotesRev {
			result = append(result, meetCandidate{&check, ""})
		}
	}
	return result, rows.Err()
}

func (s *Store) MeetSpaces(ctx context.Context, a turn.ToolAccount) ([]string, error) {
	var codes []string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		candidates, err := s.meetCandidates(ctx, tx, a, s.schedule.now())
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, v := range candidates {
			code := v.check.Meet.Code
			if !seen[code] {
				codes = append(codes, code)
				seen[code] = true
			}
		}
		return nil
	})
	return codes, err
}

func (s *Store) MeetReady(ctx context.Context, a turn.ToolAccount, code string, start, end time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		now := s.schedule.now()
		if !end.After(start) || end.After(now.Add(time.Minute)) || end.Before(now.Add(-4*time.Hour)) {
			return false, nil
		}
		candidates, err := s.meetCandidates(ctx, tx, a, now)
		if err != nil {
			return false, err
		}
		var match *meetCandidate
		for _, item := range candidates {
			m := item.check.Meet
			if m.Code != code || m.At.Before(start) || !m.At.Before(end) {
				continue
			}
			if match != nil && match.check.Slot != item.check.Slot {
				return false, nil
			}
			match = &item
		}
		if match == nil {
			return false, nil
		}
		// Never revive a cancelled, running or already settled check. The unique
		// slot and clock lock are shared with queueRecaps, including during replay.
		var pending bool
		err = tx.QueryRow(ctx, `SELECT NOT cancelled AND due_at IS NOT NULL AND due_at>$2 FROM chat_schedules WHERE assistant_check->>'slot'=$1 FOR UPDATE`, match.check.Slot, now).Scan(&pending)
		if errors.Is(err, pgx.ErrNoRows) {
			if match.title == "" {
				return false, nil
			}
			return true, queueCheck(ctx, tx, s.schedule, now, "Review meeting notes · "+match.title, match.check)
		}
		if err != nil || !pending {
			return false, err
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_schedules SET due_at=$2,rev=rev+1 WHERE assistant_check->>'slot'=$1 AND due_at>$2 AND NOT cancelled`, match.check.Slot, now)
		return tag.RowsAffected() > 0, err
	})
}
