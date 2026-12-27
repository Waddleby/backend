package chat

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/connector"
)

func (s *Store) ConfigureBookings(mode string) error {
	if mode != "off" && mode != "shadow" && mode != "active" {
		return errors.New("invalid booking mode")
	}
	s.bookings = mode
	return nil
}

type finding struct {
	reference          string
	generation         int64
	members            []connector.Evidence
	state, mode, draft string
}

type match struct {
	booking
	members              []connector.Evidence
	confirmed, calendars int
	withdrawn, excluded  bool
}

func (m match) state() string {
	switch {
	case m.withdrawn:
		return "withdrawn"
	case m.calendars > 1 || m.confirmed > 1:
		return "ambiguous"
	case m.excluded || m.Calendar == "" || m.Confirmed == "":
		return "unverified"
	case m.conflict():
		return "conflict"
	default:
		return "matched"
	}
}

// Membership comes from a complete reconciled inventory, never a sampled
// inbox or a word-overlap guess. The date is evidence, not part of the key.
func bookingMatches(a connector.Account) map[string]*match {
	group := map[string]*match{}
	for _, r := range a.Resources {
		b := r.Booking
		if b == nil {
			continue
		}
		m := group[b.Reference]
		if m == nil {
			m = &match{Title: "Booking " + b.Reference}
			group[b.Reference] = m
		}
		m.members = append(m.members, connector.Evidence{Source: a.ID, Account: a.User, Resource: r.ID, Version: r.Version})
		m.excluded = m.excluded || b.Excluded
		if strings.HasPrefix(r.ID, "mail:") {
			m.confirmed++
			m.Confirmed, m.Recipient = b.Day, b.Sender
			m.withdrawn = m.withdrawn || b.Withdrawn
		} else {
			m.calendars++
			m.Calendar = b.Day
		}
	}
	for _, m := range group {
		slices.SortFunc(m.members, func(x, y connector.Evidence) int { return cmp.Compare(x.Resource, y.Resource) })
	}
	return group
}

// Only a change of membership or revision starts a new generation. A late
// result or a retry can never resurrect a draft from the previous generation.
func (s *Store) reconcileBookings(ctx context.Context, tx pgx.Tx, a connector.Account, baseline bool) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT reference,generation,members,state,mode,coalesce(draft_id::text,'') FROM booking_findings
	WHERE account=$1 AND (members<>'[]' OR draft_id IS NOT NULL)`, a.User)
	if err != nil {
		return false, err
	}
	existing, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (finding, error) {
		var old finding
		err := r.Scan(&old.reference, &old.generation, &old.members, &old.state, &old.mode, &old.draft)
		return old, err
	})
	if err != nil {
		return false, err
	}
	old := make(map[string]finding, len(existing))
	group := bookingMatches(a)
	for _, item := range existing {
		old[item.reference] = item
		if group[item.reference] == nil {
			group[item.reference] = &match{members: []connector.Evidence{}}
		}
	}
	if len(group) == 0 {
		return false, nil
	}
	var paused bool
	var topic string
	if err = tx.QueryRow(ctx, `SELECT paused,(SELECT id::text FROM topics WHERE is_chat) FROM chat_automation`).Scan(&paused, &topic); err != nil {
		return false, err
	}
	mode := s.bookings
	if mode == "" || !s.schedule.connectorChecks || paused {
		mode = "off"
	}
	changed := false
	for _, key := range slices.Sorted(maps.Keys(group)) {
		m, prior := group[key], old[key]
		if mode == "off" && prior.generation == 0 {
			continue
		}
		state := m.state()
		if prior.mode == mode && prior.state == state && slices.Equal(prior.members, m.members) {
			continue
		}
		generation := prior.generation + 1
		if prior.draft != "" {
			if err := withdrawQuestion(ctx, tx, prior.draft); err != nil {
				return false, err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO booking_findings(account,reference,generation,members,state,mode) VALUES($1,$2,$3,$4,$5,$6)
			ON CONFLICT(account,reference) DO UPDATE SET generation=booking_findings.generation+1,members=excluded.members,state=excluded.state,
			mode=excluded.mode,updated_at=now(),draft_id=NULL`, a.User, key, generation, m.members, state, mode)
		if err != nil {
			return false, err
		}
		changed = true
		if mode != "active" || baseline || state != "conflict" {
			continue
		}
		if err = s.presentFinding(ctx, tx, a.User, topic, key, m); err != nil {
			return false, err
		}
	}
	if changed {
		if err := consumeBookingEvents(ctx, tx); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// Suppress only the concrete revisions already handled by the comparator.
// Priority events with an unrelated predicate are still routed normally.
const coveredByBooking = `e.connector='google' AND NOT e.critical AND EXISTS(SELECT FROM booking_findings f
 WHERE f.account=e.account AND f.mode='active' AND f.state IN ('conflict','matched','withdrawn') AND f.members @>
 jsonb_build_array(jsonb_build_object('resource',e.resource_id,'version',e.resource_version)))`

func consumeBookingEvents(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `UPDATE connector_events e SET state='silent',reason='booking_handled',body='',finished_at=now(),counted=false
	WHERE e.state='queued' AND `+coveredByBooking)
	return err
}

