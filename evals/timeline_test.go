package evals

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

func TestTimelineEvidence(t *testing.T) {
	cases, err := load("", []string{"japan-changes"})
	if err != nil {
		t.Fatal(err)
	}
	c := cases[0]
	world := timeline{}
	step := c.Steps[1]
	_, topic, err := world.prepare(step)
	if err != nil {
		t.Fatal(err)
	}
	const observed = "Only the real assistant said this"
	if err := topic.remember(step.Owner, turn.Answer{Final: observed, Proposals: []agenttools.Proposal{
		{Tool: "set_constraints", Limits: &agenttools.Constraints{Budget: "4200", Currency: "CHF", Basis: "total"}},
	}}); err != nil {
		t.Fatal(err)
	}
	current, _, err := world.prepare(c.Steps[2])
	if err != nil || len(current.History) != 4 || current.History[2].Body != observed ||
		!strings.Contains(current.History[0].Body, "4200") || current.AsOf.Day() != 8 {
		t.Fatal("time, previous reply or owner constraints lost", err)
	}
	main, _, err := world.prepare(c.Steps[5])
	if err != nil || len(main.History) != 2 || strings.Contains(main.History[0].Body, "4200") {
		t.Fatal("topic leaked into Main Chat", err)
	}
	c.Steps[2].At = c.Steps[1].At
	if c.validate() == nil {
		t.Fatal("accepted non-increasing clock")
	}
}

func TestTimelineStopsAtFirstFailure(t *testing.T) {
	cases, err := load("", []string{"overnight-changes"})
	if err != nil {
		t.Fatal(err)
	}
	c := cases[0]
	v, err := (Config{}).evaluate(t.Context(), c, 1)
	if err != nil || len(v.Failures) != 0 || v.Interruptions != 1 || len(v.Steps) != len(c.Steps) {
		t.Fatal("did not isolate the one interruption", err)
	}
	c.Steps[0].Replay.Reply = `{"decisions":[{"id":"counter","decision":"notify"}]}`
	v, err = (Config{}).evaluate(t.Context(), c, 2)
	if err != nil || len(v.Failures) == 0 || len(v.Steps) != 1 || v.Interruptions != 1 {
		t.Fatal("used an invalid earlier answer as future evidence", err)
	}
}

func TestTimelineUsesSuppliedClock(t *testing.T) {
	c := scenario{Mode: "main", Owner: "Remind me tomorrow", At: "2030-01-02T12:00:00Z"}
	c.Want.Proposals = []map[string]any{}
	c.Replay.Reply = "That time is past."
	c.Replay.Calls = []inference.Call{{Tool: "schedule_reminder", Args: []byte(`{"detail":"Reset","at":"2030-01-02T10:00:00Z"}`)}}
	r, _, err := (timeline{}).prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, advance := range []time.Duration{0, -24 * time.Hour} {
		var trace inference.Trace
		when := r
		when.AsOf = r.AsOf.Add(advance)
		a, err := replay(t.Context(), c, when, nil, &trace)
		if err != nil || (len(a.Proposals) == 1) != (advance < 0) {
			t.Fatal("didn't validate reminder against scenario time", err)
		}
	}
}

func TestOutcomeAccounting(t *testing.T) {
	cases, err := load("", []string{"rehearsal-week"})
	if err != nil {
		t.Fatal(err)
	}
	steps := cases[0].Steps
	m, x := completionErrors(steps[2], turn.Answer{Final: `{"decisions":[{"id":"r","fulfilled":"room"}]}`})
	if m != 0 || x != 1 {
		t.Fatal("premature settlement missed")
	}
	m, x = completionErrors(steps[3], turn.Answer{Final: `{"decisions":[{"id":"v","decision":"silent"}]}`})
	if m != 1 || x != 0 {
		t.Fatal("missed settlement not counted")
	}
	metrics := measure([]result{{Steps: []result{{Interactive: true, Metrics: turn.Metrics{Tokens: 7, ModelRounds: 3, Prepared: true}}, {Classified: true, Metrics: turn.Metrics{Tokens: 5}, Failures: []string{"missed"}, Missed: 1}}}})
	if metrics.Turns != 2 || metrics.ModelRounds != 3 || metrics.RoundReports != 1 || metrics.Prepared != 1 || metrics.Passed != 1 || metrics.Interactive != 7 || metrics.Background != 5 || metrics.Missed != 1 || metrics.PerSuccess == nil || *metrics.PerSuccess != 12 {
		t.Fatal(metrics)
	}
}
