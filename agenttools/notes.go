package agenttools

import "time"

// NoteCategories lists every section a notebook can hold.
var NoteCategories = []string{"general", "travel", "lodging", "home", "work", "agenda", "delivery", "project", "decisions", "identity", "communication", "routines", "avoidance", "research", "example_prefer", "example_avoid", "about", "core", "conventions"}

// NoteExpiry turns the last local day a fact holds into the moment it ends.
func NoteExpiry(day string, now time.Time) (time.Time, bool) {
	last, err := time.ParseInLocation(time.DateOnly, day, now.Location())
	end := last.AddDate(0, 0, 1)
	return end, err == nil && end.After(now) && end.Before(now.AddDate(1, 0, 2))
}
