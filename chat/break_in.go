package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// entryDelay is how long someone who comes home has to disarm the alarm.
	// Systems allow 30 seconds to about four minutes, mostly one.
	entryDelay = 4 * time.Minute
	// An opening belongs to an alarm that reacts to it within this time.
	entryReach = 5 * time.Minute
)

// entry is an armed alarm system that began its entry delay, with the doors and
// windows that opened around then.
type entry struct {
	alarm    string // The event of the alarm system.
	at       time.Time
	disarmed bool // Someone knew the code. That is how people come home.
	opened   []string
	names    []string
}

func (e entry) has(id string) bool {
	return e.alarm != "" && (id == e.alarm || slices.Contains(e.opened, id))
}

// overdue reports whether nobody disarmed the alarm in time. If the system
// works it goes off by itself now. Without power it never reports that.
func (e entry) overdue(now time.Time) bool {
	return e.alarm != "" && !e.disarmed && now.Sub(e.at) >= entryDelay
}

// entry reads the home events of one check together. Each is harmless alone. A
// phone or person that is at home proves nothing, because its record does not
// tell an arrival from a new position of someone who sleeps there.
func (j *Job) entry(ctx context.Context, tx pgx.Tx) (entry, error) {
	var found entry
	for _, item := range j.events {
		if !strings.HasPrefix(item.Resource, "alarm_control_panel.") || !item.measured() || item.Observed == nil {
			continue
		}
		record, err := item.record(ctx, tx)
		if err != nil {
			return entry{}, err
		}
		last, first := stateChange.FindStringSubmatch(item.Text), stateChange.FindStringSubmatch(item.earlierChange())
		system := entry{alarm: item.ID, at: *item.Observed}
		switch {
		case last == nil:
			continue
		case strings.HasPrefix(last[1], "armed_") && last[2] == "pending":
			switch state := plain(record.state); {
			case state == "disarmed":
				system.disarmed = true
			case state == "triggered" || strings.HasPrefix(state, "armed_"):
				continue // It rings by itself, or the delay ended without a reason.
			}
		case first != nil && strings.HasPrefix(first[1], "armed_") && first[2] == "pending" && last[1] == "pending" && last[2] == "disarmed":
			system.disarmed = true
		default:
			continue
		}
		// With two systems the one that nobody disarmed counts.
		if found.alarm == "" || found.disarmed {
			found = system
		}
	}
	if found.alarm == "" {
		return found, nil
	}
	for _, item := range j.events {
		if !item.measured() || item.Observed == nil || item.Observed.Sub(found.at).Abs() > entryReach {
			continue
		}
		last, first := stateChange.FindStringSubmatch(item.Text), stateChange.FindStringSubmatch(item.earlierChange())
		opened := func(change []string) bool {
			return change != nil && slices.Contains([]string{"on", "open", "opening", "unlocked"}, plain(change[2]))
		}
		if !opened(last) && !opened(first) {
			continue
		}
		record, err := item.record(ctx, tx)
		if err != nil {
			return entry{}, err
		}
		domain, _, _ := strings.Cut(item.Resource, ".")
		if domain != "cover" && domain != "lock" && (domain != "binary_sensor" || !slices.Contains([]string{"door", "garage_door", "window", "opening", "lock"}, record.class)) {
			continue
		}
		found.opened, found.names = append(found.opened, item.ID), append(found.names, record.name)
	}
	return found, nil
}

// alert makes sure that a break-in rings and that coming home does not. The
// model writes the text. Without one the facts have to do.
func (e entry) alert(s *Store, id string, d decision, now time.Time) decision {
	if e.disarmed {
		if d.Urgency == "immediate_safety" {
			d.Urgency = ""
			if d.Decision == "urgent" {
				d.Decision = "notify"
			}
		}
		return d
	}
	if id != e.alarm || !e.overdue(now) || d.Decision == "urgent" && d.Urgency == "immediate_safety" {
		return d
	}
	text := strings.TrimSpace(d.Summary)
	if text == "" {
		text = "The alarm system was armed and started its entry delay at " + s.moment(e.at, now)
		if len(e.names) > 0 {
			text += ", when this opened: " + strings.Join(e.names, ", ")
		}
		text += ". Nobody has disarmed it. Stay somewhere safe and call the police if you don’t know why."
	}
	return decision{ID: id, Decision: "urgent", Urgency: "immediate_safety", Summary: text, Why: d.Why}
}
