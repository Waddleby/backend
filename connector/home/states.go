package home

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
)

// subscribe_entities sends a baseline, then only changed fields. Ignore
// unrelated attributes, including GPS data and entity pictures.
type attributes struct {
	Name        jsontext.Value `json:"friendly_name"`
	DeviceClass jsontext.Value `json:"device_class"`
	Latest      jsontext.Value `json:"latest_version"`
	Position    jsontext.Value `json:"current_position"`
	Speed       jsontext.Value `json:"percentage"`
	Temperature jsontext.Value `json:"temperature"`
	Current     jsontext.Value `json:"current_temperature"`
	Volume      jsontext.Value `json:"volume_level"`
	Brightness  jsontext.Value `json:"brightness"`
	Unit        jsontext.Value `json:"unit_of_measurement"`
}
type change struct {
	State      string         `json:"s"`
	Attributes attributes     `json:"a"`
	Context    jsontext.Value `json:"c"`
	Changed    float64        `json:"lc"`
	Updated    float64        `json:"lu"`
}
type delta struct {
	Added   map[string]change `json:"a"`
	Changed map[string]struct {
		Plus  change `json:"+"`
		Minus struct {
			Attributes []string `json:"a"`
		} `json:"-,omitzero"` //nolint:staticcheck // This names the key "-". TestRemovedAttributes covers it.
	} `json:"c"`
	Removed []string `json:"r"`
	// moved is a change of the registry instead.
	moved *movement
}
type state struct {
	name, value, unit, contextID, version, class, latest string
	brightness                                           int
	position, speed, temperature, current, volume        string
	// changed is when the value itself last changed, in Unix seconds.
	changed float64
}

// Preserve zero as a reading distinct from a missing or cleared value.
func mergeNumber(dst *string, raw jsontext.Value, removed []string, key string) {
	if slices.Contains(removed, key) {
		*dst = ""
	} else if len(raw) > 0 {
		*dst = ""
		var v float64
		if raw.Kind() == '0' && json.Unmarshal(raw, &v) == nil {
			*dst = strconv.FormatFloat(v, 'g', -1, 64)
		}
	}
}

func (s *state) merge(d change, removed []string) {
	if d.State != "" {
		s.value = d.State
	}
	if d.Changed > 0 {
		s.changed = d.Changed
	}
	if d.Changed > 0 || d.Updated > 0 {
		s.version = strconv.FormatFloat(max(d.Changed, d.Updated), 'f', -1, 64)
	}
	if d.Context.Kind() == '"' {
		_ = json.Unmarshal(d.Context, &s.contextID)
	} else if d.Context.Kind() == '{' {
		var c struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(d.Context, &c) == nil && c.ID != "" {
			s.contextID = c.ID
		}
	}
	if v := d.Attributes.Name; len(v) > 0 {
		s.name = ""
		_ = json.Unmarshal(v, &s.name)
	}
	if v := d.Attributes.DeviceClass; len(v) > 0 {
		s.class = ""
		_ = json.Unmarshal(v, &s.class)
	}
	if slices.Contains(removed, "device_class") {
		s.class = ""
	}
	if v := d.Attributes.Latest; len(v) > 0 {
		s.latest = ""
		_ = json.Unmarshal(v, &s.latest)
	}
	if slices.Contains(removed, "latest_version") {
		s.latest = ""
	}
	mergeNumber(&s.position, d.Attributes.Position, removed, "current_position")
	mergeNumber(&s.speed, d.Attributes.Speed, removed, "percentage")
	mergeNumber(&s.temperature, d.Attributes.Temperature, removed, "temperature")
	mergeNumber(&s.current, d.Attributes.Current, removed, "current_temperature")
	mergeNumber(&s.volume, d.Attributes.Volume, removed, "volume_level")
	if b := d.Attributes.Brightness; len(b) > 0 {
		var n float64
		s.brightness = 0
		if json.Unmarshal(b, &n) == nil && n > 0 && n <= 255 {
			s.brightness = max(1, int(math.Round(n*100/255)))
		}
	}
	if u := d.Attributes.Unit; len(u) > 0 {
		s.unit = ""
		_ = json.Unmarshal(u, &s.unit)
	}
	if slices.Contains(removed, "brightness") {
		s.brightness = 0
	}
	if slices.Contains(removed, "unit_of_measurement") {
		s.unit = ""
	}
}

func (s state) display(id string) string {
	if s.value == "" {
		return "unavailable"
	}
	if !available(s.value) {
		return s.value
	}
	domain, _, _ := strings.Cut(id, ".")
	switch domain {
	case "update":
		if s.value == "on" && s.latest != "" && len(s.latest) <= 64 && !strings.ContainsAny(s.latest, "\n\r\x00") {
			return "on (available version " + s.latest + ")"
		}
	case "cover":
		if s.position != "" {
			return s.value + " (position " + s.position + "%)"
		}
	case "fan":
		if s.speed != "" {
			return s.value + " (speed " + s.speed + "%)"
		}
	case "media_player":
		if s.volume != "" {
			return s.value + " (volume_level " + s.volume + ")"
		}
	case "climate":
		text := s.value
		if s.temperature != "" {
			text += " (target " + s.temperature + ")"
		}
		if s.current != "" {
			text += " (current " + s.current + ")"
		}
		return text
	}
	if strings.HasPrefix(id, "light.") && s.value == "on" && s.brightness > 0 {
		return fmt.Sprintf("on (%d%%)", s.brightness)
	}
	if strings.HasPrefix(id, "sensor.") && s.unit != "" {
		return s.value + " " + s.unit
	}
	return s.value
}

