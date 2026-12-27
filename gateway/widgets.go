package gateway

import (
	"encoding/json/v2"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/widget"
)

// readWidgets has one function for each service that can show its answer. It
// copies named fields and returns nil for anything it does not recognize.
var readWidgets = map[string]func(read) *widget.Widget{
	"calendar": calendarWidget, "tasks": tasksWidget, home.ID: homeWidget,
}

type calendarTime struct {
	Date     string    `json:"date"`
	DateTime time.Time `json:"dateTime"`
}
type calendarEvent struct {
	ID       string       `json:"id"`
	Title    string       `json:"summary"`
	Status   string       `json:"status"`
	Location string       `json:"location"`
	Link     string       `json:"htmlLink"`
	Start    calendarTime `json:"start"`
	End      calendarTime `json:"end"`
}

func (e calendarEvent) timed() bool { return !e.Start.DateTime.IsZero() && !e.End.DateTime.IsZero() }

func calendarWidget(r read) *widget.Widget {
	var page struct {
		Items []calendarEvent `json:"items"`
	}
	switch r.Tool {
	case "list_events", "search_events":
		if json.Unmarshal(r.Result, &page) != nil {
			return nil
		}
	case "get_event":
		var one calendarEvent
		if json.Unmarshal(r.Result, &one) != nil {
			return nil
		}
		page.Items = []calendarEvent{one}
	default:
		return nil
	}
	events := slices.DeleteFunc(page.Items, func(e calendarEvent) bool {
		return e.ID == "" || e.Status == "cancelled" || !e.timed() && e.Start.Date == ""
	})
	if len(events) == 0 {
		return nil
	}
	zone := r.Now.Location()
	day := func(e calendarEvent) string {
		if e.timed() {
			return e.Start.DateTime.In(zone).Format(time.DateOnly)
		}
		return e.Start.Date
	}
	first := day(events[0])
	several := slices.ContainsFunc(events, func(e calendarEvent) bool { return day(e) != first })
	list, next, clash := &widget.List{Style: "agenda"}, "", 0
	for i, e := range events {
		item := widget.Item{Title: e.Title, Detail: e.Location}
		if strings.TrimSpace(item.Title) == "" {
			item.Title = "No title"
		}
		if e.Link != "" {
			link := widget.Web("", e.Link)
			item.Link = &link
		}
		if several {
			item.Value = widget.Date(day(e))
		}
		if e.timed() {
			item.Start, item.End = &e.Start.DateTime, &e.End.DateTime
			if slices.ContainsFunc(slices.Concat(events[:i], events[i+1:]), func(o calendarEvent) bool {
				return o.timed() && o.Start.DateTime.Before(e.End.DateTime) && e.Start.DateTime.Before(o.End.DateTime)
			}) {
				item.Badge = &widget.Badge{Text: "Overlaps", Tone: widget.Warning}
				clash++
			}
			if next == "" && e.Start.DateTime.After(r.Now) {
				next = fmt.Sprintf("Next: %s at %s", item.Title, e.Start.DateTime.In(zone).Format("15:04"))
			}
		} else {
			item.Date, item.EndDate = e.Start.Date, e.End.Date
		}
		list.Items = append(list.Items, item)
	}
	w := &widget.Widget{Key: "calendar:" + first, Symbol: "calendar", Title: "Calendar", Zone: zone.String(), Blocks: widget.Blocks{list}}
	if at, err := time.Parse(time.DateOnly, first); err == nil && !several {
		w.Title = at.Format("Monday, 2 January")
	}
	w.Detail = widget.Count(len(events), "event")
	w.Summary = w.Detail
	if clash > 0 {
		w.Summary += fmt.Sprintf(", %d overlap", clash)
	}
	w.Summary = widget.Join(". ", w.Summary, next)
	return w
}

func tasksWidget(r read) *widget.Widget {
	var page struct {
		More  string `json:"nextPageToken"`
		Items []struct {
			Title  string `json:"title"`
			Due    string `json:"due"`
			Status string `json:"status"`
		} `json:"items"`
	}
	if r.Tool != "list_tasks" || json.Unmarshal(r.Result, &page) != nil {
		return nil
	}
	list, late := &widget.List{}, 0
	for _, t := range page.Items {
		if strings.TrimSpace(t.Title) == "" || t.Status == "completed" {
			continue
		}
		item := widget.Item{Title: t.Title}
		// Google writes a day as midnight UTC. As an instant it would be the day
		// before in New York.
		if day, _, ok := strings.Cut(t.Due, "T"); ok {
			item.Value = widget.Date(day)
			if day < r.Now.Format(time.DateOnly) {
				item.Badge = &widget.Badge{Text: "Overdue", Tone: widget.Warning}
				late++
			}
		}
		list.Items = append(list.Items, item)
	}
	if len(list.Items) == 0 {
		return nil
	}
	// What is due first comes first, and a task without a day last.
	slices.SortStableFunc(list.Items, func(a, b widget.Item) int {
		due := func(i widget.Item) string {
			if i.Value == nil {
				return "9999"
			}
			return i.Value.Date
		}
		return strings.Compare(due(a), due(b))
	})
	w := &widget.Widget{Key: "tasks", Symbol: "tasks", Title: "Tasks", Blocks: widget.Blocks{list}, Links: []widget.Link{widget.Web("Open Tasks", "https://tasks.google.com/")}}
	// The total is only known if this is all of them.
	if page.More == "" {
		w.Detail = fmt.Sprintf("%d open", len(list.Items))
		w.Summary = widget.Count(len(list.Items), "open task")
	} else {
		w.Summary = "Open tasks"
	}
	if late > 0 {
		w.Summary += fmt.Sprintf(", %d overdue", late)
	}
	return w
}

