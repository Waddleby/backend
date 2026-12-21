package chat

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

func TestMeetingRelevance(t *testing.T) {
	now := time.Date(2029, 1, 9, 9, 0, 0, 0, time.UTC)
	rows := []connector.Resource{
		{ID: "calendar:a", Meeting: &connector.Meeting{Guests: 3}, Version: "r1", State: "2029-01-09T10:00:00Z – 2029-01-09T11:00:00Z busy · Wedding flowers"},
		{ID: "mail:a", State: "no-reply@example.org · Cold room for the florist unavailable", Version: "r2"},
		{ID: "mail:hidden", State: "wedding · excluded", Version: "r3", Excluded: true},
		{ID: "drive:link", State: "https://example.org/private", Version: "r4"},
	}
	plans := meetings("fictional", rows, now)
	if len(plans) != 1 || len(plans[0].support) != 1 || plans[0].support[0].Label != "Cold room for the florist unavailable" {
		t.Fatal("candidate scope", plans)
	}
	b := newBrief("Agenda", now)
	b.add("Meeting", briefItem{body: "Wedding flowers", kind: "calendar"})
	b.meetingCandidates = plans[0].support
	plan := BriefPlan{Next: &now, Trigger: "meeting"}
	_, refs := b.delta(nil, true)
	key, input := plan.meetingInput(b, refs)
	data, _ := json.Marshal(b)
	if len(input) != 2 || strings.Contains(b.text(), "florist") || strings.Contains(string(data), "florist") {
		t.Fatal("private candidate reached public brief")
	}
	raw, _ := json.Marshal(input)
	j := Job{private: &privateJob{key: key, inputs: raw, kind: "morning"}}
	if _, _, err := j.briefResult(`{"summary":"A guess","sources":["` + input[1].ID + `"]}`); err != ErrWorkInvalid {
		t.Fatal("no meeting citation", err)
	}
	if _, _, err := j.briefResult(`{"summary":"Check cold storage.","sources":["S1","` + input[1].ID + `"]}`); err != nil {
		t.Fatal(err)
	}
	b.meetingCandidates = nil
	if next, _ := plan.meetingInput(b, refs); next == key {
		t.Fatal("withdrawal left stale digest current")
	}
}

func TestMeetingOverlapWithoutGuestDetails(t *testing.T) {
	now := time.Date(2029, 1, 9, 9, 0, 0, 0, time.UTC)
	rows := []connector.Resource{
		{ID: "calendar:a", Meeting: &connector.Meeting{Guests: 2}, State: "2029-01-09T10:00:00Z – 2029-01-09T11:00:00Z busy · Review"},
		{ID: "calendar:b", State: "2029-01-09T10:00:00Z – 2029-01-09T11:00:00Z busy · Focus"},
		{ID: "drive:one", Version: "v1", State: "Project report"},
	}
	p := meetings("fictional", rows, now)
	if len(p) != 1 || !p[0].overlap || len(p[0].support) != 1 {
		t.Fatal("missed conflict or lost candidate")
	}
	_, first := p[0].research()
	rows[1].Excluded = true
	p = meetings("fictional", rows, now)
	if len(p) != 1 || p[0].overlap {
		t.Fatal("excluded event caused a conflict")
	}
	if _, next := p[0].research(); first != next {
		t.Fatal("unrelated event changed the research key")
	}
}