type states map[string]state

// Apply only shared devices, even if the server sends others. Never wake on
// snapshots, metadata churn or an identical redelivery.
func (m states) apply(visible map[string]bool, d delta, emit func(observation)) {
	for id, s := range d.Added {
		if visible[id] {
			var initial state
			initial.merge(s, nil)
			m[id] = initial
		}
	}
	for _, id := range slices.Sorted(maps.Keys(d.Changed)) {
		old, ok := m[id]
		if !ok || !visible[id] {
			continue
		}
		patch := d.Changed[id]
		next := old
		next.merge(patch.Plus, patch.Minus.Attributes)
		m[id] = next
		if emit == nil {
			continue
		}
		if o, ok := transition(id, old, next); ok {
			emit(o)
		}
	}
	for _, id := range d.Removed {
		delete(m, id)
	}
}

// notable returns the devices whose past matters to a watch or a check.
func (m states) notable(watched map[string][]string) states {
	out := states{}
	for id, s := range m {
		if _, ok := watched[id]; ok || telling(id, s.class) {
			out[id] = s
		}
	}
	return out
}

// The version doubles as the time of the change in Unix seconds.
func (s state) at() time.Time {
	seconds, err := strconv.ParseFloat(s.version, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(int64(seconds), int64((seconds-float64(int64(seconds)))*1e9)).UTC()
}

// The same change gets the same ID live and from history, so the server
// discards a repeat after a reconnect.
func transition(id string, old, next state) (observation, bool) {
	before, after := old.display(id), next.display(id)
	at := next.at()
	if before == after || at.IsZero() || len(before) > 160 || len(after) > 160 {
		return observation{}, false
	}
	key := hash(id, next.version, after)
	text := fmt.Sprintf("At %s Home Assistant entity %s changed from %q to %q.", at.Format(time.RFC3339), id, before, after)
	o := observation{at: at, before: before, after: after, class: next.class, entity: id, contextID: next.contextID, telemetry: old.value == next.value}
	if strings.HasPrefix(id, "sensor.") {
		x, e1 := strconv.ParseFloat(old.value, 64)
		y, e2 := strconv.ParseFloat(next.value, 64)
		if e1 == nil && e2 == nil && old.unit == next.unit && !math.IsNaN(x) && !math.IsNaN(y) && !math.IsInf(x, 0) && !math.IsInf(y, 0) {
			o.reading = &readingsRange{min(x, y), max(x, y), next.unit}
			o.telemetry = true
		} else if !available(old.value) && e2 == nil || !available(next.value) && e1 == nil || clockReading(old.value) && clockReading(next.value) {
			// Meter reconnects often affect dozens of readings at once. Keep
			// those edges on the telemetry clock. Watches still see them live.
			o.telemetry = true
		}
	}
	if strings.HasPrefix(id, "update.") {
		o.telemetry = false
	}
	if class, active := important(id, next); class != "" {
		o.important = true
		o.urgent = active && next.value != old.value
		text += " Home Assistant class " + class + "."
	}
	o.item = connector.Observation{ID: key, Resource: id, Version: next.version, At: at, Text: text}
	return o, connector.Event{ID: key, Text: text, Items: []connector.Observation{o.item}}.Valid()
}

func clockReading(value string) bool {
	for _, layout := range []string{time.RFC3339, time.DateOnly, "15:04", "15:04:05"} {
		if _, err := time.Parse(layout, value); err == nil {
			return true
		}
	}
	return false
}

func available(s string) bool { return s != "" && s != "unavailable" && s != "unknown" }

// Resources is the live snapshot for the worker. It never offers a write.
// Changes go through the gateway's own approval.
// marked tells the worker which entities are only details of a device.
func (m states) resources(devices []string, labels map[string]label, marked bool) []connector.Resource {
	var out []connector.Resource
	for _, id := range devices {
		s, ok := m[id]
		if !ok || s.version == "" {
			continue
		}
		r := connector.Resource{ID: id, Name: s.label(labels[id]), State: s.display(id), Version: s.version, Technical: marked && labels[id].technical()}
		if (strings.HasPrefix(id, "sensor.") || strings.HasPrefix(id, "binary_sensor.")) && connector.ValidName(s.class) {
			r.DeviceClass = s.class
		}
		if !r.Valid() {
			// A long state must not hide the device or invalidate the others.
			r.Name, r.State = "", "State omitted (too long or unsupported)"
			if !r.Valid() {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

func (s state) label(l label) string {
	name := s.name
	if name == "" {
		name = l.name
	}
	if l.area != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(l.area)) {
		name = strings.TrimSpace(l.area + " " + name)
	}
	return name
}
