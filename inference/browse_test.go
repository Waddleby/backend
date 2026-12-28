package inference

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestBrowserScope(t *testing.T) {
	workspace := func(browser string) turn.Line {
		return turn.Line{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced"` + browser + `}`}
	}
	const job = "55555555-1111-1111-1111-111111111111"
	open := func(r turn.Request) (string, string) {
		t.Helper()
		s := newSession(r, Options{})
		params, err := s.threadParams("")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(params["dynamicTools"])
		return string(data), params["developerInstructions"].(string)
	}
	ask := func(browser string) turn.Request {
		return turn.Request{Role: turn.Pip, Interactive: true, Tools: true, History: []turn.Line{workspace(browser), {Author: "owner", Body: "Find a table at Lago"}}}
	}
	for browser, want := range map[string][3]bool{
		"":                              {},
		`,"browser":{"available":true}`: {true, false, false},
		`,"browser":{"available":true,"runs":[{"id":"` + job + `"}]}`: {true, true, true},
		// Without a browser, old sessions can still be read.
		`,"browser":{"available":false,"sessions":[{"id":"` + job + `"}]}`: {},
	} {
		tools, prompt := open(ask(browser))
		got := [3]bool{strings.Contains(tools, `"use_browser"`), strings.Contains(tools, `"message_browser"`), strings.Contains(tools, `"stop_browser"`)}
		if got != want || strings.Contains(prompt, browseGuide) != want[0] {
			t.Error(browser, got)
		}
	}
	// The reader for a website has its own answer format and starts nothing.
	fact := ask(`,"browser":{"available":true}`)
	fact.Side, fact.Fact = true, true
	tools, prompt := open(fact)
	if strings.Contains(tools, "use_browser") || strings.Contains(tools, "look_up") || !strings.Contains(prompt, factInstructions) || strings.Contains(prompt, sideInstructions) {
		t.Error("wrong fact scope")
	}
	fact.Side = false
	if _, err := validatedTranscript(fact, nil); err == nil {
		t.Error("a fact question ran as a conversation")
	}
}

func TestReadBrowser(t *testing.T) {
	const known, other = "55555555-1111-1111-1111-111111111111", "66666666-1111-1111-1111-111111111111"
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Browsed: true, History: []turn.Line{
		{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced","browser":{"available":false,"sessions":[{"id":"` + known + `"}]}}`}, {Author: "owner", Body: "Which one was cheapest?"}}}
	var asked []string
	r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		asked = append(asked, q.Source+" "+q.Query)
		return turn.SnapshotPage{Total: 1, Entities: []turn.SnapshotItem{{ID: q.Query, State: "Seven deals"}}}, nil
	}
	var trace Trace
	if _, err := Replay(t.Context(), r, Options{Trace: &trace}, []Call{
		{Tool: "read_browser", Args: []byte(`{"id":"` + known + `"}`)}, {Tool: "read_browser", Args: []byte(`{"id":"` + other + `"}`)}}); err != nil {
		t.Fatal(err)
	}
	// Only a session that this conversation lists can be read.
	if !slices.Equal(asked, []string{"browser " + known}) || len(trace.Rejected) != 1 {
		t.Fatal(asked, trace.Rejected)
	}
}

func TestBrowserBriefStaysPublic(t *testing.T) {
	s := &session{scope: toolScope{owner: "Find a table for dinner on Saturday"}, exposed: "Booking of Lena Moser, reference 48213377"}
	if s.privateBrief("Find a table for dinner on Saturday at 19:00") || !s.privateBrief("Find a table for Lena Moser on Saturday") {
		t.Error("a website could get text from an app")
	}
}
