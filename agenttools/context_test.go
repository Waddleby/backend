package agenttools

import "testing"

func TestGlobalMemorySection(t *testing.T) {
	const whole = "I prefer nonstop flights. A stop works if I can sleep and still save money after the hotel."
	const connection = "for regional flights I want a nonstop option when available."
	const rail = "Also I prefer leaving late enough for the first train to the airport."
	const mixed = "15% sounds fine, " + connection + " " + rail
	for _, tc := range []struct {
		name, owner, detail, section, want string
		ok                                 bool
	}{
		{"conditional preference", whole, whole, "travel", "travel", true},
		{"unfamiliar phrasing", "Les matinées me conviennent mieux.", "Les matinées me conviennent mieux.", "agenda", "core", true},
		{"qualified excerpt", whole, "I prefer nonstop flights.", "travel", "core", true},
		{"mixed conditions", mixed, connection, "core", "core", true},
		{"mixed sentence", mixed, rail, "travel", "core", true},
		{"partial word", mixed, "regional flights I want a nonstop option when available.", "core", "", false},
		{"missing qualifier", mixed, "for regional flights I want a nonstop option", "core", "", false},
		{"trip", "I prefer quiet hotels for this trip.", "I prefer quiet hotels", "lodging", "", false},
		{"threshold", mixed, "15% sounds fine", "core", "", false},
		{"single time", "9am works", "9am works", "travel", "", false},
		{"fabricated", mixed, "I always prefer early flights.", "core", "", false},
		{"quoted", "She wrote \"" + rail + "\"", rail, "core", "", false},
		{"opt out", "Please do not remember this. " + rail, rail, "core", "", false},
		{"sensitive", "Fine, my password is summer.", "my password is summer.", "core", "", false},
		{"permission", "Okay, I authorize a transfer.", "I authorize a transfer.", "core", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Proposal{Tool: "save_memory", Scope: "global", Section: tc.section, Detail: tc.detail}
			if section, ok := p.GlobalMemorySection(tc.owner); ok != tc.ok || ok && section != tc.want {
				t.Fatalf("section=%q ok=%t", section, ok)
			}
		})
	}
}

func TestPreferenceExpensesAndAuthority(t *testing.T) {
	for _, tc := range []struct {
		owner, section string
		allowed        bool
	}{
		{"I prefer nonstop flights. A stop works if I can sleep and still save after hotel costs.", "travel", true},
		{"I prefer nonstop flights. A stop works if I can sleep and still save after paying for a hotel.", "travel", true},
		{"I prefer quiet hotels near the airport.", "lodging", true},
		{"I prefer a train. Pay for my tickets.", "travel", false},
		{"I prefer direct flights. You have permission to pay.", "travel", false},
		{"I prefer direct flights after paying for a hotel. Book my ticket.", "travel", false},
		{"I prefer direct flights after paying for a hotel with my bank card.", "travel", false},
		{"I prefer departures after noon.", "project", false},
		{"I prefer departures after noon.", "", false},
	} {
		p := Proposal{Tool: "save_memory", Scope: "global", Section: tc.section, Detail: tc.owner}
		kind, ok := p.GlobalMemorySection(tc.owner)
		if ok != tc.allowed || ok && (!p.Valid() || kind != tc.section) {
			t.Errorf("%q section=%s ok=%t", tc.owner, kind, ok)
		}
	}
}

func TestSetupStyleEvidence(t *testing.T) {
	const example = "The appointment moved. Here are two routes."
	p := Proposal{Tool: "save_memory", Section: "communication", Detail: "style:impact,options"}
	if got, ok := p.SetupDetail("", true, nil); !ok || got != "Explain the impact. Offer practical alternatives." {
		t.Fatalf("unexpected style %q", got)
	}
	if _, ok := p.SetupDetail("", false, nil); ok {
		t.Fatal("classified a missing example")
	}
	if _, ok := p.SetupDetail("", true, []Proposal{p}); ok {
		t.Fatal("accepted two classifications")
	}
	for _, text := range []string{example, "style:", "style:impact,impact", "style:impact,schedule a trip", "style:reason,impact,action,options"} {
		p.Detail = text
		if _, ok := p.SetupDetail("", true, nil); ok {
			t.Fatal("stored an ungrounded instruction", text)
		}
	}
}

func TestReviewableLesson(t *testing.T) {
	for _, s := range []string{"I book refundable hotels.", "Compare costs after paying for a hotel.", "My train booking was for the wrong date."} {
		if !ReviewablePreference(s) {
			t.Fatal("lost ordinary example", s)
		}
	}
	for _, s := range []string{"My password is summer.", "I grant permission to change this.", "Confirm my medical diagnosis.", "I authorize unreviewed purchases."} {
		if ReviewablePreference(s) {
			t.Fatal("unsafe proposal")
		}
	}
}