func homeWidget(r read) *widget.Widget {
	var h home.History
	if r.Tool != agenttools.HomeHistory || json.Unmarshal(r.Result, &h) != nil || h.Device == "" || !h.From.Before(h.To) || len(h.Points)+len(h.Buckets) == 0 {
		return nil
	}
	name, zone := h.Name, r.Now.Location()
	if name == "" {
		name = h.Device
	}
	w := &widget.Widget{Key: h.Device, Symbol: "chart", Title: name, Zone: zone.String()}
	if strings.HasPrefix(h.Unit, "°") {
		w.Symbol = "thermometer"
	}
	if h.Unit != "" {
		chart := readings(h)
		if chart == nil {
			return nil
		}
		last := chart.Points[len(chart.Points)-1]
		w.Blocks, w.Summary = widget.Blocks{chart}, name
		if last.Value != nil {
			value := widget.Number(*last.Value, h.Unit, chart.Digits)
			w.Summary = fmt.Sprintf("%s: %.*f %s", name, chart.Digits, *last.Value, h.Unit)
			// Only a reading that is still true belongs at the top.
			if r.Now.Sub(h.To) < 10*time.Minute {
				w.Lead = value
			}
		}
		return w
	}
	chart, state := states(h)
	if chart == nil {
		return nil
	}
	w.Symbol = "door"
	if domain, _, _ := strings.Cut(h.Device, "."); domain != "binary_sensor" && domain != "cover" && domain != "lock" {
		w.Symbol = "chart"
	}
	w.Blocks, w.Summary = widget.Blocks{chart}, name+": "+state.State
	if r.Now.Sub(h.To) < 10*time.Minute {
		w.Status = &widget.Status{Text: stateName(state.State)}
		// The first point can be older than the period, so its start is unknown.
		if state.At.After(h.From) {
			w.Status.Since = &state.At
		}
	}
	return w
}

// readings draws a numeric sensor. A reading that is missing stays a gap.
func readings(h home.History) *widget.Chart {
	c := &widget.Chart{Style: "line", Unit: h.Unit}
	add := func(at time.Time, n float64) *widget.Moment {
		c.Points = append(c.Points, widget.Moment{At: at, Value: &n})
		for d := c.Digits; d < 2 && math.Abs(n*math.Pow10(d)-math.Round(n*math.Pow10(d))) > 1e-6; d++ {
			c.Digits = d + 1
		}
		return &c.Points[len(c.Points)-1]
	}
	known := false
	for _, b := range h.Buckets {
		p := add(b.From, b.Average)
		p.Low, p.High, known = &b.Low, &b.High, true
	}
	for _, p := range h.Points {
		var n float64
		if _, err := fmt.Sscan(p.State, &n); err != nil {
			c.Points = append(c.Points, widget.Moment{At: p.At})
			continue
		}
		add(p.At, n)
		known = true
	}
	if !known {
		return nil
	}
	// A sensor reports only changes, so its last value still holds at the end.
	if last := c.Points[len(c.Points)-1]; last.At.Before(h.To) && len(h.Buckets) == 0 {
		c.Points = append(c.Points, widget.Moment{At: h.To, Value: last.Value})
	}
	if n := len(c.Points) - 120; n > 0 {
		c.Points = c.Points[n:]
	}
	return c
}

func stateName(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	if s == "" {
		return "Unknown"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// states draws a device that is one thing or another. The state it had longest
// is the background. With more than four it would be a pattern without meaning.
func states(h home.History) (*widget.Chart, home.Point) {
	from := h.From
	if h.Omitted > 0 {
		from = h.Points[0].At
	}
	if !from.Before(h.To) {
		return nil, home.Point{}
	}
	long := map[string]time.Duration{}
	end := func(i int) time.Time {
		if i+1 < len(h.Points) {
			return h.Points[i+1].At
		}
		return h.To
	}
	for i, p := range h.Points {
		long[p.State] += end(i).Sub(p.At)
	}
	if len(long) == 0 || len(long) > 4 {
		return nil, home.Point{}
	}
	rest := h.Points[0].State
	for state, d := range long {
		if d > long[rest] || d == long[rest] && state < rest {
			rest = state
		}
	}
	c := &widget.Chart{Style: "spans", From: &from, To: &h.To, Rest: stateName(rest)}
	// The latest point with the same state began the current one.
	now := h.Points[len(h.Points)-1]
	for i := len(h.Points) - 2; i >= 0 && h.Points[i].State == now.State; i-- {
		now.At = h.Points[i].At
	}
	for i, p := range h.Points {
		if p.State != rest && p.At.Before(end(i)) {
			span := widget.Span{From: p.At, To: end(i), Label: stateName(p.State)}
			if p.State == "unavailable" || p.State == "unknown" {
				span.Tone = widget.Warning
			}
			if n := len(c.Spans); n > 0 && c.Spans[n-1].Label == span.Label && !c.Spans[n-1].To.Before(span.From) {
				c.Spans[n-1].To = span.To
				continue
			}
			c.Spans = append(c.Spans, span)
		}
	}
	return c, now
}
