package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func stayList(amount string) agenttools.Comparison {
	return agenttools.Comparison{Title: "Tokyo stays", Basis: "night", Category: "stay", Options: []agenttools.Option{
		{Name: "Harbour", Tradeoff: "Near the station", Availability: "available", Price: "145", Currency: "CHF", Quote: "CHF 145", Source: "https://example.org/harbour", Start: "2027-04-12", End: "2027-04-14"},
		{Name: "Orchard", Tradeoff: "Longer walk", Availability: "available", Price: amount, Currency: "CHF", Quote: "CHF " + amount, Source: "https://example.org/orchard", Start: "2027-04-12", End: "2027-04-14"},
	}}
}

func comparisonReply(c agenttools.Comparison) string {
	b, _ := json.Marshal(c)
	return "Compare these hotels.\nhttps://example.org/harbour\nhttps://example.org/orchard\nSHORTLIST " + string(b)
}

func TestComparisonEvidence(t *testing.T) {
	response := comparisonReply(stayList("110"))
	cases := []struct {
		input string
		valid bool
	}{
		{response, true}, {strings.Replace(response, "CHF 110", "CHF 101", 1), false},
		{strings.Replace(response, "CHF 110", "USD 110", 1), false},
		{strings.Replace(response, "example.org/orchard", "other.example.org/", 1), false},
		{strings.Replace(response, "Orchard", "harbour", 1), false},
		{strings.Replace(response, "2027-04-12", "2027-02-30", 1), false},
		{response + "\n{}", false},
	}
	for _, tc := range cases {
		body, c := splitComparison(tc.input)
		if (c != nil) != tc.valid || strings.Contains(body, "SHORTLIST") || !strings.HasPrefix(body, "Compare") {
			t.Error(tc.input)
		}
	}
}

func (f workspaceFixture) compareHotels(topic, task, amount string, at time.Time) {
	f.t.Helper()
	j := f.send(topic, "Compare prices for Tokyo hotels again")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", TaskID: task, Detail: "Compare Tokyo stays for April 12 to 14 in CHF per night"}}
	f.complete(j, "I’ll check.")
	run := f.run(f.t, at, true)
	if !run.research || run.topic != topic {
		f.t.Fatal("incorrect comparison topic")
	}
	c := stayList(amount)
	if amount == "110" {
		c.Title = "Another title for the same hotels"
	}
	f.complete(run, comparisonReply(c))
}

func (f workspaceFixture) board(topic string) Shortlist {
	f.t.Helper()
	for _, b := range f.snapshot().Shortlists {
		if b.Topic == topic {
			return b
		}
	}
	f.t.Fatal("no shortlist")
	return Shortlist{}
}