func withdrawQuestion(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `WITH closed AS (
		UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE id=$1 AND state='pending' RETURNING id
	), cleared AS (DELETE FROM brief_items WHERE source_id=$1)
	UPDATE notice_decisions SET outcome='withdrawn',reason='evidence_changed' WHERE source_id=$1 AND released_at IS NULL`, id)
	return err
}

func (s *Store) presentFinding(ctx context.Context, tx pgx.Tx, account, topic, key string, m *match) error {
	var mute, brief bool
	err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(choice='mute'),false),coalesce(bool_or(choice='quiet'),false)
	FROM notification_preferences WHERE connector='google' AND account=$1 AND (subject=$2 OR subject IN(
	SELECT value->>'resource' FROM jsonb_array_elements($3::jsonb)))`, account, "from:"+m.Recipient, m.members).Scan(&mute, &brief)
	if err != nil || mute {
		return err
	}
	id, err := s.schedule.askDate(ctx, tx, topic, "", m.booking, brief)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `WITH found AS (
	UPDATE booking_findings SET draft_id=$1 WHERE account=$2 AND reference=$3 RETURNING account,reference,generation
	) INSERT INTO booking_reviews SELECT $1,account,reference,generation FROM found`, id, account, key)
	return err
}

func (p SchedulePolicy) askDate(ctx context.Context, tx pgx.Tx, topic, mid string, b booking, brief bool) (string, error) {
	now := time.Now()
	state, reason, _ := (decision{Decision: "notify", Summary: b.Title}).outcome(p.quiet(now))
	if brief {
		state, reason = "deferred", "preference"
	}
	if mid == "" {
		mid = newID()
		if _, err := appendMessage(ctx, tx, topic, mid, "The confirmation and your calendar show different dates for "+b.Title+".", nil, nil); err != nil {
			return "", err
		}
	}
	id := newID()
	_, err := tx.Exec(ctx, `INSERT INTO chat_requests(id,topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,$4,0)`, id, topic, mid, b.question())
	if err != nil {
		return "", err
	}
	if err = recordNotice(ctx, tx, id, "booking", state, reason, &mid); err != nil {
		return "", err
	}
	if state == "deferred" {
		var release *time.Time
		if !p.quiet(now) {
			morning := p.nextMorning(now)
			release = &morning
		}
		return id, holdForBrief(ctx, tx, id, "approval", topic, "", release)
	}
	return id, queueAlert(ctx, tx, mid, "update")
}

func recordNotice(ctx context.Context, tx pgx.Tx, id, kind, outcome, reason string, message *string) error {
	_, err := tx.Exec(ctx, `INSERT INTO notice_decisions(source_id,kind,outcome,reason,message_id,released_at)
	VALUES($1,$2,$3,$4,$5,CASE WHEN $3='delivered' THEN now() END) ON CONFLICT(source_id) DO NOTHING`, id, kind, outcome, reason, message)
	return err
}
