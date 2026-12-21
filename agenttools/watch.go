package agenttools

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var sensorID = regexp.MustCompile(`^sensor\.[a-z0-9_]+$`)
var condition = regexp.MustCompile(`^([a-z][a-z0-9_]*\.[a-z0-9_]+) (=|!=|>=|<=|>|<) (.+)$`)

func WatchDuration(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 || d > 30*24*time.Hour || d%time.Second != 0 {
		return -1
	}
	return int(d / time.Second)
}

func number(s string) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// StaleAfter is a standalone check on a provider report timestamp.
// It cannot be composed with edge predicates or wall-clock holds.
func StaleAfter(expr string) time.Duration {
	id, duration, ok := strings.Cut(expr, " stale ")
	if !ok || !sensorID.MatchString(id) {
		return 0
	}
	seconds := WatchDuration(duration, 0)
	if seconds < 60 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func WatchEntity(expr string) string {
	if StaleAfter(expr) > 0 {
		id, _, _ := strings.Cut(expr, " ")
		return id
	}
	m := condition.FindStringSubmatch(expr)
	if m == nil || !Text(expr, 240) {
		return ""
	}
	if m[2] != "=" && m[2] != "!=" {
		if _, ok := number(m[3]); !ok {
			return ""
		}
	}
	return m[1]
}

func Matches(expr, state string) bool {
	m := condition.FindStringSubmatch(expr)
	if m == nil || state == "" {
		return false
	}
	actual, _, _ := strings.Cut(state, " (")
	if m[2] == "=" || m[2] == "!=" {
		equal := strings.EqualFold(actual, m[3])
		if m[2] == "!=" && (actual == "unknown" || actual == "unavailable") {
			return false
		}
		// Sensor displays include a unit. Compare numeric targets in that unit.
		if target, numeric := number(m[3]); numeric && strings.HasPrefix(m[1], "sensor.") {
			raw, _, _ := strings.Cut(actual, " ")
			value, ok := number(raw)
			if !ok {
				return false
			}
			equal = value == target
		}
		return equal == (m[2] == "=")
	}
	parts := strings.Fields(actual)
	if len(parts) == 0 {
		return false
	}
	x, ok := number(parts[0])
	y, valid := number(m[3])
	if !ok || !valid {
		return false
	}
	switch m[2] {
	case ">":
		return x > y
	case "<":
		return x < y
	case ">=":
		return x >= y
	case "<=":
		return x <= y
	}
	return false
}

// Routine describes local gates only. It cannot contain an operation,
// destination, executable expression or approval.
type Routine struct {
	Match      string   `json:"match,omitempty"`
	Guards     []string `json:"guards,omitempty"`
	Unless     []string `json:"unless,omitempty"`
	Transition string   `json:"transition,omitempty"`
	Window     string   `json:"window,omitempty"`
	Days       string   `json:"days,omitempty"`
	Assess     string   `json:"assess,omitempty"`
}

func (r Routine) Configured() bool {
	return r.Match != "" || r.Guards != nil || r.Unless != nil || r.Transition != "" || r.Window != "" || r.Days != "" || r.Assess != ""
}
func (r Routine) Expressions(conditions []string) []string {
	out := slices.Concat(conditions, r.Guards, r.Unless)
	if r.Transition != "" {
		out = append(out, r.Transition)
	}
	return out
}

func (r Routine) During(now time.Time) bool {
	if r.Window != "" {
		start, end, _ := strings.Cut(r.Window, "-")
		hhmm := now.Format("15:04")
		if start < end {
			if hhmm < start || hhmm >= end {
				return false
			}
		} else if hhmm < end {
			now = now.AddDate(0, 0, -1)
		} else if hhmm < start {
			return false
		}
	}
	weekend := now.Weekday() == time.Saturday || now.Weekday() == time.Sunday
	return r.Days == "" || r.Days == "daily" || r.Days == "weekdays" && !weekend || r.Days == "weekends" && weekend
}

func (p Proposal) validWatch() bool {
	r := p.Routine
	if r.Match != "" && r.Match != "any" && r.Match != "all" || r.Days != "" && !slices.Contains([]string{"weekdays", "weekends", "daily"}, r.Days) || r.Assess != "" && !Text(r.Assess, 240) {
		return false
	}
	if r.Guards != nil && (len(r.Guards) < 1 || len(r.Guards) > 8) || r.Unless != nil && (len(r.Unless) < 1 || len(r.Unless) > 8) {
		return false
	}
	if r.Window != "" {
		left, right, ok := strings.Cut(r.Window, "-")
		a, err := time.Parse("15:04", left)
		b, other := time.Parse("15:04", right)
		if !ok || err != nil || other != nil || a.Format("15:04") != left || b.Format("15:04") != right || a.Equal(b) {
			return false
		}
	}
	if len(p.Conditions) < 1 || len(p.Conditions) > 8 || WatchDuration(p.Hold, 0) < 0 || WatchDuration(p.Cooldown, 3600) < 0 {
		return false
	}
	for _, expr := range r.Expressions(p.Conditions) {
		if WatchEntity(expr) == "" || StaleAfter(expr) > 0 && (len(p.Conditions) != 1 || r.Configured() || p.Hold != "") {
			return false
		}
	}
	return true
}
