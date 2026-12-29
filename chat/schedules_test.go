package chat

import (
	"testing"
	"time"
)

func TestSchedulePolicy(t *testing.T) {
	p, err := NewSchedulePolicy("Europe/Zurich", "22:00-07:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	anchor := time.Date(2026, 3, 28, 8, 30, 0, 0, p.zone)
	if p.quiet(anchor) || !p.quiet(anchor.Add(-2*time.Hour)) || !p.quiet(anchor.Add(14*time.Hour)) {
		t.Fatal("quiet hours")
	}
	if next := nextOccurrence(anchor, anchor, "daily", p.zone); next.Sub(anchor) != 23*time.Hour || next.Hour() != 8 {
		t.Fatal(next)
	}
	if next := nextOccurrence(anchor, anchor.AddDate(0, 0, 24), "weekly", p.zone); !next.Equal(anchor.AddDate(0, 0, 28)) {
		t.Fatal(next)
	}
	early := anchor.Add(-6 * time.Hour)
	if next := nextOccurrence(early, anchor.AddDate(0, 0, 1), "daily", p.zone); next.Day() != 30 || next.Hour() != 2 {
		t.Fatal("DST gap shifted future check", next)
	}
	for _, bad := range []struct {
		zone, hours string
	}{{"Local", "22:00-07:00"}, {"UTC", "22-7"}, {"", "22:00-07:00"}, {"UTC", ""}} {
		if _, err := NewSchedulePolicy(bad.zone, bad.hours, true, true); err == nil {
			t.Fatal(bad)
		}
	}
}
