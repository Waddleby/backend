package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

const (
	// Look up a journey once the appointment is this close.
	departureWindow = 5 * time.Hour
	// Say it this long before leaving, after one fresh look at the timetable.
	departureLead = 10 * time.Minute
	maxPlace      = 240
)

// physicalPlace keeps a location only if it can be an address. Room names,
// links and video calls stay with the provider.
func physicalPlace(raw string) string {
	place := strings.Join(strings.FieldsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }), " ")
	low := strings.ToLower(place)
	if place == "" || utf8.RuneCountInString(place) > maxPlace || len(place) > 170 || strings.ContainsAny(place, "<>@") || strings.Contains(low, "://") || strings.Contains(low, "www.") {
		return ""
	}
	for _, online := range []string{"google meet", "microsoft teams", "teams meeting", "zoom", "webex", "skype", "online", "remote", "virtual", "telefon", "phone call"} {
		if strings.Contains(low, online) {
			return ""
		}
	}
	// An address has a town and a number or several parts.
	if !strings.Contains(place, ",") && strings.IndexFunc(place, unicode.IsDigit) < 0 {
		return ""
	}
	return place
}

// arrivesAt reports whether the timetable resolved the same place. It answers
// every query with its best guess, so “Meeting room 4” becomes a café in
// another town. Each part of the resolved name has to occur in the address.
func arrivesAt(resolved, place string) bool {
	parts := strings.Split(resolved, ",")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !agenttools.SharesWord(foldPlace(part), foldPlace(place)) {
			return false
		}
	}
	return true
}

var placeFolds = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "é", "e", "è", "e", "ê", "e", "à", "a", "â", "a", "ç", "c", "ß", "ss", "ae", "a", "oe", "o", "ue", "u")

func foldPlace(s string) string { return placeFolds.Replace(strings.ToLower(s)) }

// storePlaces follows the calendar scan. A moved appointment starts over, one
// that is gone or has no address any more is forgotten.
func (c *pollClaim) storePlaces(ctx context.Context, tx pgx.Tx, now time.Time) error {
	keep := []string{}
	for _, r := range c.cursor.Rows {
		a, ok := parseAppointment(r.State, now.Location())
		place := c.cursor.Places[r.ID]
		if !ok || !a.busy || a.allDay || place == "" || !a.start.After(now) {
			continue
		}
		keep = append(keep, r.ID)
		if _, err := tx.Exec(ctx, `INSERT INTO departures(account,resource,starts_at,ends_at,place,next_check) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(account,resource) DO UPDATE SET starts_at=excluded.starts_at,ends_at=excluded.ends_at,place=excluded.place,leave_at=NULL,misses=0,next_check=excluded.next_check,message_id=NULL,done=false
 WHERE (departures.starts_at,departures.place) IS DISTINCT FROM (excluded.starts_at,excluded.place)`, c.principal, r.ID, a.start, a.end, place, now); err != nil {
			return err
		}
	}
	// Keep a finished one for a few hours. The next journey can start there.
	_, err := tx.Exec(ctx, "DELETE FROM departures WHERE account=$1 AND (starts_at>$3 AND NOT (resource=ANY($2)) OR ends_at<$3::timestamptz-interval '6 hours')", c.principal, keep, now)
	return err
}

type departure struct {
	account, resource, place, from string
	starts                         time.Time
	leave, busyUntil               *time.Time
	misses                         int
	title, busyWith                string
}

