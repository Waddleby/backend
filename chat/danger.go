package chat

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

var (
	// The state of these is one of a few fixed words, so nobody else can have
	// written it. The first group may ring, the second only shares a check.
	deviceState = regexp.MustCompile(`^(alarm_control_panel|alert|binary_sensor|climate|cover|input_boolean|lock|siren|switch|valve|water_heater)\.`)
	plainState  = regexp.MustCompile(`^(light|fan|humidifier|vacuum|lawn_mower|media_player|number|input_number|remote|button|input_button|date|time|datetime|input_datetime)\.`)
	// A sensor can also show the text of a mail or a headline. It counts only
	// while it changes from one number to another.
	sensorNumber = regexp.MustCompile(` changed from "(?:-?[0-9.]+(?: [^\s"]{1,12})?|unknown|unavailable)" to "(-?[0-9.]+)(?: ([^\s"]{1,12}))?"\.`)
	stateChange  = regexp.MustCompile(` changed from "([^"]*)" to "([^"]*)"\.`)

	// Sensors without a class are known by their name. Whole words only, so
	// that co2 and gasoline stay out.
	hazardName = regexp.MustCompile(`[._](?:smoke|rauch|gas|methane|methan|lpg|co|carbon_monoxide|kohlenmonoxid|leak|leck|flood|water_level|wasserstand)(?:_|$)`)
	otherName  = regexp.MustCompile(`battery|batterie|signal|quality|rssi|lqi|price|preis|cost|kosten|consumption|verbrauch`)
	hazardUnit = regexp.MustCompile(`(?i)^(?:ppm|ppb|%|%lel|mg/m³|µg/m³|μg/m³)$`)
	levelUnit  = regexp.MustCompile(`^(?:mm|cm|m|in|ft)$`)
)

const (
	freshDanger = 15 * time.Minute
	// Readings are grouped for up to six hours before anyone looks at them.
	freshReading = 6 * time.Hour
	oneNight     = 12 * time.Hour
)

// measured reports whether an update is the state of a device in the owner's
// home, so that nobody else can have written its text.
func (item wakeItem) measured() bool {
	if agenttools.Provider(item.connector) != "homeassistant" {
		return false
	}
	return deviceState.MatchString(item.Resource) || plainState.MatchString(item.Resource) ||
		strings.HasPrefix(item.Resource, "sensor.") && sensorNumber.MatchString(item.Text) && (item.Previous == "" || sensorNumber.MatchString(item.Previous))
}

// writtenByHome reports whether a record of the inventory holds no text that
// someone else can write.
func writtenByHome(r connector.Resource) bool {
	if strings.HasPrefix(r.ID, "sensor.") {
		number, _, _ := strings.Cut(r.State, " ")
		_, err := strconv.ParseFloat(number, 64)
		return err == nil
	}
	return r.ID == "zone.home" || deviceState.MatchString(r.ID) || plainState.MatchString(r.ID)
}

// homeDevice is what an event says about a device, next to its current state.
type homeDevice struct {
	mayRing, hazard, over bool
	// The state that is the danger. A number has none, because every reading
	// would look like a new danger.
	state string
}

// deviceRecord is a device in the current inventory, empty if it is not listed.
type deviceRecord struct{ name, state, class string }

