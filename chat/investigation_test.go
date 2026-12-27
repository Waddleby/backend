package chat

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

func TestInvestigationMode(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"", "sources"}, {"off", "off"}, {"history", "history"}, {"sources", "sources"}, {"everything", ""},
	} {
		s := &Store{}
		err := s.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute, Investigations: tc.mode})
		if (err != nil) != (tc.want == "") || s.triage.Investigations != tc.want {
			t.Errorf("mode %q: %s, %v", tc.mode, s.triage.Investigations, err)
		}
	}
}

func TestInvestigationScope(t *testing.T) {
	a := sampleFeed(20)
	i := investigation{job: "first", accounts: []connector.Account{a}}
	query := turn.SnapshotQuery{Source: a.ID, Query: "Roadmap"}
	var reads []string
	for _, size := range []int{8, 8, 4} {
		page, offered, err := i.search(query)
		if err != nil || page.Total != 20 || len(page.Entities) != size || len(offered) != size {
			t.Fatal(len(page.Entities), err)
		}
		for n, item := range page.Entities {
			r := a.Resources[n+query.Offset]
			if item.ID != r.ID || item.Writable || len(item.Actions) > 0 || offered[item.Citation] != evidenceOf(a, r) || slices.Contains(reads, item.Citation) {
				t.Fatalf("unexpected search result for %s", r.ID)
			}
			reads = append(reads, item.Citation)
		}
		query.Offset = page.Next
	}
	if query.Offset != 0 {
		t.Fatal("pagination did not end")
	}
	for _, bad := range []turn.SnapshotQuery{
		{Source: "history", Query: "Roadmap"}, {Source: a.ID, Query: "_ _"}, {Source: a.ID, Query: "bad\x00"},
		{Source: a.ID, Query: "Roadmap", Offset: -1}, {Source: a.ID, Query: strings.Repeat("x", 161)},
	} {
		if _, _, err := i.search(bad); err == nil {
			t.Fatalf("invalid read %+v", bad)
		}
	}
	for i.reads < 12 {
		if _, _, err := i.search(query); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := i.search(query); err == nil {
		t.Fatal("read budget was not enforced")
	}
	restore := func(job string) bool {
		replay := investigation{job: job, accounts: i.accounts, offered: map[string]connector.Evidence{}}
		return replay.restore(reads)
	}
	if !restore("first") || restore("second") {
		t.Fatal("cross-job citation")
	}
	a.Resources[0].Version = "changed"
	if restore("first") {
		t.Fatal("stale read restored")
	}
}

func TestInvestigatedDecision(t *testing.T) {
	origin := wakeItem{connector: "google", account: "person", ID: "message", Resource: "calendar:s", version: "c1"}
	mail := connector.Evidence{Source: "google", Account: "person", Resource: "mail:m", Version: "m1"}
	j := &Job{stage: turn.Investigate, topic: "main", events: []wakeItem{origin},
		targets: map[string]int64{"trip": 1}, investigation: &investigation{offered: map[string]connector.Evidence{"mail": mail}}}
	j.investigation.offered["self"] = j.origin(origin)
	d := decision{Decision: "notify", Summary: "The dates differ.", Finding: "conflict", Citations: []string{"mail"},
		Draft: &suggestedDraft{Kind: "reply", Target: "mail", Subject: "Dates", Body: "Could you confirm?"}}
	if !j.validDecision(origin, d) {
		t.Fatal("valid comparison rejected")
	}
	for _, tc := range []struct {
		name   string
		change func(*decision)
	}{
		{"unread", func(d *decision) { d.Citations = []string{"invented"} }},
		{"duplicate", func(d *decision) { d.Citations = []string{"mail", "mail"} }},
		{"self", func(d *decision) { d.Citations = []string{"self"} }},
		{"historical", func(d *decision) { d.Historical = true }},
		{"ungrounded", func(d *decision) { d.Finding = "" }},
		{"uncertain draft", func(d *decision) { d.Finding = "uncertain" }},
		{"resolved draft", func(d *decision) { d.Finding = "resolved" }},
		{"silent draft", func(d *decision) { d.Decision = "silent" }},
		{"remote target", func(d *decision) { d.Draft.Target = "new@example.org" }},
		{"unrecognized operation", func(d *decision) { d.Draft.Kind = "send" }},
		{"extra header", func(d *decision) { d.Draft.Subject = "Hello\nBcc: other@example.org" }},
		{"legacy action", func(d *decision) { d.Reply = "Change" }},
		{"loop", func(d *decision) { d.Decision = "investigate" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, proposal := d, *d.Draft
			v.Draft = &proposal
			tc.change(&v)
			if j.validDecision(origin, v) {
				t.Fatal("invalid assessment accepted")
			}
		})
	}
	if j.validDecision(origin, decision{Decision: "investigate"}) {
		t.Fatal("recursive investigation")
	}
	route := decision{Decision: "investigate"}
	j.stage = turn.Route
	if j.validDecision(origin, d) || !j.validDecision(origin, route) {
		t.Fatal("routing can only request more evidence")
	}
	for _, action := range []string{"remember", "forward", "investigate"} {
		if j.validDecision(origin, decision{Decision: action, Topic: "trip", Summary: "Details changed", Historical: true}) {
			t.Fatal("unsafe historical action", action)
		}
	}
	for _, topic := range []string{"", "trip", "main", "other"} {
		if j.validDecision(origin, decision{Decision: "forward", Topic: topic, Summary: "Details changed"}) != (topic == "trip") {
			t.Fatal("unsafe destination", topic)
		}
	}
	j.stage = ""
	if j.validDecision(origin, route) || j.validDecision(origin, decision{Decision: "remember"}) {
		t.Fatal("legacy path accepted new operations")
	}
}

func TestIncompatibleReferences(t *testing.T) {
	a := connector.Account{ID: "google", User: "person", Operations: []string{"create_email"}, Resources: []connector.Resource{
		{ID: "mail:one", Version: "1", State: "mail@example.org · Studio", Thread: "t1", Booking: &connector.BookingFact{Reference: "R1"}},
		{ID: "calendar:two", Version: "2", Booking: &connector.BookingFact{Reference: "R2"}},
	}}
	item := wakeItem{connector: a.ID, account: a.User, ID: "test", Resource: "mail:one", version: "1"}
	j := Job{events: []wakeItem{item}, investigation: &investigation{accounts: []connector.Account{a}}}
	d := decision{Draft: &suggestedDraft{Kind: "reply", Target: "origin", Body: "Can we confirm?", Subject: "Date"}}
	members := []connector.Evidence{evidenceOf(a, a.Resources[0]), evidenceOf(a, a.Resources[1])}
	if j.reviewDraft(item, d, members, comparison{thread: "t1"}) == nil {
		t.Fatal("missing unkeyed review")
	}
	for range 2 {
		c, err := j.compareSources(context.Background(), nil, members)
		if err != nil || j.reviewDraft(item, d, members, c) != nil {
			t.Fatal("incompatible records produced a review", err)
		}
		slices.Reverse(members)
	}
}

func sampleFeed(n int) connector.Account {
	a := connector.Account{ID: "github", User: "team"}
	for i := range n {
		a.Resources = append(a.Resources, connector.Resource{ID: "catalog#" + strconv.Itoa(i), Version: "1", State: "Roadmap " + strings.Repeat("a", 150), Writable: true})
	}
	return a
}

func TestTrimFeedContext(t *testing.T) {
	a := sampleFeed(3)
	a.Resources[2].State = "Roadmap\n\\\""
	b := sampleFeed(2)
	visible, original := []connector.Account{a, b}, []connector.Account{a, b}
	raw, _ := json.Marshal(visible)
	last, _ := json.Marshal(a.Resources[2])
	trimmed, err := trimFeedContext(visible, original, len(last)+1)
	after, _ := json.Marshal(visible)
	if !trimmed || err != nil || len(raw)-len(after) != len(last)+1 || len(original[0].Resources) != 2 || len(original[1].Resources) != 2 {
		t.Fatal("wrong feed trimmed", err)
	}
	if _, err = trimFeedContext(visible, original, 10000); err != nil || len(original[0].Resources) != 1 || len(visible[1].Resources) != 1 {
		t.Fatal("last visible resource lost", err)
	}
}

func BenchmarkInvestigationSearch(b *testing.B) {
	a := sampleFeed(5000)
	i := investigation{job: "job", accounts: []connector.Account{a}}
	q := turn.SnapshotQuery{Source: "github", Query: "Roadmap catalog#4999"}
	b.ReportAllocs()
	for b.Loop() {
		i.reads = 0
		page, _, err := i.search(q)
		if err != nil || len(page.Entities) != 1 {
			b.Fatal(err)
		}
	}
}

func BenchmarkTrimFeedContext(b *testing.B) {
	a := sampleFeed(5000)
	original := []connector.Account{a}
	raw, err := json.Marshal(original)
	if err != nil {
		b.Fatal(err)
	}
	excess := len(raw) - 16384
	b.ReportAllocs()
	for b.Loop() {
		visible := []connector.Account{a}
		if _, err = trimFeedContext(visible, original, excess); err != nil {
			b.Fatal(err)
		}
	}
}
