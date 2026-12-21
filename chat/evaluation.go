package chat

import (
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// These labeled examples run the production policies without accounts,
// stored observations, a model, a database handle or any delivery API.
type Evaluation struct {
	Version int        `json:"version"`
	Passed  int        `json:"passed"`
	Cases   []Scenario `json:"cases"`
}

type Scenario struct {
	ID       string `json:"id"`
	Area     string `json:"area"`
	Input    string `json:"input"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

func (e *Evaluation) record(id, area, input, want, got string) {
	if want == got {
		e.Passed++
	}
	e.Cases = append(e.Cases, Scenario{id, area, input, want, got})
}

func evaluatePolicies() Evaluation {
	e := Evaluation{Version: 1}
	now := time.Date(2027, 4, 2, 3, 10, 0, 0, time.UTC)
	normal := connector.Sample{Kind: "celsius", Changes: 1, Low: 20, High: 20.1}
	var p pattern
	for i := 5; i > 0; i-- {
		p = p.observe(normal, now.Add(-time.Duration(i-1)*24*time.Hour-time.Minute), 1)
	}
	e.record("familiar", "Routing", "Five routine readings were previously assessed as quiet. The next one is 20.1 °C.", "familiar", p.predict(normal, now, 1))
	spike := normal
	spike.High = 30
	e.record("outlier", "Routing", "The same sensor briefly reaches 30 °C inside one batch.", "unusual", p.predict(spike, now, 1))
	e.record("memory", "Routing", "The owner changes a preference after a pattern was learned.", "learning", p.predict(normal, now, 2))

	policy := SchedulePolicy{start: 21 * 60, end: 7*60 + 30, zone: time.UTC}
	normalNotice := decision{Decision: "notify", Summary: "A fare changed."}
	_, reason, _ := normalNotice.outcome(policy.quiet(now), false)
	e.record("brief", "Delivery", "An ordinary update arrives at 03:10 during quiet hours.", "quiet_hours", reason)
	urgent := decision{Decision: "urgent", Urgency: "irreversible_loss", Summary: "The verified deadline passes before morning."}
	_, _, alert := urgent.outcome(policy.quiet(now), true)
	e.record("urgent", "Delivery", "A verified time-critical loss cannot wait until morning.", "urgent", alert)
	preferred, _ := applyPreference("repeat", false, normalNotice)
	e.record("repeat", "Delivery", "The owner wants a notice only after a second occurrence.", "silent", preferred.Decision)

	m := WebMonitor{Compare: "below", Threshold: "900", Unit: "CHF", Ends: now.Add(24 * time.Hour)}
	fare := `{"value":"890","unit":"CHF","summary":"Return fare","evidence":"CHF 890"}` + "\nhttps://example.org/fare"
	for _, tc := range []struct{ id, input, body, expected string }{
		{"target", "A directly quoted CHF 890 fare is below CHF 900.", fare, "matched"},
		{"currency", "The quote switches to EUR while the target stays in CHF.", strings.ReplaceAll(fare, "CHF", "EUR"), "unverified"},
		{"unsupported", "The numeric claim and its supporting quote disagree.", strings.Replace(fare, "CHF 890", "CHF 980", 1), "unverified"},
	} {
		r, ok := m.parse(tc.body)
		e.record(tc.id, "Evidence", tc.input, tc.expected, m.evaluate(r, ok, false, 0, now).reason)
	}
	base := agenttools.Option{Name: "North", Price: "940", Currency: "CHF", Quote: "CHF 940", Start: "2027-04-12", End: "2027-04-20", Availability: "available", Source: "https://example.org/north"}
	alt := agenttools.Option{Name: "South", Price: "890", Currency: "CHF", Quote: "CHF 890", Start: "2027-04-11", End: "2027-04-20", Availability: "available", Source: "https://example.org/south"}
	b := Shortlist{ID: "fares", Category: "flight", Basis: "person", Topic: "trip", Options: []Choice{{State: "selected", Report: base, Current: true}, {State: "open", Report: alt, Current: true}}}
	o, found := savings(b, ProjectLimits{})
	result := "no offer"
	if found {
		result = "wrong comparison"
		if strings.Contains(o.Title, "CHF 50 per person") && strings.Contains(o.Detail, "1 day earlier") {
			result = "CHF 50 less, 1 day earlier"
		}
	}
	e.record("shift", "Recommendations", "Two return fares cost CHF 940 and CHF 890. The second leaves a day earlier.", "CHF 50 less, 1 day earlier", result)
	judge := func(b Shortlist, l ProjectLimits) string {
		if _, ok := savings(b, l); ok {
			return "suggest"
		}
		return "withhold"
	}
	l := ProjectLimits{Start: "2027-04-12", End: "2027-04-21", Preferences: "private notes"}
	e.record("dates", "Recommendations", "The cheaper departure now falls before the earliest allowed date.", "withhold", judge(b, l))
	b.Options[1].Report.Availability = "unavailable"
	e.record("withdraw", "Recommendations", "The cheaper flight sells out after Pip recommends it.", "withhold", judge(b, ProjectLimits{}))
	b.Options[1].Report = alt
	b.Options[1].State = "dismissed"
	e.record("dismiss", "Recommendations", "The owner has dismissed the cheaper option.", "withhold", judge(b, ProjectLimits{}))

	sharing := "private"
	if l.publicScope() != "" {
		sharing = "shared"
	}
	e.record("privacy", "Privacy", "Travel filters have never been enabled for web searches.", "private", sharing)
	l.Search = true
	scope := l.publicScope()
	sharing = "unexpected fields"
	if strings.Contains(scope, l.Start) && !strings.Contains(scope, l.Preferences) {
		sharing = "dates only"
	}
	e.record("filters", "Privacy", "The owner opts into dates and also has a private note.", "dates only", sharing)

	write := connector.Write{ID: "demo", Operation: "create_comment", Destination: "example/issues/1", Body: "First version", Binding: connector.Binding{Message: "example", Revision: 1, Expires: now.Add(time.Hour).Unix()}, Deadline: now.Add(time.Minute)}
	check := func() string {
		if write.Authorized("github", "fixture", now) {
			return "eligible"
		}
		return "blocked"
	}
	e.record("pending", "Approvals", "A proposed comment has no owner approval.", "blocked", check())
	write.Digest = write.Fingerprint("github", "fixture")
	e.record("exact", "Approvals", "An exact synthetic approval matches the pending comment.", "eligible", check())
	write.Body = "Another version"
	e.record("drift", "Approvals", "The comment changes after approval.", "blocked", check())
	return e
}
