package agenttools

import "testing"

func TestWatchScope(t *testing.T) {
	p := Proposal{Tool: "track_commitment", Title: "Receive figures", At: "1h", Reference: "N-714", Goal: "Received", Integration: "google", AlsoWatch: "linear"}
	if !p.Valid() || !p.WatchRequested("Track N-714 on Gmail and Linear") || p.WatchRequested("Track N-714 on Gmail") || p.WatchRequested("Track N-7140 on Google and Linear") {
		t.Fatal("second service must be explicitly scoped")
	}
	p.AlsoWatch = p.Integration
	if p.Valid() {
		t.Fatal("duplicate account")
	}
	w := Proposal{Tool: "create_watch", Title: "Grid coverage", Conditions: []string{"sensor.grid stale 20m"}}
	if !w.Valid() || WatchEntity(w.Conditions[0]) != "sensor.grid" {
		t.Fatal("missing reporting watch")
	}
	w.Hold = "1h"
	if w.Valid() {
		t.Fatal("unexpected second clock")
	}
}

func TestCatalog(t *testing.T) {
	examples := map[string]string{
		"compare_plan":            `{"alternative":{"title":"Leave earlier","start":"2027-04-11","end":"2027-04-20"}}`,
		"record_costs":            `{"budget":{"people":2,"costs":[{"title":"Tickets","amount":"300","currency":"CHF","scope":"person","quantity":1,"stage":"estimated"}]},"detail":"CHF 300 per person"}`,
		"set_constraints":         `{"detail":"CHF 5000 per person","constraints":{"budget":"5000","currency":"CHF","basis":"person"}}`,
		"save_shortlist":          `{"list":{"title":"Travel","category":"flight","basis":"person","options":[{"name":"Jet","availability":"unknown","tradeoff":"Shorter"},{"name":"Sky","availability":"unknown","tradeoff":"Longer"}]}}`,
		"propose_skill":           `{"title":"Review notes","detail":"Summarize notes then list blockers.","reference":"review notes"}`,
		"start_worker":            `{"detail":"Compare Kyoto routes."}`,
		"message_worker":          `{"target":"55555555-1111-1111-1111-111111111111","detail":"Change dates."}`,
		"cancel_worker":           `{"target":"55555555-1111-1111-1111-111111111111"}`,
		"track_commitment":        `{"title":"Hotel to confirm","at":"1h","integration":"google","reference":"Royal Inn"}`,
		"resolve_commitment":      `{"target":"01234567-89ab-cdef-8123-456789abcdef","state":"done","detail":"The refund arrived."}`,
		"revise_commitment":       `{"target":"01234567-89ab-cdef-8123-456789abcdef","status":"other","nextStep":"Check settlement","detail":"Still waiting for the credit."}`,
		"rate_update":             `{"target":"reply","state":"helpful","detail":"That one was useful."}`,
		"set_delivery":            `{"integration":"homeassistant","destination":"all","status":"sunday"}`,
		"link_context":            `{"relation":"project","title":"Holiday","reference":"ABC-123"}`,
		"monitor_topic":           `{"title":"Flight deal","detail":"Direct Zurich to Tokyo for April 12","compare":"below","threshold":"900","unit":"CHF","frequency":"once"}`,
		"manage_monitor":          `{"target":"55555555-1111-1111-1111-111111111111","state":"pause"}`,
		"replan_topic":            `{"target":"55555555-1111-1111-1111-111111111111","title":"Departure","detail":"April 12","adjustments":[{"id":"33333333-1111-1111-1111-111111111111","brief":"Compare April 12 routes"}]}`,
		"plan_task":               `{"step":"research","title":"Compare flights","after":["Choose dates"],"detail":"Compare spring flights to Japan"}`,
		"save_document":           `{"title":"Plan","detail":"# Plan\n\nTrip"}`,
		"create_watch":            `{"title":"Door open","conditions":["binary_sensor.door = on","sensor.room > 21"],"hold":"5m"}`,
		"capture_record":          `{"record":{"kind":"Warranty","title":"Acme Camera","state":"noted","quotes":["Acme Camera warranty"]}}`,
		"record_booking":          `{"title":"Studio shoot","source":"confirmation","detail":"Wednesday"}`,
		"research_topic":          `{"detail":"Compare Kyoto hotel locations"}`,
		"schedule_reminder":       `{"detail":"Ferry","at":"30s"}`,
		"schedule_followup":       `{"detail":"Pick dates","at":"2030-03-01T09:00:00+01:00"}`,
		"schedule_recurring_task": `{"detail":"Plan","at":"2h","cadence":"daily"}`,
		"list_schedules":          `{}`,
		"update_schedule":         `{"target":"55555555-1111-1111-1111-111111111111","at":"30m"}`,
		"cancel_schedule":         `{"target":"55555555-1111-1111-1111-111111111111"}`,
		"create_topic":            `{"title":"Holiday","background":"none","tasks":["Choose dates"]}`,
		"create_task":             `{"title":"Choose dates"}`,
		"update_topic":            `{"target":"55555555-1111-1111-1111-111111111111","state":"archived"}`,
		"update_task":             `{"target":"55555555-1111-1111-1111-111111111111","state":"done"}`,
		"forward_topic":           `{"target":"55555555-1111-1111-1111-111111111111","detail":"Travel dates confirmed."}`,
		"link_topic":              `{"target":"55555555-1111-1111-1111-111111111111"}`,
		"run_task":                `{"target":"55555555-1111-1111-1111-111111111111"}`,
		"settle_task":             `{"state":"wait","status":"No reply yet","detail":"Asked the hotel for the garden room.","at":"48h"}`,
		"ask_feedback":            `{"detail":"When?"}`,
		"connector_write":         `{"integration":"mail","operation":"create_message","destination":"m@example.org","detail":"Hello!"}`,
		"ask_permission":          `{"integration":"Slack","destination":"#travel","detail":"Post the itinerary?"}`,
		"save_memory":             `{"section":"travel","detail":"Prefers morning trains."}`,
	}
	for name, example := range examples {
		if _, err := Parse(name, []byte(example)); err != nil {
			t.Error(name, err)
		}
	}
}

