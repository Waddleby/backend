package chat

import (
	"context"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

func checkPersonalSkills(f workspaceFixture) {
	f = projectFixture(f)
	const quote = "Summarize workshop notes"
	f.complete(f.send("", quote+" and list owners."), "Recorded.")
	j := f.send("", "Do that again for the Monday workshop.")
	j.proposals = []agenttools.Proposal{{Tool: "propose_skill", Title: "Workshop summary", Detail: "List decisions and owners.", Reference: quote}}
	f.complete(j, "Review in For You.")
	skills := f.snapshot().Skills
	if len(skills) != 1 || skills[0].State != "proposed" {
		f.t.Fatal("missing proposal", skills)
	}
	p := skills[0]
	change := WorkChange{Action: "personal_skill", Target: p.ID, Rev: p.Rev, Status: "enable", Answer: "List decisions with owners and dates."}
	f.do(change, nil)
	f.do(change, ErrWorkChanged)
	run := func(stale bool) {
		f.store.Process(f.ctx, f.send("", "Summarize the new workshop"), func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			v, err := r.Lookup(turn.SnapshotQuery{Source: "context/skill", Query: p.ID})
			if err != nil || len(v.Entities) != 1 || v.Entities[0].State != change.Answer {
				f.t.Fatal(err, v)
			}
			if stale {
				f.do(WorkChange{Action: "personal_skill", Target: p.ID, Rev: p.Rev + 1, Status: "missed"}, nil)
			}
			return turn.Answer{Final: "Summary."}, nil
		}, nil)
	}
	run(false)
	if f.snapshot().Skills[0].Uses != 1 {
		f.t.Fatal("missing committed use")
	}
	run(true)
	again, err := f.store.claim(f.ctx)
	if err != nil || again == nil || f.snapshot().Skills[0].State != "paused" {
		f.t.Fatal("used a withdrawn skill", err)
	}
	f.complete(again, "Revised.")
	f.do(WorkChange{Action: "personal_skill", Target: p.ID, Rev: p.Rev + 2, Status: "delete"}, nil)
	if len(f.snapshot().Skills) != 0 {
		f.t.Fatal("skill survived deletion")
	}
}
