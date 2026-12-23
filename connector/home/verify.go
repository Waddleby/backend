package home

import (
	"context"
	"math"
	"strconv"
	"time"

	"waddleby.local/waddleby/connector"
)

// Only verify effects fully described by the subscribed state. An accepted
// service call (for example scene activation) may have no observable result.
func expectation(action string, data map[string]any, before state) func(state) bool {
	if len(data) == 0 {
		value := map[string]string{"turn_on": "on", "turn_off": "off", "open_cover": "open", "close_cover": "closed", "lock": "locked", "unlock": "unlocked", "media_play": "playing", "media_pause": "paused"}[action]
		if action == "toggle" {
			value = map[string]string{"on": "off", "off": "on"}[before.value]
		}
		if value != "" {
			return func(s state) bool { return s.value == value }
		}
	}
	if len(data) != 1 {
		return nil
	}
	for key, v := range data {
		if action == "set_hvac_mode" && key == "hvac_mode" {
			if mode, ok := v.(string); ok {
				return func(s state) bool { return s.value == mode }
			}
		}
		n, ok := v.(float64)
		if !ok {
			return nil
		}
		equals := func(raw string) bool {
			v, err := strconv.ParseFloat(raw, 64)
			return err == nil && math.Abs(n-v) < 0.0001
		}
		switch action + "/" + key {
		case "turn_on/brightness_pct", "turn_on/brightness":
			if key == "brightness" {
				n = math.Round(n * 100 / 255)
			}
			return func(s state) bool {
				return n == 0 && s.value == "off" || n > 0 && s.value == "on" && s.brightness > 0 && float64(s.brightness) == n
			}
		case "set_temperature/temperature":
			return func(s state) bool { return equals(s.temperature) }
		case "set_cover_position/position":
			return func(s state) bool { return equals(s.position) }
		case "set_percentage/percentage":
			return func(s state) bool { return equals(s.speed) }
		case "volume_set/volume_level":
			return func(s state) bool { return equals(s.volume) }
		case "set_value/value":
			return func(s state) bool { return equals(s.value) }
		}
	}
	return nil
}

func (s *session) verify(ctx context.Context, id string, m states, before state, action string, data map[string]any) connector.Receipt {
	match := expectation(action, data, before)
	if match == nil {
		return connector.Receipt{Outcome: "completed", Reason: "accepted"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
	for {
		current := m[id]
		if current.version != "" && current.version != before.version && available(current.value) {
			result.Observed = current.display(id)
			if len(result.Observed) > 256 {
				result.Observed = ""
			}
			if match(current) && result.Observed != "" {
				return connector.Receipt{Outcome: "completed", Reason: "verified", Observed: result.Observed}
			}
		} else if current.version == before.version && match(current) {
			// The device was already in the requested state.
			return connector.Receipt{Outcome: "completed", Reason: "verified", Observed: current.display(id)}
		}
		d, err := s.next(ctx)
		if err != nil {
			return result
		}
		m.apply(map[string]bool{id: true}, d, nil)
	}
}
