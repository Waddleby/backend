package inference

import (
	"encoding/json/v2"
	"errors"
	"sync"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// maxCalls is how many tool calls one message of the owner is worth. A reply
// that may take longer gets more, as long as what it read still fits.
func (s *session) maxCalls() int {
	if s.patient && s.readBytes < 500<<10 {
		return 40
	}
	return 12
}

// callLimit ends a turn that goes on asking for tools after it was refused. A
// patient one gets no tools anymore before that, see Exhausted.
func (s *session) callLimit() int {
	if s.patient {
		return 200
	}
	return 24
}

// Exhausted is true once every further call would be refused.
func (p *PlanSession) Exhausted() bool { return len(p.s.calls) >= p.s.maxCalls() }

// During an update an older worker or gateway refuses a call that runs ahead,
// at once and without a reason. It then runs alone in its place.
const refusedWithin = 2 * time.Second

// Ahead starts the reads of one step together: connected accounts and quick web
// questions. Every call is still handled in its order afterwards and finds its
// result there. The gateway decides what a read is, so a change never runs
// here. Wait joins them.
func (p *PlanSession) Ahead(calls []Call) (wait func()) {
	s := p.s
	var group sync.WaitGroup
	var start []func()
	early, answers := map[turn.ToolQuery]func() (string, error){}, map[string]func() (turn.Answer, error){}
	// A read waits for the one that many places before it, so they start in
	// their order and a change never waits for a later read.
	var reads []chan struct{}
	accounts := map[string][]chan struct{}{}
	for _, c := range calls[:min(len(calls), max(0, s.maxCalls()-len(s.calls)))] {
		switch c.Tool {
		case "call_mcp_tool":
			var q turn.ToolQuery
			if s.invoke == nil || !s.interactive || json.Unmarshal(c.Args, &q, json.RejectUnknownMembers(true)) != nil || q.Action != "" || q.Ahead {
				continue
			}
			q.Action = c.Tool
			if early[q] != nil {
				continue
			}
			var out string
			var err error
			done := make(chan struct{})
			before := []chan struct{}{nthLast(reads, turn.ReadsAhead), nthLast(accounts[q.Account], turn.ReadsPerAccount)}
			reads, accounts[q.Account] = append(reads, done), append(accounts[q.Account], done)
			early[q] = func() (string, error) { <-done; return out, err }
			start = append(start, func() {
				defer close(done)
				for _, earlier := range before {
					if earlier != nil {
						<-earlier
					}
				}
				ahead := q
				ahead.Ahead = true
				began := time.Now()
				out, err = s.invoke(ahead)
				if _, known := errors.AsType[turn.GatewayFailure](err); err != nil && !known && time.Since(began) < refusedWithin {
					err = turn.OutOfTurn
				}
			})
		case "look_up":
			var arg struct {
				Question string `json:"question"`
			}
			// The same checks follow in quickAnswer. The model wrote all
			// questions of a step before it saw any result of that step.
			if json.Unmarshal(c.Args, &arg) != nil || answers[arg.Question] != nil || !s.canLookUp() || !agenttools.PublicBrief(arg.Question) ||
				s.lookUps+len(answers) >= maxLookUps || s.privateBrief(arg.Question) {
				continue
			}
			ask := s.lookUp
			question := "Today is " + s.localNow().Format("Monday, 2 January 2006") + ". " + arg.Question
			var out turn.Answer
			var err error
			done := make(chan struct{})
			answers[arg.Question] = func() (turn.Answer, error) { <-done; return out, err }
			start = append(start, func() {
				defer close(done)
				out, err = ask(question)
			})
		}
	}
	if len(start) < 2 {
		return func() {}
	}
	s.early, s.earlyAnswers = early, answers
	for _, read := range start {
		group.Go(read)
	}
	return func() {
		group.Wait()
		s.early, s.earlyAnswers = nil, nil
	}
}

func nthLast(list []chan struct{}, n int) chan struct{} {
	if len(list) < n {
		return nil
	}
	return list[len(list)-n]
}

// connected runs one request to a connected account, or takes its early result.
// While something newer from the owner waits, only reads go through.
func (s *session) connected(q turn.ToolQuery) (string, error) {
	key := q
	key.Elsewhere = false // Only an approval needs it.
	if result := s.early[key]; result != nil {
		delete(s.early, key)
		if out, err := result(); !errors.Is(err, turn.OutOfTurn) {
			return out, err
		}
	}
	if s.hold && q.Action == turn.Withdraw {
		return "", turn.OutOfTurn
	}
	q.Ahead = s.hold && q.Action == "call_mcp_tool"
	out, err := s.invoke(q)
	if err == nil && q.Action == "call_mcp_tool" {
		s.requested(out)
	}
	return out, err
}
