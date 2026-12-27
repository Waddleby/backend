package gateway

import (
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

func show(t *testing.T, service, tool, result, zone string) *widget.Widget {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	w := readWidgets[service](read{Tool: tool, Result: jsontext.Value(result), Now: time.Date(2031, 5, 3, 8, 40, 0, 0, time.UTC).In(loc)})
	if w != nil {
		if err := w.Clean(); err != nil {
			t.Fatal(service, err)
		}
	}
	return w
}

func rows(w *widget.Widget) []widget.Item { return w.Blocks[0].(*widget.List).Items }

func TestCalendarWidget(t *testing.T) {
	const day = `{"timeZone":"Europe/Zurich","items":[
 {"id":"1","summary":"Holiday","status":"confirmed","start":{"date":"2031-05-03"},"end":{"date":"2031-05-04"}},
 {"id":"2","summary":"Call","status":"confirmed","start":{"dateTime":"2031-05-03T10:30:00+02:00"},"end":{"dateTime":"2031-05-03T11:00:00+02:00"},"htmlLink":"https://www.google.com/calendar/event?eid=1"},
 {"id":"3","summary":"Visit\u202e","location":"Pier 1","start":{"dateTime":"2031-05-03T14:00:00+02:00"},"end":{"dateTime":"2031-05-03T15:30:00+02:00"}},
 {"id":"4","start":{"dateTime":"2031-05-03T15:00:00+02:00"},"end":{"dateTime":"2031-05-03T15:30:00+02:00"}},
 {"id":"5","summary":"Off","status":"cancelled","start":{"dateTime":"2031-05-03T16:00:00+02:00"},"end":{"dateTime":"2031-05-03T17:00:00+02:00"}}]}`
	w := show(t, "calendar", "list_events", day, "Europe/Zurich")
	items := rows(w)
	if w.Title != "Saturday, 3 May" || w.Summary != "4 events, 2 overlap. Next: Visit at 14:00" || len(items) != 4 || items[0].Date != "2031-05-03" || items[0].Start != nil ||
		items[1].Badge != nil || items[2].Title != "Visit" || items[2].Badge == nil || items[3].Badge == nil || items[3].Title != "No title" || items[1].Value != nil {
		t.Fatalf("%+v %+v", w, items)
	}
	const later = `{"id":"9","summary":"Dentist","start":{"dateTime":"2031-05-05T16:00:00+02:00"},"end":{"dateTime":"2031-05-05T16:30:00+02:00"}}`
	w = show(t, "calendar", "search_events", strings.Replace(day, "]}", ","+later+"]}", 1), "Europe/Zurich")
	if items = rows(w); w.Title != "Calendar" || items[4].Value == nil || items[4].Value.Date != "2031-05-05" {
		t.Fatalf("%+v %+v", w, items)
	}
	if w = show(t, "calendar", "get_event", later, "Europe/Zurich"); w == nil || rows(w)[0].Title != "Dentist" {
		t.Fatal(w)
	}
	for _, other := range []string{`{"items":[]}`, `{"state":"denied"}`, `[]`, `null`, `"text"`} {
		if w := show(t, "calendar", "list_events", other, "UTC"); w != nil {
			t.Error(other, w)
		}
	}
	if show(t, "calendar", "suggest_time", day, "UTC") != nil {
		t.Error("a suggestion is not a list of events")
	}
}

// Google writes a due day as midnight UTC. It must not move with the zone.
func TestTasksWidget(t *testing.T) {
	const list = `{"items":[{"title":"Card"},{"title":"Quote","due":"2031-05-02T00:00:00.000Z"},{"title":"Tickets","due":"2031-05-03T00:00:00.000Z"},{"title":"Done","status":"completed"},{"title":" "}]}`
	for _, zone := range []string{"America/New_York", "Europe/Zurich", "Pacific/Auckland"} {
		w := show(t, "tasks", "list_tasks", list, zone)
		items := rows(w)
		if w.Detail != "3 open" || w.Summary != "3 open tasks, 1 overdue" || items[0].Title != "Quote" || items[0].Badge == nil || items[1].Value.Date != "2031-05-03" || items[1].Badge != nil || items[2].Value != nil {
			t.Fatalf("%s %+v %+v", zone, w, items)
		}
	}
	if w := show(t, "tasks", "list_tasks", strings.Replace(list, "{", `{"nextPageToken":"x",`, 1), "UTC"); w.Detail != "" || w.Summary != "Open tasks, 1 overdue" {
		t.Error("claims a total it does not know", w)
	}
}

func TestHomeWidget(t *testing.T) {
	const head = `{"device":"%d","name":"%n","unit":"%u","from":"2031-05-02T10:40:00+02:00","to":"2031-05-03T10:40:00+02:00","changes":3,"points":[%p]}`
	history := func(device, name, unit, points string) string {
		return strings.NewReplacer("%d", device, "%n", name, "%u", unit, "%p", points).Replace(head)
	}
	w := show(t, "homeassistant", "read_device_history", history("sensor.studio", "Studio", "°C", `{"at":"2031-05-02T10:40:00+02:00","state":"21"},{"at":"2031-05-02T20:00:00+02:00","state":"unavailable"},{"at":"2031-05-03T09:00:00+02:00","state":"21.4"}`), "Europe/Zurich")
	chart := w.Blocks[0].(*widget.Chart)
	if w.Symbol != "thermometer" || w.Lead == nil || *w.Lead.Number != 21.4 || chart.Digits != 1 || len(chart.Points) != 4 || chart.Points[1].Value != nil || w.Summary != "Studio: 21.4 °C" {
		t.Fatalf("%+v %+v", w, chart)
	}
	w = show(t, "homeassistant", "read_device_history", history("binary_sensor.door", "Door", "", `{"at":"2031-05-02T10:40:00+02:00","state":"off"},{"at":"2031-05-03T07:00:00+02:00","state":"on"},{"at":"2031-05-03T07:10:00+02:00","state":"off"},{"at":"2031-05-03T10:15:00+02:00","state":"on"}`), "Europe/Zurich")
	chart = w.Blocks[0].(*widget.Chart)
	if chart.Rest != "Off" || len(chart.Spans) != 2 || w.Status == nil || w.Status.Text != "On" || w.Status.Since == nil || w.Status.Since.UTC().Format("15:04") != "08:15" {
		t.Fatalf("%+v %+v %+v", w, w.Status, chart)
	}
	// Without a change in the period nobody knows since when.
	if w = show(t, "homeassistant", "read_device_history", history("lock.front", "Front", "", `{"at":"2031-05-02T10:40:00+02:00","state":"locked"}`), "UTC"); w.Status == nil || w.Status.Since != nil {
		t.Fatalf("%+v", w.Status)
	}
	for name, raw := range map[string]string{
		"denied":      `{"state":"denied","error":"The owner does not share this device."}`,
		"no readings": history("sensor.a", "A", "°C", `{"at":"2031-05-02T10:40:00+02:00","state":"unavailable"}`),
		"many states": history("sensor.b", "B", "", `{"at":"2031-05-02T10:40:00+02:00","state":"a"},{"at":"2031-05-02T11:00:00+02:00","state":"b"},{"at":"2031-05-02T12:00:00+02:00","state":"c"},{"at":"2031-05-02T13:00:00+02:00","state":"d"},{"at":"2031-05-02T14:00:00+02:00","state":"e"}`),
	} {
		if w := show(t, "homeassistant", "read_device_history", raw, "UTC"); w != nil {
			t.Error(name, w)
		}
	}
}

// The gateway names the source, whatever the calendar entry says.
func TestShowConnector(t *testing.T) {
	c := &Service{Zone: "Europe/Zurich"}
	const event = `{"items":[{"id":"1","summary":"Call","start":{"dateTime":"2031-05-03T10:30:00+02:00"},"end":{"dateTime":"2031-05-03T11:00:00+02:00"},"htmlLink":"https://www.google.com/calendar/event?eid=1"},{"id":"2","summary":"Trap","start":{"dateTime":"2031-05-03T12:30:00+02:00"},"end":{"dateTime":"2031-05-03T13:00:00+02:00"},"htmlLink":"https://calendar.google.com.evil.example/"}]}`
	account := target{ID: "calendar_0123456789abcdef", Service: "calendar", Name: "Studio"}
	out := c.views(account, turn.Scope{Topic: "t"}, turn.ToolQuery{Tool: "list_events", Arguments: "{}"}, event)
	if len(out.Views) != 1 || out.Text != event {
		t.Fatalf("%+v", out)
	}
	w := out.Views[0].Widget
	if w.Source.Name != "Google Calendar" || w.Source.Account != "Studio" || w.Key != "calendar_0123456789abcdef/calendar:2031-05-03" || !rows(w)[0].Link.Own || rows(w)[1].Link.Own {
		t.Fatalf("%+v %+v", w, w.Source)
	}
}
