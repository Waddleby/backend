package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

func TestPhysicalPlace(t *testing.T) {
	for raw, want := range map[string]string{
		"Sechseläutenplatz 1,\n8001 Zürich, Switzerland": "Sechseläutenplatz 1, 8001 Zürich, Switzerland",
		"Meeting room 4":                       "Meeting room 4", // Only the timetable check rejects it.
		"https://meet.google.com/abc-defg-hij": "",
		"Microsoft Teams Meeting, Room 2":      "",
		"Zoom, 123 456 789":                    "",
		"Kitchen":                              "",
		"":                                     "",
	} {
		if got := physicalPlace(raw); got != want {
			t.Errorf("%q: got %q", raw, got)
		}
	}
	for _, tc := range []struct {
		resolved, place string
		want            bool
	}{
		{"Zürich, Sechseläutenplatz 1", "Sechseläutenplatz 1, 8001 Zürich, Switzerland", true},
		{"Zürich, Sechseläutenplatz 1", "Sechselaeutenplatz 1, Zuerich", true},
		{"Bern, Freiburgstrasse 18", "Inselspital, Freiburgstrasse 18, 3010 Bern", true},
		{"Meeting Point, St. Gallen", "Meeting room 4", false},
		{"Thun, Bahnhofstrasse 1", "Bahnhofstrasse 1, Zürich", false},
		{"Bern", "Bundesplatz 3, Bern", false},
	} {
		if arrivesAt(tc.resolved, tc.place) != tc.want {
			t.Error(tc)
		}
	}
}

