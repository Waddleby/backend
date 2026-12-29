package chat

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// entryDelay is how long someone who comes home has to disarm the alarm.
	// Systems allow 30 seconds to about four minutes, mostly one.
	entryDelay = 4 * time.Minute
	// A door is unlocked and opened shortly before the alarm system reacts.
	entryLead = 2 * time.Minute
)

// step is one change of a device, with its time.
type step struct {
	at       time.Time
	from, to string
}

var datedChange = regexp.MustCompile(`At (\S+) Home Assistant entity \S+ changed from "([^"]*)" to "([^"]*)"\.`)

// steps returns the last change of a device, and the first one if later ones
// replaced it before the check.
func (item wakeItem) steps() (last, first *step) {
	read := func(text string) *step {
		m := datedChange.FindStringSubmatch(text)
		if m == nil {
			return nil
		}
		at, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			return nil
		}
		return &step{at, plain(m[2]), plain(m[3])}
	}
	last, first = read(item.Text), read(item.earlierChange())
	if last == nil || item.Observed == nil {
		return nil, nil
	}
	// The event has the exact time. The text gives the distance between them.
	exact := item.Observed.Sub(last.at)
	last.at = last.at.Add(exact)
	if first != nil {
		first.at = first.at.Add(exact)
	}
	return last, first
}

// entry is one armed alarm system that began its entry delay, with the doors and
// windows that opened from shortly before until it was disarmed.
type entry struct {
	alarm        string // The event of the alarm system.
	began, until time.Time
	disarmed     bool // Someone knew the code. That is how people come home.
	opened       []string
	names        []string
}

func (e entry) has(id string) bool { return id == e.alarm || slices.Contains(e.opened, id) }

// entry reads what a system did. One that drops out or loses power during the
// delay was not disarmed.
func (item wakeItem) entry(state string) (entry, bool) {
	last, first := item.steps()
	if last == nil {
		return entry{}, false
	}
	starts := func(s *step) bool { return s != nil && strings.HasPrefix(s.from, "armed_") && s.to == "pending" }
	e := entry{alarm: item.ID}
	switch {
	case starts(last):
		e.began = last.at
	case starts(first):
		e.began = first.at
	case last.from == "pending" && last.to == "disarmed":
		e.began = last.at.Add(-entryDelay) // Its start is unknown.
	default:
		return entry{}, false
	}
	e.until = e.began.Add(entryDelay)
	// Only a disarmed system can be armed again.
	again := func(s string) bool { return s == "disarmed" || s == "arming" }
	switch {
	case again(last.from) || again(last.to):
		e.disarmed, e.until = true, last.at
	case again(state):
		e.disarmed = true
	case state == "triggered" || strings.HasPrefix(state, "armed_"):
		return entry{}, false // It rings by itself, or the delay ended without a reason.
	}
	return e, true
}

type entries []entry

// entries reads the home events of one check together. Each is harmless alone. A
// phone or person that is at home proves nothing, because its record does not
// tell an arrival from a new position of someone who sleeps there.
func (j *Job) entries(ctx context.Context, tx pgx.Tx) (entries, error) {
	var all entries
	for _, item := range j.events {
		if !strings.HasPrefix(item.Resource, "alarm_control_panel.") || !item.measured() {
			continue
		}
		record, err := item.record(ctx, tx)
		if err != nil {
			return nil, err
		}
		if e, ok := item.entry(plain(record.state)); ok {
			all = append(all, e)
		}
	}
	for _, item := range j.events {
		if len(all) == 0 {
			break
		}
		at, name, err := item.opening(ctx, tx)
		if err != nil {
			return nil, err
		}
		for i := range all {
			if !at.IsZero() && !at.Before(all[i].began.Add(-entryLead)) && !at.After(all[i].until) {
				all[i].opened, all[i].names = append(all[i].opened, item.ID), append(all[i].names, name)
			}
		}
	}
	return all, nil
}

// opening is when a door, window or lock opened, or zero.
func (item wakeItem) opening(ctx context.Context, tx pgx.Tx) (at time.Time, name string, err error) {
	domain, _, _ := strings.Cut(item.Resource, ".")
	if domain != "cover" && domain != "lock" && domain != "binary_sensor" || !item.measured() {
		return at, "", nil
	}
	last, first := item.steps()
	for _, s := range []*step{first, last} {
		if at.IsZero() && s != nil && slices.Contains([]string{"on", "open", "opening", "unlocked"}, s.to) {
			at = s.at
		}
	}
	if at.IsZero() {
		return at, "", nil
	}
	record, err := item.record(ctx, tx)
	if err == nil && domain == "binary_sensor" && !slices.Contains([]string{"door", "garage_door", "window", "opening", "lock"}, record.class) {
		return time.Time{}, "", nil
	}
	return at, record.name, err
}

// of finds the entry an item belongs to. A system that nobody disarmed counts
// before one that was.
func (all entries) of(id string) *entry {
	var found *entry
	for i := range all {
		if all[i].has(id) && (found == nil || found.disarmed && !all[i].disarmed) {
			found = &all[i]
		}
	}
	return found
}

// wait returns until when an item has to wait, or zero. Whoever came home still
// has time for the code. A door and its alarm system that come in separate
// checks wait for each other, never longer than the delay.
func (all entries) wait(ctx context.Context, tx pgx.Tx, item wakeItem, now time.Time) (time.Time, error) {
	partner := `^alarm_control_panel\.`
	if e := all.of(item.ID); e != nil {
		if end := e.began.Add(entryDelay); !e.disarmed && now.Before(end) {
			return end, nil
		}
		if !e.disarmed || len(e.opened) > 0 {
			return time.Time{}, nil
		}
		partner = `^(binary_sensor|cover|lock)\.`
	} else if at, _, err := item.opening(ctx, tx); err != nil || at.IsZero() || now.Sub(at) > entryDelay+entryLead {
		return time.Time{}, err
	}
	var until *time.Time
	err := tx.QueryRow(ctx, `SELECT max(retry_at) FROM connector_events WHERE connector=$1 AND account=$2 AND state='queued' AND failures=0 AND resource_id ~ $3 AND retry_at>$4 AND retry_at<=$5`,
		item.connector, item.account, partner, now, now.Add(entryDelay)).Scan(&until)
	if err != nil || until == nil {
		return time.Time{}, err
	}
	return *until, nil
}

// alert makes sure that a break-in rings and that coming home does not. The
// model writes the text. Without one the facts have to do.
func (e entry) alert(s *Store, id string, d decision, ok bool, now time.Time) (decision, bool) {
	if e.disarmed {
		if !ok {
			// A second look at the door alone would miss the alarm system.
			return decision{ID: id, Decision: "silent"}, true
		}
		if d.Urgency == "immediate_safety" {
			d.Urgency = ""
			if d.Decision == "urgent" {
				d.Decision = "notify"
			}
		}
		return d, ok
	}
	if id != e.alarm || ok && d.Decision == "urgent" && d.Urgency == "immediate_safety" {
		return d, ok
	}
	text := strings.TrimSpace(d.Summary)
	if text == "" {
		text = "The alarm system was armed and started its entry delay at " + s.moment(e.began, now)
		if len(e.names) > 0 {
			text += ", when this opened: " + strings.Join(e.names, ", ")
		}
		text += ". Nobody has disarmed it. Stay somewhere safe and call the police if you don’t know why."
	}
	return decision{ID: id, Decision: "urgent", Urgency: "immediate_safety", Summary: text, Why: d.Why}, true
}