// planDepartures looks after one appointment per pass, so a slow timetable
// never holds up other checks.
func (s *Store) planDepartures(ctx context.Context, source turn.ToolAccount) error {
	now := s.schedule.now().In(s.schedule.zone)
	d, err := s.nextDeparture(ctx, now)
	if err != nil || d == nil {
		return err
	}
	args, err := json.Marshal(map[string]string{"origin": cmp.Or(d.from, "home"), "destination": d.place, "arriveBy": d.starts.Format(time.RFC3339)})
	if err != nil {
		return err
	}
	data, err := s.Gateway(ctx, turn.Scope{Scheduled: true, PollRevision: source.Revision}, turn.ToolQuery{Action: "call_mcp_tool", Account: source.ID, Tool: "find_journeys", Arguments: string(args)})
	var result daily.Result
	if err == nil && json.Unmarshal([]byte(data.Text), &result) != nil {
		err = ErrWorkInvalid
	}
	if err != nil {
		if delay, ok := errors.AsType[turn.GatewayDelay](err); ok {
			_, e := s.db.Exec(ctx, "UPDATE departures SET next_check=$3 WHERE account=$1 AND resource=$2", d.account, d.resource, delay.Until)
			return errors.Join(err, e)
		}
		return errors.Join(err, s.missDeparture(ctx, d, now))
	}
	trip := latestTrip(result.Trips, d.place)
	if trip == nil {
		return s.missDeparture(ctx, d, now)
	}
	leave, _ := time.Parse(time.RFC3339, trip.Departure)
	say := leave.Add(-departureLead)
	if say.After(now) {
		// Look again just before saying it. Until then only sometimes.
		next := now.Add(time.Hour)
		if final := say.Add(-time.Minute); next.After(final) {
			next = final
		}
		if !next.After(now) {
			next = say
		}
		_, err = s.db.Exec(ctx, "UPDATE departures SET leave_at=$3,misses=0,next_check=$4 WHERE account=$1 AND resource=$2 AND starts_at=$5", d.account, d.resource, leave, next, d.starts)
		return err
	}
	return s.announceDeparture(ctx, d, *trip, leave, now)
}

func (s *Store) nextDeparture(ctx context.Context, now time.Time) (*departure, error) {
	d := &departure{}
	var state string
	var before, place *string
	// The entry must still be what the owner's calendar shows. An address of
	// an appointment shortly before is where the owner will be.
	err := s.db.QueryRow(ctx, `SELECT d.account,d.resource,d.place,d.starts_at,d.leave_at,d.misses,r.observation->>'state',p.state,p.place,p.ends_at
 FROM departures d JOIN investigation_resources r ON r.account=d.account AND r.resource=d.resource AND r.fresh AND r.enabled AND r.source ~ `+googleAccounts+`
 CROSS JOIN chat_automation x
 LEFT JOIN LATERAL (SELECT q.place,q.ends_at,i.observation->>'state' state FROM departures q JOIN investigation_resources i ON i.account=q.account AND i.resource=q.resource AND i.enabled
   WHERE (q.account,q.resource)<>(d.account,d.resource) AND q.ends_at<=d.starts_at AND q.ends_at>d.starts_at-interval '3 hours' ORDER BY q.ends_at DESC LIMIT 1) p ON true
 WHERE NOT d.done AND d.next_check<=$1 AND d.starts_at>$1 AND d.starts_at<=$2 AND NOT x.paused AND x.initiative<>'Quiet'
 ORDER BY d.next_check LIMIT 1`, now, now.Add(departureWindow)).Scan(&d.account, &d.resource, &d.place, &d.starts, &d.leave, &d.misses, &state, &before, &place, &d.busyUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d.starts = d.starts.In(now.Location())
	if a, ok := parseAppointment(state, now.Location()); ok && a.busy && a.start.Equal(d.starts) {
		d.title = a.title
	} else {
		// The next scan settles it.
		_, err = s.db.Exec(ctx, "UPDATE departures SET next_check=$3 WHERE account=$1 AND resource=$2", d.account, d.resource, now.Add(10*time.Minute))
		return nil, err
	}
	if place != nil && before != nil {
		d.from = *place
		if a, ok := parseAppointment(*before, now.Location()); ok {
			d.busyWith = a.title
		}
	}
	return d, nil
}

// Give up after a few tries. A wrong time to leave is worse than none.
func (s *Store) missDeparture(ctx context.Context, d *departure, now time.Time) error {
	_, err := s.db.Exec(ctx, "UPDATE departures SET misses=misses+1,done=misses>=2,next_check=$3 WHERE account=$1 AND resource=$2", d.account, d.resource, now.Add(15*time.Minute))
	return err
}

func latestTrip(trips []daily.Trip, place string) *daily.Trip {
	var best *daily.Trip
	for i, t := range trips {
		if t.Cancelled || t.Warning != "" || !arrivesAt(t.Destination, place) {
			continue
		}
		if best == nil || t.Departure > best.Departure {
			best = &trips[i]
		}
	}
	return best
}

func (s *Store) announceDeparture(ctx context.Context, d *departure, trip daily.Trip, leave, now time.Time) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		done := func(id *string) (bool, error) {
			tag, err := tx.Exec(ctx, "UPDATE departures SET done=true,leave_at=$3,message_id=$4 WHERE account=$1 AND resource=$2 AND starts_at=$5 AND NOT done", d.account, d.resource, leave, id, d.starts)
			if err == nil && tag.RowsAffected() != 1 {
				return false, ErrWorkChanged
			}
			return id != nil, err
		}
		// Too late to be of use, for example an appointment added just now.
		if now.After(leave.Add(5 * time.Minute)) {
			return done(nil)
		}
		var main, area string
		if err := tx.QueryRow(ctx, `SELECT t.id::text,coalesce((SELECT mcp_area(a.id||'.calendar',a.account) FROM connector_accounts a WHERE a.account=$1 LIMIT 1),'') FROM topics t WHERE t.is_chat`, d.account).Scan(&main, &area); err != nil {
			return false, err
		}
		open, err := attentionAllowed(ctx, tx, main, area, now, true)
		if err != nil {
			return false, err
		}
		if !open {
			return done(nil)
		}
		id := newID()
		if _, err := appendMessage(ctx, tx, main, id, d.message(trip, leave, now), nil, nil); err != nil {
			return false, err
		}
		return done(&id)
	})
}