// Follow an appointment from the calendar scan to one timely message.
func TestDeparturesDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE chat_automation SET paused=false,initiative='Balanced'")
	now := time.Now().UTC().Truncate(time.Second)
	s := NewStore(db, SchedulePolicy{clock: func() time.Time { return now }, zone: time.UTC, connectorChecks: true}, nil)
	const google, rail = "google_0123456789abcdef", "sbb_0123456789abcdef"
	calendar := turn.ToolAccount{ID: google + ".calendar", Principal: "owner", Revision: "r1", Name: "Personal", Service: "calendar", Read: []string{"list_events"}, Poll: true}
	train := turn.ToolAccount{ID: rail, Principal: "rail", Revision: "r1", Name: "SBB", Service: "sbb", Read: []string{"check_journeys", "find_journeys"}, Poll: true, Departures: true}
	type event struct {
		id, title, place string
		start            time.Time
		length           time.Duration
	}
	const studio, museum = "Lakeside 4, 3600 Thun", "Museumsplatz 9, Bern"
	first := now.Add(2 * time.Hour)
	events := []event{{"fitting", "Kiln fitting", studio, first, time.Hour}, {"room", "Planning", "Meeting room 4", first.Add(time.Minute), time.Hour}}
	resolved := map[string]string{studio: "Thun, Lakeside 4", museum: "Bern, Museumsplatz 9", "Meeting room 4": "Meeting Point, St. Gallen"}
	travel := 40 * time.Minute
	var asked []map[string]string
	s.Gateway = textGateway(func(_ context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
		switch {
		case q.Action == "list_mcp_tools":
			raw, err := json.Marshal([]turn.ToolAccount{calendar, train})
			return string(raw), err
		case q.Account == calendar.ID:
			var rows []string
			for _, e := range events {
				rows = append(rows, fmt.Sprintf(`{"id":%q,"summary":%q,"location":%q,"start":{"dateTime":%q},"end":{"dateTime":%q}}`, e.id, e.title, e.place, e.start.Format(time.RFC3339), e.start.Add(e.length).Format(time.RFC3339)))
			}
			return `{"events":[` + strings.Join(rows, ",") + `]}`, nil
		case q.Tool == "find_journeys":
			var args map[string]string
			if !scope.Scheduled || json.Unmarshal([]byte(q.Arguments), &args) != nil {
				return "", ErrWorkInvalid
			}
			asked = append(asked, args)
			by, err := time.Parse(time.RFC3339, args["arriveBy"])
			if err != nil {
				return "", err
			}
			leave := by.Add(-travel)
			trip := daily.Trip{Origin: args["origin"], Destination: resolved[args["destination"]], Departure: leave.Format(time.RFC3339), Arrival: by.Add(-10 * time.Minute).Format(time.RFC3339), Train: "S1", Platform: "3", Board: "Bern", BoardAt: leave.Add(8 * time.Minute).Format(time.RFC3339)}
			earlier := trip
			earlier.Departure = leave.Add(-30 * time.Minute).Format(time.RFC3339)
			raw, err := json.Marshal(daily.Result{Trips: []daily.Trip{earlier, trip}})
			return string(raw), err
		}
		return `{"source":"fixture","facts":[]}`, nil
	})
	tick := func(d time.Duration) {
		t.Helper()
		now = now.Add(d)
		exec("UPDATE connector_accounts SET seen_at=now(),read_at=now()")
		exec("UPDATE mcp_polls SET last_success=last_success-$1::interval,next_check=next_check-$1::interval", fmt.Sprintf("%d seconds", int(d.Seconds())))
		for range 3 {
			if err := s.pollOnce(ctx); err != nil {
				t.Fatal(err)
			}
		}
		exec("UPDATE mcp_polls SET next_check=now()+interval '10 minutes',last_success=now(),failures=0,reason='regular'")
	}
	said := func() (all []string) {
		t.Helper()
		if err := db.QueryRow(ctx, "SELECT coalesce(array_agg(m.body ORDER BY d.starts_at),'{}') FROM messages m JOIN departures d ON d.message_id=m.id").Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	tick(0)
	var leaked bool
	if err := db.QueryRow(ctx, "SELECT bool_or(resources::text LIKE '%Lakeside%') FROM connector_accounts").Scan(&leaked); err != nil || leaked {
		t.Fatal("the address joined the calendar inventory", err)
	}
	if len(asked) == 0 || asked[0]["origin"] != "home" || len(said()) != 0 {
		t.Fatal("no early look", asked, said())
	}
	// Traffic moved the time to leave. Only the fresh look counts.
	travel = 60 * time.Minute
	tick(65 * time.Minute) // Leaving at the 60 minute mark, noticed late but still useful.
	if got := said(); len(got) != 1 || !strings.Contains(got[0], "**Leave at "+first.Add(-travel).Format("15:04")+"** for Kiln fitting") || !strings.Contains(got[0], "S1 from Bern") || !strings.Contains(got[0], "platform 3") {
		t.Fatal("wrong advice", got)
	}
	for range 3 {
		tick(16 * time.Minute)
	}
	if got := said(); len(got) != 1 {
		t.Fatal("a guessed place or a repeat was announced", got)
	}
	// The next appointment starts where the previous one ends, and overlaps
	// with the time to leave.
	second := now.Add(75 * time.Minute)
	events = []event{{"lunch", "Lunch with Mara", studio, now.Add(10 * time.Minute), 45 * time.Minute}, {"tour", "Museum tour", museum, second, time.Hour}}
	tick(0)
	tick(6 * time.Minute)
	got := said()
	last := got[len(got)-1]
	if !strings.Contains(last, "for Museum tour") || !strings.Contains(last, "starts from Lunch with Mara") || !strings.Contains(last, "you will be late") || asked[len(asked)-1]["origin"] != studio {
		t.Fatal("previous appointment ignored", got, asked[len(asked)-1])
	}
	// Turning it off stops lookups. A cancelled appointment is forgotten.
	train.Departures = false
	events = nil
	n := len(asked)
	tick(5 * time.Minute)
	var kept int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM departures WHERE starts_at>$1", now).Scan(&kept); err != nil || kept != 0 || len(asked) != n {
		t.Fatal("kept a cancelled appointment or asked again", kept, len(asked)-n, err)
	}
}
