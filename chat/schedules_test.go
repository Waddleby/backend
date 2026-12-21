package chat

import (
	"testing"
	"time"
)

func TestSchedulePolicy(t *testing.T) {
	p, err := NewSchedulePolicy("Europe/Zurich", "22:00-07:00", 2, 2)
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
		budget      int
	}{{"Local", "22:00-07:00", 1}, {"UTC", "22-7", 1}, {"", "22:00-07:00", 1}, {"UTC", "", 1}, {"UTC", "22:00-07:00", -1}} {
		if _, err := NewSchedulePolicy(bad.zone, bad.hours, bad.budget, bad.budget); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestRepeatedHour(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC) // First local 02:30, before clocks go back.
	for cadence, days := range map[string]int{"daily": 1, "weekly": 7} {
		want := first.In(zone).AddDate(0, 0, days)
		next := nextOccurrence(first, first.Add(time.Second), cadence, zone)
		if !next.Equal(want) {
			t.Errorf("%s: got %v, want %v", cadence, next, want)
		}
	}
}

func TestMidnightGap(t *testing.T) {
	for _, tc := range []struct {
		zone  string
		month time.Month
		day   int
	}{
		{"America/Havana", time.March, 8},
		{"America/Santiago", time.September, 6},
		{"Atlantic/Azores", time.March, 29},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			for cadence, days := range map[string]int{"daily": 1, "weekly": 7} {
				anchor := time.Date(2026, tc.month, tc.day-2*days, 0, 30, 0, 0, zone)
				last := anchor.AddDate(0, 0, days)
				// Older workers could schedule the missing 00:30 at 23:30 the previous day.
				legacy := time.Date(2026, tc.month, tc.day-1, 23, 30, 1, 0, zone)
				if end := nextDayStart(legacy); end.Day() != tc.day || end.Hour() != 1 || end.Minute() != 0 {
					t.Fatalf("today's plan should roll over at the first instant of the next date, got %v", end)
				}
				want := time.Date(2026, tc.month, tc.day+days, 0, 30, 0, 0, zone)
				for _, now := range []time.Time{last, legacy} {
					next := nextOccurrence(anchor, now, cadence, zone)
					if !next.After(now) || !next.Equal(want) {
						t.Errorf("%s after %v: got %v, want %v", cadence, now, next, want)
					}
				}
			}
		})
	}
}

func TestIndependentLimits(t *testing.T) {
	for _, tc := range []struct{ scheduled, connector, want int }{
		{0, -1, -1}, {8, -1, -1}, {0, 16, -1}, {8, 0, 0}, {8, 16, -1},
	} {
		p, err := NewSchedulePolicy("UTC", "22:00-07:00", tc.scheduled, tc.connector)
		if err != nil || p.scheduleLimit != tc.scheduled || p.connectorLimit != tc.want {
			t.Errorf("limits %+v: %+v, %v", tc, p, err)
		}
	}
}