func (item wakeItem) record(ctx context.Context, tx pgx.Tx) (r deviceRecord, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(max(nullif(r->>'name','')),$3),coalesce(max(r->>'state'),''),coalesce(max(r->>'deviceClass'),'') FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.id=$1 AND a.account=$2 AND r->>'id'=$3`, item.connector, item.account, item.Resource).Scan(&r.name, &r.state, &r.class)
	return r, err
}

// device judges an event of a home device by its class, its reading and what
// happened since. The zero value may not ring.
func (item wakeItem) device(ctx context.Context, tx pgx.Tx, urgency string, now time.Time) (homeDevice, error) {
	var d homeDevice
	if !item.measured() || plainState.MatchString(item.Resource) {
		return d, nil
	}
	record, err := item.record(ctx, tx)
	if err != nil {
		return d, err
	}
	current, class := record.state, record.class
	age := time.Duration(0)
	if item.Observed != nil {
		age = now.Sub(*item.Observed)
	}
	if reading := sensorNumber.FindStringSubmatch(item.Text); strings.HasPrefix(item.Resource, "sensor.") {
		value, err := strconv.ParseFloat(reading[1], 64)
		if err != nil || age > freshReading {
			return d, nil
		}
		hot := class == "temperature" && (reading[2] == "°C" && value >= 60 || reading[2] == "°F" && value >= 140)
		d.hazard = hot || harmful(item.Resource, class, reading[2])
		// A freezer or a medicine fridge can lose its contents at any temperature.
		d.mayRing = d.hazard || class == "temperature" && urgency == "irreversible_loss"
		number, _, _ := strings.Cut(current, " ")
		if latest, err := strconv.ParseFloat(number, 64); err == nil && d.hazard {
			d.over = age > freshDanger && latest < value/2
		}
		return d, nil
	}
	d.mayRing = true
	switch class {
	case "smoke", "gas", "carbon_monoxide", "moisture", "heat", "safety":
		d.hazard = true
	}
	if strings.HasPrefix(item.Resource, "siren.") {
		d.hazard = true
	}
	change := stateChange.FindStringSubmatch(item.Text)
	if change == nil {
		return d, nil
	}
	before, after := plain(change[1]), plain(change[2])
	d.state = after
	back := false
	// It left its state and is back in it already. The danger was in between.
	if earlier := stateChange.FindStringSubmatch(item.earlierChange()); earlier != nil && plain(earlier[1]) == after {
		d.state, back = plain(earlier[2]), true
	}
	// Another version of the same state, such as a new battery level, is no
	// recovery. Neither is a device that cannot be reached.
	if current = plain(current); current != "" && current != after && current != "unavailable" && current != "unknown" {
		back = current == before || atRest(current)
	}
	// An alarm that goes off rings on its own. One that only waits for the code
	// is one incident with the door that opened.
	d.hazard = d.hazard || strings.HasPrefix(item.Resource, "alarm_control_panel.") && d.state == "triggered"
	d.over = back && age > freshDanger
	return d, nil
}

// earlierChange is the first change that a later one replaced before the check.
func (item wakeItem) earlierChange() string {
	if _, v, ok := strings.Cut(item.Text, connector.EarlierChange); ok {
		return v
	}
	return item.Previous
}

// plain drops the details of a state, such as the position of a cover.
func plain(state string) string {
	state, _, _ = strings.Cut(state, " (")
	return state
}

func atRest(state string) bool {
	return slices.Contains([]string{"off", "closed", "locked", "disarmed", "idle"}, state) || strings.HasPrefix(state, "armed_")
}

// harmful names the sensors whose numbers can show a danger to people. The class
// gas also counts what a meter used, and moisture is that of soil.
func harmful(id, class, unit string) bool {
	switch class {
	case "carbon_monoxide":
		return true
	case "gas":
		return hazardUnit.MatchString(unit)
	case "", "distance":
		return hazardName.MatchString(id) && !otherName.MatchString(id) && (hazardUnit.MatchString(unit) || levelUnit.MatchString(unit))
	}
	return false
}

// mayRing decides in code whose alert may pass quiet hours. A home device may.
// For a final loss so may the timetable and the weather, which nobody else can
// write, and a mail whose sender the owner knew before. Everywhere else a
// stranger can write, and nothing tells one from a friend.
func (item wakeItem) mayRing(d decision, device homeDevice) bool {
	if d.Urgency != "irreversible_loss" {
		return device.mayRing
	}
	switch agenttools.Provider(item.connector) {
	case "sbb", "weather":
		return true
	}
	return device.mayRing || item.known != nil && *item.known
}

// danger applies the marks "immediate_safety" and "irreversible_loss". Without
// trust in the source neither gets an alert past quiet hours, however alarming
// it is. By day it stays important. Immediate danger at home is urgent,
// whichever delivery the model chose, and nothing that happened since hides it.
func (d decision) danger(device homeDevice, trusted, quiet bool) decision {
	if d.Urgency != "immediate_safety" && d.Urgency != "irreversible_loss" {
		return d
	}
	if !trusted {
		if d.Decision == "urgent" {
			d.Important = true
			if quiet {
				d.Decision = "notify"
			}
		}
		return d
	}
	if d.Decision == "notify" && d.Urgency == "immediate_safety" {
		d.Decision = "urgent"
	}
	if !device.mayRing || d.Decision != "urgent" {
		return d
	}
	// The door can be shut again before anyone looks. It was still opened.
	d.Historical = true
	if device.over {
		d.Decision = "notify" // Over for a while. Do not wake anyone.
	}
	// Neither a closed topic nor a changed record may withhold it.
	d.Topic, d.Finding, d.Citations, d.Draft, d.Evidence, d.Reply = "", "", nil, nil, "", ""
	return d
}

// rings reports whether an urgent alert of a home device makes a sound. Several
// devices in one check are one incident. The same danger on the same device
// rings again after 15 minutes, then after 30, then every hour. Another state,
// another kind of danger or a hazard sensor never waits for these. Only alerts
// that rang count. Every alert appears in the chat.
func (d homeDevice) rings(ctx context.Context, tx pgx.Tx, id, urgency string) (bool, error) {
	var count int
	var since *float64
	var sibling bool
	err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE same),extract(epoch FROM now()-max(finished_at) FILTER(WHERE same))::float8,coalesce(bool_or(NOT same),false) FROM (
 SELECT o.finished_at,o.resource_id=e.resource_id AS same FROM connector_events e JOIN connector_events o ON o.connector=e.connector AND o.account=e.account AND o.id<>e.id
 LEFT JOIN notice_decisions n ON n.source_id=o.id
 WHERE e.id=$1 AND o.state='delivered' AND CASE o.reason WHEN 'alarm' THEN 'immediate_safety' ELSE o.reason END=$2
  AND (o.resource_id=e.resource_id AND o.finished_at>now()-$4::interval AND coalesce(n.policy->>'state',$3)=$3 OR o.resource_id<>e.resource_id AND o.batch_id=e.batch_id)) rang`,
		id, urgency, d.state, oneNight).Scan(&count, &since, &sibling)
	if err != nil {
		return false, err
	}
	if sibling && !d.hazard {
		return false, nil
	}
	if count == 0 || since == nil {
		return true, nil
	}
	gap := freshDanger
	if !d.hazard {
		gap <<= min(count-1, 2)
	}
	return time.Duration(*since*float64(time.Second)) >= gap, nil
}
