package home

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"math"
	"slices"
	"strconv"
	"time"
)

func (s *session) history(ctx context.Context, devices []string, from, to time.Time) (map[string][]change, error) {
	if len(devices) == 0 {
		return nil, ErrDevice
	}
	out := map[string][]change{}
	err := s.call(ctx, "history/history_during_period", map[string]any{
		"start_time": from.UTC().Format(time.RFC3339Nano), "end_time": to.UTC().Format(time.RFC3339Nano),
		"entity_ids": devices, "minimal_response": true, "no_attributes": true,
	}, &out)
	return out, err
}

// Missed rebuilds what happened between the last delivered change and the
// current snapshot. complete is false if Home Assistant has no record for a
// device or the gap is too old, so watches must not assume continuity. Only the
// watched devices count for that, if they are known.
func (s *session) missed(ctx context.Context, since time.Time, now states, watched map[string][]string) (out []observation, complete bool, err error) {
	if since.IsZero() {
		return nil, true, nil // first connection, the snapshot is the baseline
	}
	complete = true
	if oldest := time.Now().Add(-historyWindow); since.Before(oldest) {
		since, complete = oldest, false
	}
	var devices []string
	for id, s := range now {
		if s.version != "" {
			devices = append(devices, id)
		}
	}
	if len(devices) == 0 {
		return nil, complete, nil
	}
	slices.Sort(devices)
	rows, err := s.history(ctx, devices, since, time.Now())
	if err != nil {
		if optional(err) != nil {
			return nil, false, err
		}
		return nil, false, nil // no recorder, or no access to it
	}
	for _, id := range devices {
		list := rows[id]
		if len(list) == 0 {
			_, follows := watched[id]
			complete = complete && watched != nil && !follows
			continue
		}
		// History omits attributes. Keep the unit and class of the live state,
		// but not a brightness or position that may have changed since.
		live := now[id]
		last := state{name: live.name, unit: live.unit, class: live.class, value: list[0].State}
		recorded := cmp.Or(list[len(list)-1].Changed, list[len(list)-1].Updated)
		for _, row := range list[1:] {
			next := last
			next.merge(change{State: row.State, Changed: row.Changed, Updated: row.Updated}, nil)
			if next.value != last.value && next.at().After(since) && !next.at().After(live.at()) {
				if o, ok := transition(id, last, next); ok {
					out = append(out, o)
				}
			}
			last = next
		}
		// The same value from a later change means that something in between is
		// missing, such as a door that opened and closed just now.
		if last.value == live.value && live.changed > recorded && live.at().After(since) {
			complete = false
		}
		// The recorder writes a few seconds late. The snapshot has the end.
		if last.value != live.value && live.at().After(since) {
			if o, ok := transition(id, last, live); ok {
				out = append(out, o)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b observation) int { return a.at.Compare(b.at) })
	return out, complete, nil
}

// HistoryLimit bounds one answer. Longer numeric series are summarized.
const HistoryLimit = 120

type Point struct {
	At    time.Time `json:"at"`
	State string    `json:"state"`
}
type Bucket struct {
	From    time.Time `json:"from"`
	Low     float64   `json:"low"`
	High    float64   `json:"high"`
	Average float64   `json:"average"`
}
type History struct {
	Device  string    `json:"device"`
	Name    string    `json:"name,omitempty"`
	Unit    string    `json:"unit,omitempty"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Changes int       `json:"changes"`
	Points  []Point   `json:"points,omitempty"`
	Buckets []Bucket  `json:"buckets,omitempty"`
	// Omitted counts older state changes left out of Points.
	Omitted int    `json:"omitted,omitzero"`
	Note    string `json:"note,omitempty"`
}

// History reads what Home Assistant recorded for one shared device.
func (c *Client) History(ctx context.Context, device string, from, to time.Time) (History, error) {
	out := History{Device: device, From: from, To: to}
	shared, err := c.ready()
	if err != nil {
		return out, err
	}
	if !shared.visible[device] {
		return out, ErrDevice
	}
	if from.IsZero() || !from.Before(to) || to.After(time.Now().Add(time.Minute)) || to.Sub(from) > 31*24*time.Hour {
		return out, ErrRequest
	}
	s, err := c.dial(ctx)
	if err != nil {
		return out, err
	}
	defer s.close()
	m, err := s.subscribe(ctx, []string{device})
	if err != nil {
		return out, err
	}
	rows, err := s.history(ctx, []string{device}, from, to)
	if err != nil {
		return out, err
	}
	if c.shared.Load() != shared {
		return out, ErrUnavailable
	}
	live := m[device]
	out.Name, out.Unit = live.name, live.unit
	return out.fill(rows[device]), nil
}

func (h History) fill(rows []change) History {
	if len(rows) == 0 {
		h.Note = "Home Assistant has no record for this device in this period."
		return h
	}
	type value struct {
		at time.Time
		n  float64
	}
	var numbers []value
	numeric := h.Unit != ""
	for i, row := range rows {
		var s state
		s.merge(row, nil)
		at := s.at().In(h.From.Location())
		if at.Before(h.From) {
			at = h.From // the state at the start of the period
		}
		if i > 0 {
			h.Changes++
		}
		if n, err := strconv.ParseFloat(s.value, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			numbers = append(numbers, value{at, n})
		} else if available(s.value) {
			numeric = false
		}
		h.Points = append(h.Points, Point{at, s.value})
	}
	if len(h.Points) <= HistoryLimit {
		return h
	}
	if !numeric || len(numbers) == 0 {
		h.Omitted = len(h.Points) - HistoryLimit
		h.Points = h.Points[h.Omitted:]
		return h
	}
	// Weight by time, since a sensor reports more often while it changes.
	const buckets = 48
	h.Points = nil
	width := h.To.Sub(h.From) / buckets
	next := 0
	current := numbers[0].n
	for i := range buckets {
		start := h.From.Add(time.Duration(i) * width)
		end := start.Add(width)
		b := Bucket{From: start, Low: current, High: current}
		var sum float64
		at := start
		for ; next < len(numbers) && numbers[next].at.Before(end); next++ {
			v := numbers[next]
			sum += current * v.at.Sub(at).Seconds()
			at, current = v.at, v.n
			b.Low, b.High = min(b.Low, current), max(b.High, current)
		}
		sum += current * end.Sub(at).Seconds()
		b.Average = math.Round(sum/width.Seconds()*100) / 100
		h.Buckets = append(h.Buckets, b)
	}
	return h
}

// JSON keeps the result small enough for one tool answer.
func (h History) JSON() (string, error) {
	data, err := json.Marshal(h)
	return string(data), err
}
