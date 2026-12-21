package chat

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// WorkPattern is a suggestion, not an attention rule. Calendar APIs expose
// appointments, not a person's actual working hours. Never return titles,
// email addresses or account data from this aggregate.
type WorkPattern struct {
	Start   string   `json:"start"`
	End     string   `json:"end"`
	Samples int      `json:"samples"`
	Days    []string `json:"days"`
}

func (s *Store) WorkPattern(ctx context.Context) (*WorkPattern, error) {
	return calendarPattern(ctx, s.db, s.schedule.now().In(s.schedule.zone))
}
func calendarPattern(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, now time.Time) (*WorkPattern, error) {
	rows, err := db.Query(ctx, `SELECT observation->>'state' FROM `+calendarResources+` WHERE account_area='work' ORDER BY source,resource LIMIT 400`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []appointment
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if a, ok := parseAppointment(raw, now.Location()); ok {
			events = append(events, a)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return workingWindow(now, events), nil
}
func workingWindow(now time.Time, events []appointment) *WorkPattern {
	type span struct {
		first, last int
		weekday     time.Weekday
	}
	windows := map[string]span{}
	for _, event := range events {
		start, end := event.start.In(now.Location()), event.end.In(now.Location())
		if event.allDay || !event.busy || !start.After(now) || start.After(now.AddDate(0, 0, 30)) || end.Format(time.DateOnly) != start.Format(time.DateOnly) || !end.After(start) {
			continue
		}
		date := start.Format(time.DateOnly)
		first, last := start.Hour()*60+start.Minute(), end.Hour()*60+end.Minute()
		v, ok := windows[date]
		if !ok {
			v = span{first, last, start.Weekday()}
		}
		v.first = min(first, v.first)
		v.last = max(last, v.last)
		windows[date] = v
	}
	var starts, ends []int
	counts := [7]int{}
	for _, v := range windows {
		if v.last-v.first < 4*60 || v.last-v.first > 12*60 {
			continue
		}
		starts = append(starts, v.first)
		ends = append(ends, v.last)
		counts[v.weekday]++
	}
	if len(starts) < 4 {
		return nil
	}
	slices.Sort(starts)
	slices.Sort(ends)
	clock := func(minutes int) string {
		return time.Date(2000, 1, 1, minutes/60, minutes%60, 0, 0, time.UTC).Format("15:04")
	}
	first, last := starts[(len(starts)-1)/2], ends[len(ends)/2]
	result := &WorkPattern{Start: clock(first), End: clock(last), Samples: len(starts)}
	for i, name := range []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"} {
		if counts[(i+1)%7] >= 2 {
			result.Days = append(result.Days, name)
		}
	}
	if len(result.Days) == 0 {
		return nil
	}
	return result
}

// Suggest only owner signals bound to the currently linked principal. Never
// promote an address or repository just because it appeared in inbound text.
type AccountHints struct {
	ReadAt   *time.Time `json:"readAt,omitempty"`
	People   []string   `json:"people"`
	Projects []string   `json:"projects"`
}

func (s *Store) AccountSuggestions(ctx context.Context) (map[string]AccountHints, error) {
	rows, err := s.db.Query(ctx, `SELECT a.id,a.read_at,
 ARRAY(SELECT DISTINCT candidate FROM (
  SELECT l.title candidate FROM active_context_links l WHERE l.connector=a.id AND l.account=a.account AND l.kind='person'
  UNION ALL
  SELECT substr(n.subject,6) FROM notification_preferences n WHERE n.connector=a.id AND n.account=a.account AND n.choice='helpful' AND n.subject LIKE 'from:%'
 ) people WHERE char_length(candidate) BETWEEN 2 AND 80 AND strpos(candidate,',')=0 ORDER BY candidate LIMIT 5),
 ARRAY(SELECT DISTINCT candidate FROM (
  SELECT l.title candidate FROM active_context_links l WHERE l.connector=a.id AND l.account=a.account AND l.kind='project'
  UNION ALL
  SELECT split_part(n.subject,'#',1) FROM notification_preferences n WHERE n.connector=a.id AND n.account=a.account AND n.choice='helpful'
    AND a.id LIKE 'github_%' AND n.subject ~ '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+$'
 ) projects WHERE char_length(candidate) BETWEEN 2 AND 80 AND strpos(candidate,',')=0 ORDER BY candidate LIMIT 5)
 FROM connector_accounts a WHERE display_label<>'' ORDER BY seen_at DESC LIMIT 48`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hints := map[string]AccountHints{}
	for rows.Next() {
		var id string
		var h AccountHints
		if err = rows.Scan(&id, &h.ReadAt, &h.People, &h.Projects); err != nil {
			return nil, err
		}
		hints[id] = h
	}
	return hints, rows.Err()
}