func TestMonitorInputs(t *testing.T) {
	for _, raw := range []string{`{"title":"Fare","detail":"flight","compare":"below","threshold":"9e2","unit":"CHF"}`, `{"title":"Fare","detail":"flight","compare":"below","threshold":"900"}`, `{"title":"Fare","detail":"mail user@example.com","compare":"available"}`, `{"title":"Fare","detail":"flight","compare":"changed","unit":"EUR"}`} {
		if _, err := Parse("monitor_topic", []byte(raw)); err == nil {
			t.Fatal("invalid monitor", raw)
		}
	}
}
func TestProjectInputs(t *testing.T) {
	const id = "55555555-1111-1111-1111-111111111111"
	for _, items := range []string{`null`, `[]`, `[{"id":"other"}]`, `[{"id":"` + id + `","permitted":true}]`, `[{"id":"` + id + `"},{"id":"` + id + `"}]`, `[{"id":"` + id + `","brief":"Ask user@example.org"}]`} {
		if _, err := Parse("replan_topic", []byte(`{"target":"`+id+`","title":"Dates","detail":"April","adjustments":`+items+`}`)); err == nil {
			t.Fatal("accepted", items)
		}
	}
}
func TestPermissionNeedsAnExternalDestination(t *testing.T) {
	for _, raw := range []string{`{"detail":"Create a topic?"}`, `{"integration":"Email","detail":"Send?"}`} {
		if _, err := Parse("ask_permission", []byte(raw)); err == nil {
			t.Fatal("accepted unscoped permission")
		}
	}
	if _, err := Parse("create_task", []byte(`{"title":"Plan","integration":"Slack","destination":"#travel"}`)); err == nil {
		t.Fatal("internal tool accepted external fields")
	}
}

