package inference

import (
	"encoding/json/v2"
	"slices"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Hold keeps changes back once the owner has written something that the model
// has not read. Plain reads still run.
func (p *PlanSession) Hold() { p.s.hold = true }

// requested remembers a request that now waits for the owner.
func (s *session) requested(out string) {
	var reply struct{ State, ReviewID string }
	if json.Unmarshal([]byte(out), &reply, json.MatchCaseInsensitiveNames(true)) == nil && reply.State == "pending" && reply.ReviewID != "" && !slices.Contains(s.requests, reply.ReviewID) {
		s.requests = append(s.requests, reply.ReviewID)
	}
}

// Steer continues with newer input. What the turn has read stays, also for the
// check of public searches. What it wanted to change was decided without the
// input, so it goes. It returns the names of those tools and the requests of
// this turn that still wait for the owner. owner is empty for a report.
func (p *PlanSession) Steer(owner string) (dropped, waiting []string) {
	s := p.s
	for _, a := range s.proposals {
		if !slices.Contains(dropped, a.Tool) {
			dropped = append(dropped, a.Tool)
		}
	}
	for _, id := range s.requests {
		// The owner may have decided meanwhile.
		out, err := s.invoke(turn.ToolQuery{Action: "mcp_result", Tool: id})
		var now struct {
			State string `json:"state"`
		}
		if err == nil && json.Unmarshal([]byte(out), &now) == nil && now.State == "pending" {
			waiting = append(waiting, id)
		}
	}
	s.requests = waiting
	s.proposals = []agenttools.Proposal{}
	s.asked, s.settled, s.reviewedAll, s.notesReviewed = false, "", false, nil
	s.hold, s.calls, s.lookUps = false, nil, 0
	if owner != "" {
		s.scope.prior = append(s.scope.prior, s.scope.owner)
		s.scope.owner = owner
	}
	return dropped, waiting
}