func (d *departure) message(trip daily.Trip, leave, now time.Time) string {
	var b strings.Builder
	b.WriteString("**Leave at " + leave.In(now.Location()).Format("15:04") + "** for " + d.title + " at " + d.starts.Format("15:04") + ".\n")
	clock := func(raw string) string {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return ""
		}
		return t.In(now.Location()).Format("15:04")
	}
	if trip.Board != "" {
		b.WriteString(trip.Train + " from " + trip.Board + " at " + clock(trip.BoardAt))
		if trip.Platform != "" {
			b.WriteString(", platform " + trip.Platform)
		}
		b.WriteString(". ")
	}
	b.WriteString("You arrive at " + clock(cmp.Or(trip.Expected, trip.Arrival)))
	if trip.Transfers > 0 {
		b.WriteString(" after " + strconv.Itoa(trip.Transfers) + " change")
		if trip.Transfers > 1 {
			b.WriteString("s")
		}
	}
	b.WriteString(".")
	if d.from != "" {
		b.WriteString(" This starts from " + cmp.Or(d.busyWith, "your previous appointment") + ".")
		if d.busyUntil != nil && leave.Before(*d.busyUntil) {
			b.WriteString(" That only ends at " + d.busyUntil.In(now.Location()).Format("15:04") + ", so you will be late if you stay until the end.")
		}
	}
	return b.String()
}

// departureSource is the timetable profile the owner turned this on for.
func departureSource(plans []pollPlan) (turn.ToolAccount, bool) {
	i := slices.IndexFunc(plans, func(p pollPlan) bool {
		return p.source.Departures && p.source.Service == "sbb" && slices.Contains(p.source.Read, "find_journeys")
	})
	if i < 0 {
		return turn.ToolAccount{}, false
	}
	return plans[i].source, true
}
