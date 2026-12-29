package turn

import (
	"errors"
	"time"
)

// Problem says why the provider gave no answer. All but BadRequest concern
// every turn, whatever its content.
type Problem string

const (
	PlanLimit Problem = "limit"
	SignedOut Problem = "sign_in"
	NoModel   Problem = "model"
	// Refused is a block of the account, workspace or region.
	Refused    Problem = "refused"
	Outage     Problem = "outage"
	RateLimit  Problem = "rate"
	BadRequest Problem = "request"
	// NoAgent is found by the worker. No agent took the turn.
	NoAgent Problem = "agent"
)

func (p Problem) Valid() bool {
	switch p {
	case PlanLimit, SignedOut, NoModel, Refused, Outage, RateLimit, BadRequest, NoAgent:
		return true
	}
	return false
}

// ProviderError is a failure that the provider reported, or one from before
// the request left. No answer can still arrive.
type ProviderError struct {
	Problem Problem
	// Until is when the provider said to come back, if it did.
	Until time.Time
}

func (e *ProviderError) Error() string        { return "model provider: " + string(e.Problem) }
func (e *ProviderError) Is(target error) bool { return target == ErrProvider }

// CallPause is the longest wait that the provider can ask for before a request
// from a call goes out again. The caller hears nothing meanwhile.
const CallPause = 2 * time.Second

// ErrLost means the connection broke after the request left. The provider may
// have worked on it.
var ErrLost = errors.New("model outcome unknown")

// ErrAgentGone means that the agent disappeared in the middle of a turn, such as
// during an update. What it had done by then is unknown.
var ErrAgentGone = errors.New("agent stopped responding")

// ErrNoAgent joins ErrBusy when nothing listens for turns at all.
var ErrNoAgent = errors.New("no agent is running")

// Trouble returns what keeps every turn from an answer. A failure that belongs
// to a single request, or whose outcome is unknown, is not one.
func Trouble(err error) (ProviderError, bool) {
	if e, ok := errors.AsType[*ProviderError](err); ok {
		return *e, e.Problem != BadRequest
	}
	switch {
	case errors.Is(err, ErrNoAgent):
		return ProviderError{Problem: NoAgent}, true
	case errors.Is(err, ErrOverloaded):
		// An agent that names no problem.
		return ProviderError{Problem: RateLimit}, true
	case errors.Is(err, ErrProvider):
		// An agent from before this distinction.
		return ProviderError{Problem: Outage}, true
	}
	return ProviderError{}, false
}
