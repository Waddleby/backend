package home

import "strings"

// Only pass recognized class names to the classifier. An urgent transition
// shortens the wait for classification, never grants notification permission.
func important(id string, s state) (string, bool) {
	domain, _, _ := strings.Cut(id, ".")
	switch domain {
	case "alarm_control_panel":
		return domain, s.value == "triggered"
	case "alert", "siren":
		return domain, s.value == "on"
	case "binary_sensor":
		switch s.class {
		case "smoke", "gas", "carbon_monoxide", "moisture", "safety", "tamper", "problem":
			return s.class, s.value == "on" && s.class != "problem"
		}
	}
	return "", false
}

// Diagnostic readings such as signal strength never wake Pip on their own.
// Watches and questions still see them.
func (o observation) accepted() bool {
	domain, _, _ := strings.Cut(o.entity, ".")
	if o.important || domain == "update" {
		return true
	}
	if o.diagnostic {
		return false
	}
	switch domain {
	case "sensor", "binary_sensor", "event", "alert", "alarm_control_panel", "siren",
		"light", "switch", "climate", "fan", "cover", "valve", "lock", "water_heater",
		"humidifier", "vacuum", "lawn_mower", "media_player", "remote", "button",
		"number", "select", "input_boolean", "input_button", "input_number", "input_select",
		"input_datetime", "input_text", "date", "datetime", "time", "text", "scene":
		return true
	}
	return false
}
