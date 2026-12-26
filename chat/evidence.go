package chat

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/connector"
)

type evidenceRef struct{ service, account, key, rev string }

func (item *wakeItem) cite(a connector.Account, r connector.Resource, label string) {
	if r.Version == "" {
		return
	}
	line := label + " [" + r.ID + "] " + r.State
	if len(item.Related)+len(line) > 2400 {
		return
	}
	if item.Related != "" {
		item.Related += "\n"
	}
	item.Related += line
	item.refs = append(item.refs, evidenceRef{a.ID, a.User, r.ID, r.Version})
}

func (item wakeItem) reference(key string) *evidenceRef {
	for _, ref := range item.refs {
		if key == ref.key || key == "" && len(item.refs) == 1 {
			return &ref
		}
	}
	return nil
}

type appointment struct {
	start, end            time.Time
	title, area           string
	busy, allDay, invited bool
}

func parseAppointment(state string, loc *time.Location) (appointment, bool) {
	times, title, ok := strings.Cut(state, " · ")
	fields := strings.Fields(times)
	if !ok || len(fields) != 4 || fields[1] != "–" || (fields[3] != "busy" && fields[3] != "free") {
		return appointment{}, false
	}
	parse := func(raw string) (time.Time, error) {
		if len(raw) == 10 {
			return time.ParseInLocation(time.DateOnly, raw, loc)
		}
		return time.Parse(time.RFC3339, raw)
	}
	from, e := parse(fields[0])
	to, f := parse(fields[2])
	return appointment{start: from, end: to, title: title, busy: fields[3] == "busy", allDay: len(fields[0]) == 10}, e == nil && f == nil && from.Before(to)
}
func (a appointment) overlaps(b appointment) bool {
	return a.busy && b.busy && a.start.Before(b.end) && b.start.Before(a.end)
}

var deliveryNotice = regexp.MustCompile(`(?i)\b(package|parcel|shipment|delivery|delivered|paket|zugestellt|lieferung)\b`)

// A matching name or a specific date makes this a candidate, not proof.
func relatedMail(mail, state string, zone *time.Location) bool {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	}
	title := state
	if a, ok := parseAppointment(state, zone); ok {
		title = a.title
		if strings.Contains(mail, a.start.In(zone).Format(time.DateOnly)) {
			return true
		}
	}
	seen := map[string]bool{}
	for _, w := range words(mail) {
		seen[w] = true
	}
	for _, w := range words(title) {
		switch w {
		case "your", "with", "from", "this", "that", "confirmation", "confirmed", "booked", "meeting", "reservation", "booking", "calendar", "appointment", "event", "today", "tomorrow", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
			continue
		}
		if len(w) >= 4 && seen[w] {
			return true
		}
	}
	return false
}

func workspaceEvidence(ctx context.Context, tx pgx.Tx, first string, items []wakeItem, zone *time.Location) error {
	var google, home connector.Account
	google.ID = "google"
	err := tx.QueryRow(ctx, `SELECT a.account,a.resources FROM connector_accounts a JOIN connector_events e ON a.id=e.connector AND a.account=e.account
 WHERE e.id=$1 AND a.seen_at>now()-interval '60 seconds'`, first).Scan(&google.User, &google.Resources)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Only aggregate occupancy, never individual locations or identities.
	home.ID = "homeassistant"
	err = tx.QueryRow(ctx, `SELECT account,jsonb_build_array(r) FROM connector_accounts CROSS JOIN LATERAL jsonb_array_elements(resources) r
 WHERE id='homeassistant' AND seen_at>now()-interval '60 seconds' AND r->>'id'='zone.home' AND r->>'state'='0'
 AND NOT EXISTS(SELECT FROM notification_preferences p WHERE p.connector='homeassistant' AND p.account=connector_accounts.account AND p.subject='zone.home' AND p.choice='mute') LIMIT 1`).Scan(&home.User, &home.Resources)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	current := map[string]connector.Resource{}
	for _, r := range google.Resources {
		current[r.ID] = r
	}
	for i := range items {
		it := &items[i]
		origin, ok := current[it.Resource]
		if !ok || origin.Version != it.version {
			continue
		}
		mail := strings.HasPrefix(origin.ID, "mail:")
		if mail && deliveryNotice.MatchString(origin.State) && len(home.Resources) == 1 {
			it.cite(home, home.Resources[0], "Home Assistant tracked people at home")
			continue
		}
		event, parsed := parseAppointment(origin.State, zone)
		if !mail && (!strings.HasPrefix(origin.ID, "calendar:") || !parsed) {
			continue
		}
		for _, r := range google.Resources {
			// Never join two unrelated reservations on venue words when
			// at least one source supplies a stable booking identifier.
			keyed := origin.Booking != nil || r.Booking != nil
			same := keyed && origin.Booking != nil && r.Booking != nil && origin.Booking.Reference == r.Booking.Reference &&
				!origin.Booking.Excluded && !r.Booking.Excluded && !origin.Booking.Withdrawn && !r.Booking.Withdrawn
			if !mail && strings.HasPrefix(r.ID, "mail:") && (same || !keyed && relatedMail(r.State, origin.State, zone)) {
				it.cite(google, r, "Mail")
				continue
			}
			if !strings.HasPrefix(r.ID, "calendar:") || r.ID == it.Resource {
				continue
			}
			if mail && !same && (keyed || !relatedMail(origin.State, r.State, zone)) {
				continue
			}
			if !mail {
				other, valid := parseAppointment(r.State, zone)
				if !valid || !event.overlaps(other) {
					continue
				}
			}
			it.cite(google, r, "Calendar")
		}
	}
	return nil
}

// The classifier can select only an observation included in its own input.
// Revalidate the account and revision under the clock lock before delivery.
func bindEvidence(ctx context.Context, tx pgx.Tx, id string, ref *evidenceRef) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE connector_events SET evidence_service=$2,evidence_account=$3,evidence_key=$4,evidence_rev=$5
 WHERE id=$1 AND EXISTS(SELECT FROM connector_accounts a WHERE a.id=$2 AND a.account=$3 AND a.seen_at>now()-interval '60 seconds'
 AND a.resources @> jsonb_build_array(jsonb_build_object('id',$4::text,'version',$5::text)))`, id, ref.service, ref.account, ref.key, ref.rev)
	return tag.RowsAffected() == 1, err
}