func checkShortlists(f workspaceFixture) {
	f = projectFixture(f)
	t := f.t
	topic := newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Hotel fixture"}, nil)
	now := time.Now().Add(2 * time.Minute)
	f.compareHotels(topic, "", "155", now)
	a := f.board(topic)
	if len(a.Options) != 2 || a.Options[0].Report.Name != "Harbour" || a.Options[0].Report.Price != "145" {
		t.Fatal(a)
	}
	for _, m := range f.history(topic) {
		if strings.Contains(m.Body, "SHORTLIST") {
			t.Fatal("unparsed shortlist exposed")
		}
	}
	pick := WorkChange{Action: "select_option", Target: a.Options[0].ID, Rev: a.Rev, CommandID: newID()}
	f.do(pick, nil)
	f.do(pick, nil)
	f.do(WorkChange{Action: "dismiss_option", Target: a.Options[1].ID, Rev: a.Rev}, ErrWorkChanged)
	f.compareHotels(topic, "", "110", now.Add(time.Minute))
	b := f.board(topic)
	if b.ID != a.ID || b.Rev != a.Rev+2 || b.Options[0].State != "selected" || b.Options[1].Report.Price != "110" || len(b.Options[1].History) != 1 || b.Options[1].History[0].Price != "155" {
		t.Fatal("selection or history lost", b)
	}
	f.do(WorkChange{Action: "dismiss_option", Target: b.Options[1].ID, Rev: b.Rev}, nil)
	f.compareHotels(topic, "", "105", now.Add(2*time.Minute))
	b = f.board(topic)
	if b.Options[1].State != "dismissed" {
		t.Fatal("restored dismissed option")
	}
	option := b.Options[1]
	reason := WorkChange{Action: "choice_feedback", Target: option.ID, Rev: option.FeedbackRev, Status: "reason", Answer: "Too far from the station"}
	f.do(reason, nil)
	f.do(reason, ErrWorkChanged)
	ask := func(want int) {
		t.Helper()
		topicJob := f.send(topic, "Why did we dismiss that hotel?")
		f.store.Process(f.ctx, topicJob, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Lookup(turn.SnapshotQuery{Source: "context/decisions", Query: "Too far from the station"})
			// Another option near the station can be the closest entry once
			// the reason is withdrawn. The reason itself must be gone.
			found := 0
			for _, hit := range page.Hits {
				if strings.Contains(hit.Excerpt, "Too far from the station") {
					found++
				}
			}
			if err != nil || found != want {
				t.Fatal("decision feedback", page, err)
			}
			return turn.Answer{Final: "Checked."}, nil
		}, nil)
	}
	ask(1)
	f.do(WorkChange{Action: "restore_option", Target: b.Options[1].ID, Rev: b.Rev}, nil)
	ask(0)
	f.do(reason, ErrWorkChanged)
	f.do(WorkChange{Action: "select_option", Target: b.Options[1].ID, Rev: b.Rev + 1}, nil)
	if c := f.board(topic); c.Options[0].Report.Name != "Orchard" || c.Options[1].State != "open" {
		t.Fatal("selection not exclusive")
	}
	task := newID()
	f.do(WorkChange{CommandID: task, Action: "create_task", Target: topic, Title: "Choisir où dormir"}, nil)
	j := f.send(topic, "Compare Lakeside CHF 120 and Central CHF 140.")
	c := agenttools.Comparison{Title: "Alternate hotels", Category: "stay", Basis: "night", Options: []agenttools.Option{
		{Name: "Lakeside", Price: "120", Currency: "CHF", Quote: "CHF 120", Tradeoff: "Lakefront", Availability: "unknown"},
		{Name: "Central", Price: "140", Currency: "CHF", Quote: "CHF 140", Tradeoff: "In town", Availability: "unknown"},
	}}
	j.proposals = []agenttools.Proposal{{Tool: "save_shortlist", TaskID: task, List: &c}}
	f.complete(j, "Here are both.")
	var count int
	for _, v := range f.snapshot().Shortlists {
		if v.Topic == topic {
			count++
			if v.Title == c.Title {
				f.do(WorkChange{Action: "select_option", Target: v.Options[0].ID, Rev: v.Rev}, nil)
				if f.latestChoice(topic).Tasks != 1 {
					f.t.Fatal("linked owner comparison did not resolve task")
				}
			}
		}
	}
	if count != 2 {
		t.Fatal("missing owner options")
	}

}