func TestTopicDecision(t *testing.T) {
	for _, raw := range []string{
		`{"title":"Kyoto","background":"ask","detail":"Which dates?"}`,
		`{"title":"Kyoto","background":"research","detail":"Kyoto public transit"}`,
		`{"title":"Kyoto","background":"followup","detail":"Check the shortlist","at":"24h"}`,
	} {
		if _, err := Parse("create_topic", []byte(raw)); err != nil {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{
		`{"title":"Kyoto"}`,
		`{"title":"Kyoto","background":"none","detail":"Kyoto"}`,
		`{"title":"Kyoto","background":"research"}`,
		`{"title":"Kyoto","background":"ask","detail":"Which dates?","at":"30s"}`,
		`{"title":"Kyoto","background":"followup","detail":"Check the shortlist"}`,
		`{"title":"Kyoto","background":"always"}`,
		`{"title":"Kyoto","background":"none","tasks":["Choose venue"],"taskId":"Choose venue"}`,
		`{"title":"Kyoto","background":"research","detail":"Compare venues","tasks":["Choose venue"],"taskId":"Choose room"}`,
		`{"title":"Kyoto","background":"research","detail":"Compare venues","tasks":["Choose venue","choose venue"],"taskId":"Choose venue"}`,
	} {
		if _, err := Parse("create_topic", []byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	if _, err := Parse("create_task", []byte(`{"title":"Kyoto","background":"research"}`)); err == nil {
		t.Fatal("background decision outside topic creation")
	}
}

func TestForwardTarget(t *testing.T) {
	first, second := "55555555-1111-1111-1111-111111111111", "66666666-1111-1111-1111-111111111111"
	note := Proposal{Tool: "forward_topic", Target: first, Detail: "Travel on Monday"}
	for _, other := range []Proposal{
		note,
		{Tool: "research_topic", Target: second, Detail: "Wrong trip"},
		{Tool: "link_topic", Target: second},
		{Tool: "update_topic", Target: first, State: "archived"},
		{Tool: "create_topic", Background: "none", Title: "Other"},
	} {
		if !note.Conflicts([]Proposal{other}) || !other.Conflicts([]Proposal{note}) {
			t.Fatal("accepted ambiguous destination", other)
		}
	}
	if note.Conflicts([]Proposal{{Tool: "research_topic", Target: first, Detail: "Compare trains"}}) {
		t.Fatal("rejected a matching search")
	}
}

func TestBookingEvidence(t *testing.T) {
	for raw, want := range map[string]string{"2027-02-29": "", "2030-03-10": "2030-03-10", "wednesday": "Wednesday", "March 10, 2030": "2030-03-10", "3/4": "", "tomorrow": ""} {
		if actual := BookingDay(raw); actual != want {
			t.Errorf("%q gave %q", raw, actual)
		}
	}
	p := Proposal{Tool: "record_booking", Source: "confirmation", Title: "Pool", Detail: "1 April 2027"}
	if !p.Valid() || !p.BookingEvidence("Confirmed 1 April 2027.") || p.BookingEvidence("11 April 2027") {
		t.Fatal("date boundary")
	}
	p.Destination = "Fabricated"
	if p.BookingEvidence("Confirmed 1 April 2027.") {
		t.Fatal("fabricated recipient")
	}
	p.Tool = "booking_draft"
	if p.Valid() {
		t.Fatal("direct draft accepted")
	}
}

func BenchmarkSpecs(b *testing.B) {
	for b.Loop() {
		_ = Specs("Balanced")
	}
}

func BenchmarkParseProposal(b *testing.B) {
	raw := []byte(`{"title":"Kyoto","background":"research","detail":"Public transit"}`)
	for b.Loop() {
		if _, err := Parse("create_topic", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRejectExplicitEmptyAndUnknownFields(t *testing.T) {
	for _, raw := range []string{`{}`, `{"title":"Home","approved":true}`, `{"title":"Home","tool":""}`, `{"title":"Home","detail":null}`, `{"title":"Home","tasks":null}`, `{"title":"Home","tasks":[]}`, `{"title":"Home","calendar":""}`, `{"title":"Home","title":"Duplicate"}`} {
		if _, err := Parse("create_task", []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := Parse("create_topic", []byte(`{"title":"Home","background":"none","tasks":[]}`)); err != nil {
		t.Error(err)
	}
}

func TestSpecsIsolation(t *testing.T) {
	first := Specs("Balanced")
	name := first[0].Name
	first[0] = Spec{}
	if again := Specs("Balanced"); again[0].Name != name {
		t.Fatal("catalog mutated")
	}
}

func TestBookingReference(t *testing.T) {
	p := Proposal{Tool: "record_booking", Title: "Trip", Reference: "TR-202", Source: "calendar", Detail: "2027-04-01"}
	if !p.Valid() || !p.BookingEvidence("TR-202, 2027-04-01") || p.BookingEvidence("TR-2022, 2027-04-01") || p.BookingEvidence("2027-04-01") {
		t.Fatal("wrong occurrence")
	}
	p.Detail = "Monday"
	if p.Valid() {
		t.Fatal("weekday cannot identify an external occurrence")
	}
}

func TestWatchSensorEquality(t *testing.T) {
	for _, c := range []struct {
		condition, state string
		want             bool
	}{
		{"sensor.office = 24", "24.0 °C", true},
		{"sensor.office != 24", "24.0 °C", false},
		{"sensor.office != 24", "unavailable", false},
		{"sensor.office != 24", "NaN °C", false},
		{"sensor.office = unavailable", "unavailable", true},
		{"light.office = on", "on (25%)", true},
	} {
		if Matches(c.condition, c.state) != c.want {
			t.Error(c)
		}
	}
}

func TestQuestionChoices(t *testing.T) {
	if _, err := Parse("create_topic", []byte(`{"title":"Trip","background":"ask","detail":"Where?","choices":["Milan","Paris"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse("create_topic", []byte(`{"title":"Trip","background":"none","choices":["Milan","Paris"]}`)); err == nil {
		t.Fatal("accepted options without a question")
	}
	for _, raw := range []string{
		`{"detail":"Pick","multiple":true}`,
		`{"detail":"Pick","choices":["Only"]}`,
		`{"detail":"Pick","choices":["One","one"]}`,
		`{"detail":"Pick","choices":["One"," Two"]}`,
		`{"detail":"Pick","choices":["One","Two\nThree"]}`,
		`{"detail":"Pick","choices":["a","b","c","d","e","f","g"]}`,
		`{"detail":"Pick","choices":["One","Two"],"selected":["1"]}`,
	} {
		if _, err := Parse("ask_feedback", []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := Parse("ask_permission", []byte(`{"integration":"Slack","destination":"#trip","detail":"Post?","choices":["Allow","Decline"]}`)); err == nil {
		t.Fatal("model supplied permission choices")
	}
}

func TestContainsReferenceBoundaries(t *testing.T) {
	for _, tt := range []struct {
		text, key string
		want      bool
	}{
		{"Jojo", "Jo", false}, {"Jojo and Jo", "jo", true}, {"ÑÑ", "ñ", false},
		{"abc_jo", "Jo", false}, {"A-A-A!", "A-A", true}, {"Jojo only", "jo", false},
	} {
		if got := ContainsReference(tt.text, tt.key); got != tt.want {
			t.Errorf("ContainsReference(%q, %q) = %v", tt.text, tt.key, got)
		}
	}
}
