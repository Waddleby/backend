package chat

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

func TestConstraintFit(t *testing.T) {
	c := agenttools.Constraints{Budget: "120", Currency: "CHF", Basis: "night"}
	item := stayList("110").Options[0]
	if optionFit(c, "stay", "total", item) != "review" {
		t.Fatal("price basis")
	}
	c.Currency = "EUR"
	if optionFit(c, "stay", "night", item) != "review" {
		t.Fatal("cross currency")
	}
	c.Start, c.End = "2027-04-13", "2027-04-18"
	if optionFit(c, "stay", "night", item) != "dates" {
		t.Fatal("dates")
	}
	if c = (agenttools.Constraints{Budget: "1", Currency: "CHF"}); c.Valid() {
		t.Fatal("missing basis")
	}
}

func checkLimits(f workspaceFixture) {
	f = projectFixture(f)
	ctx, s, t := f.ctx, f.store, f.t
	const owner = "Start a project for Kyoto. CHF 120 per night. I prefer a ryokan."
	l := agenttools.Constraints{Budget: "120", Currency: "CHF", Basis: "night", Lodging: "ryokan"}
	j := f.send("", owner)
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Title: "Kyoto constraints", Background: "none"}, {Tool: "set_constraints", Limits: &l, Detail: "CHF 120 per night. I prefer a ryokan."}}
	f.complete(j, "Project created")
	get := func() WorkTopic {
		t.Helper()
		for _, v := range f.snapshot().Topics {
			if v.Title == "Kyoto constraints" {
				return v
			}
		}
		t.Fatal("missing topic")
		return WorkTopic{}
	}
	w := get()
	if w.Limits == nil || w.Limits.Constraints != l || w.Limits.Search {
		t.Fatal("missing constraints", w)
	}
	update := func(l ProjectLimits) {
		t.Helper()
		f.do(WorkChange{Action: "set_constraints", Target: w.ID, Rev: get().Rev, Limits: &l}, nil)
	}
	settings := *w.Limits
	settings.Preferences = "private checklist"
	settings.Start, settings.End = "2027-04-12", "2027-04-16"
	update(settings)
	f.do(WorkChange{Action: "set_constraints", Target: w.ID, Rev: w.Rev, Limits: &settings}, ErrWorkChanged)
	now := time.Now().Add(3 * time.Minute)
	start := func() *Job {
		t.Helper()
		j := f.send(w.ID, "Compare Kyoto hotel rates")
		var private bool
		for _, h := range j.history {
			private = private || h.Author == "workspace" && strings.Contains(h.Body, "private checklist")
		}
		if !private {
			t.Fatal("private plan omitted requirements")
		}
		j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Compare Kyoto hotels"}}
		f.complete(j, "Researching.")
		now = now.Add(time.Minute)
		r := f.run(t, now, true)
		h := r.history[0].Body
		if strings.Contains(h, "private checklist") || strings.Contains(h, "120") || strings.Contains(h, "ryokan") != settings.Search || strings.Contains(h, "2027-04-12") != settings.Search {
			t.Fatal("search isolation", h)
		}
		return r
	}
	r := start()
	settings.Search = true
	update(settings)
	if _, err := s.retryHistory(ctx, r); err == nil {
		t.Fatal("stale retry permitted")
	}
	f.complete(r, comparisonReply(stayList("129")))
	if r.reason != "superseded" {
		t.Fatal("obsolete comparison", r.reason)
	}
	r = start()
	f.complete(r, comparisonReply(stayList("115")))
	b := f.board(w.ID)
	if b.Changed || b.Options[0].Fit != "budget" || b.Options[1].Fit != "" {
		t.Fatal("missing budget comparison", b)
	}

	j = f.send(w.ID, "The budget is CHF 160 per night.")
	j.proposals = []agenttools.Proposal{{Tool: "set_constraints", Limits: &agenttools.Constraints{Budget: "160", Currency: "CHF", Basis: "night"}, Detail: "CHF 160 per night"}}
	f.complete(j, "Updated the budget.")
	w = get()
	if w.Limits.Budget != "160" || !w.Limits.Search || w.Limits.Lodging != "ryokan" || !f.board(w.ID).Changed {
		t.Fatal("unrelated fields lost")
	}
	r = start()
	hour := time.Now().UTC().Hour()
	s.schedule.start, s.schedule.end = hour*60, ((hour+1)%24)*60
	f.complete(r, comparisonReply(stayList("112")))
	s.schedule.start, s.schedule.end = 0, 0
	if f.board(w.ID).Rev != b.Rev {
		t.Fatal("premature delivery")
	}
	j = f.send(w.ID, "I prefer a guesthouse now")
	j.proposals = []agenttools.Proposal{{Tool: "set_constraints", Detail: "guesthouse", Limits: &agenttools.Constraints{Lodging: "guesthouse"}}}
	f.complete(j, "Changed type.")
	if get().Limits.Search {
		t.Fatal("new filters automatically shared")
	}
	if err := s.morningBrief(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f.board(w.ID).Rev != b.Rev {
		t.Fatal("held stale result published")
	}
	update(ProjectLimits{})
	if get().Limits != nil {
		t.Fatal("failed to clear")
	}

}