func checkResearchFeedback(f workspaceFixture) {
	f = projectFixture(f)
	t := f.t
	topic, other := newID(), newID()
	f.do(WorkChange{Action: "create_topic", CommandID: topic, Title: "Research feedback"}, nil)
	f.do(WorkChange{Action: "create_topic", CommandID: other, Title: "Independent project"}, nil)
	now := time.Now().Add(time.Minute)
	f.compareHotels(topic, "", "150", now)
	f.compareHotels(topic, "", "130", now.Add(time.Minute))
	results := func(w *Workspace) []ResearchRating {
		var picked []ResearchRating
		for _, r := range w.ResearchRatings {
			if r.Topic == topic {
				picked = append(picked, r)
			}
		}
		if len(picked) != 2 {
			t.Fatal("two delivered reports expected", len(picked))
		}
		return picked
	}
	pair := results(f.snapshot())
	one := WorkChange{Action: "rate_research", Target: pair[0].ID, Status: "dismissed", CommandID: newID()}
	f.do(one, nil)
	if results(f.do(one, nil))[0].Brief {
		t.Fatal("replayed rating counted twice")
	}
	f.do(WorkChange{Action: "rate_research", Target: pair[0].ID, Status: "helpful"}, ErrWorkChanged)
	pair = results(f.do(WorkChange{Action: "rate_research", Target: pair[1].ID, Status: "dismissed"}, nil))
	if !pair[0].Brief {
		t.Fatal("two low-value results were ignored")
	}
	ask := func(id string) string {
		j := f.send(id, "Any useful next steps?")
		text := j.history[0].Body
		f.complete(j, "We can review options.")
		return text
	}
	if !strings.Contains(ask(topic), `"preferBrief":true`) || strings.Contains(ask(other), `"researchFeedback"`) {
		t.Fatal("wrong feedback scope")
	}
	blocker := f.send(topic, "Still waiting for the room capacity.")
	blocker.proposals = []agenttools.Proposal{{Tool: "update_topic", Target: topic, Blocker: "Need room capacity"}}
	f.complete(blocker, "Added the blocker.")
	f.do(WorkChange{Action: "initiative", Title: "Proactive"}, nil)
	if err := f.store.connectorChange(f.ctx, func(tx pgx.Tx) (bool, error) {
		w, err := readWorkspace(f.ctx, tx)
		if err != nil {
			return false, err
		}
		return true, f.store.reviewOne(f.ctx, tx, w, topic, now, false)
	}); err != nil {
		t.Fatal(err)
	}
	review := f.run(t, now.Add(2*time.Minute), true)
	if review.reviewID == "" || review.topic != topic {
		t.Fatal("expected an automatic review")
	}
	f.complete(review, "Check the room capacity.")
	var held bool
	if err := f.store.db.QueryRow(f.ctx, `SELECT EXISTS(SELECT FROM chat_schedule_runs s JOIN notice_decisions n ON n.source_id=s.id
        WHERE s.turn_id=$1 AND s.outcome='deferred' AND n.reason='research_brief')`, review.id).Scan(&held); err != nil || !held {
		t.Fatal("optional review did not move to brief", err)
	}
	if err := f.store.morningBrief(f.ctx, now.Add(26*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var sourceTopic, sourceText string
	if err := f.store.db.QueryRow(f.ctx, `SELECT x.topic_id::text,x.body
		FROM chat_schedule_runs s JOIN owner_evidence x ON x.source='notice/'||s.id
		WHERE x.kind='alerts' AND s.turn_id=$1`, review.id).Scan(&sourceTopic, &sourceText); err != nil ||
		sourceTopic != topic || !strings.Contains(sourceText, "room capacity") {
		t.Fatal("deferred review lost its original topic or message", err)
	}
	f.do(WorkChange{Action: "initiative", Title: "Balanced"}, nil)
	board := f.board(topic)
	f.do(WorkChange{Action: "select_option", Target: board.Options[0].ID, Rev: board.Rev}, nil)
	why := f.send(topic, "What supported that hotel suggestion?")
	f.store.Process(f.ctx, why, "", func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		page, err := r.Lookup(turn.SnapshotQuery{Source: "context/recommendations", Query: "Harbour"})
		if err != nil || len(page.Hits) != 2 || page.Hits[0].Status != "selected" || page.Hits[1].Status != "superseded" ||
			!strings.Contains(page.Hits[0].Excerpt, "Near the station") {
			t.Fatal("lost recommendation history", page.Hits, err)
		}
		return turn.Answer{Final: "Harbour was near the station."}, nil
	}, nil)
	if results(f.snapshot())[0].Brief || !strings.Contains(ask(topic), `"chosen":1`) {
		t.Fatal("selected result was ignored")
	}
	changed := results(f.do(WorkChange{Action: "rate_research", Target: pair[0].ID, Rev: pair[0].Rev, Status: "reset"}, nil))
	if changed[0].Rating != "" || changed[0].Rev <= pair[0].Rev {
		t.Fatal("reset lost revision")
	}
}
