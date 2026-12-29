package plan

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/turn"
)

// refusal is a failure from before the request left, so no turn has run.
type refusal struct {
	error
	problem turn.Problem
}

func (e refusal) Is(target error) bool { return target == turn.ErrProvider }
func (e refusal) As(target any) bool {
	return describe(target, turn.ProviderError{Problem: e.problem})
}

func signedOut(text string) error { return refusal{errors.New(text), turn.SignedOut} }

// lost is a connection that broke while the provider may have been working.
type lost string

func (e lost) Error() string        { return string(e) }
func (e lost) Is(target error) bool { return target == turn.ErrLost }

func describe(target any, e turn.ProviderError) bool {
	p, ok := target.(**turn.ProviderError)
	if ok {
		*p = &e
	}
	return ok
}

// unsent separates a server that was never reached from a lost response.
func unsent(err error) bool {
	op, ok := errors.AsType[*net.OpError](err)
	return ok && op.Op == "dial"
}

func (e *providerFailure) As(target any) bool {
	return describe(target, turn.ProviderError{Problem: e.problem(), Until: e.until})
}

// problem follows the codes in OpenAI's guide for plan usage. Its list is open,
// so the HTTP status decides about a code that is missing here. The limit can be the
// plan's or the one the owner set for this app. The code does not say which.
// https://developers.openai.com/siwc/token-sharing-open-source/errors-and-recovery
func (e *providerFailure) problem() turn.Problem {
	if e.param == "model" || strings.HasPrefix(e.code, "model_") {
		return turn.NoModel
	}
	switch e.code {
	case "subscription_sharing_usage_limit_exceeded", "usage_limit_reached", "insufficient_quota":
		return turn.PlanLimit
	case "subscription_sharing_user_not_eligible":
		return turn.Refused
	case "subscription_sharing_invalid_user", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
		return turn.SignedOut
	case "rate_limit_exceeded":
		return turn.RateLimit
	case "unsupported_parameter", "subscription_sharing_unsupported_capability", "subscription_sharing_route_not_supported":
		// The role settings ask for something this plan does not have.
		return turn.NoModel
	case "incomplete", "context_length_exceeded", "invalid_prompt", "invalid_request_error":
		return turn.BadRequest
	}
	switch {
	case strings.Contains(e.code, "policy"):
		// A refused prompt, whatever the status.
		return turn.BadRequest
	case e.status == http.StatusUnauthorized:
		return turn.SignedOut
	case e.status == http.StatusForbidden:
		// A policy or region block. Signing in again would not help.
		return turn.Refused
	case e.status == http.StatusPaymentRequired:
		return turn.PlanLimit
	case e.status == http.StatusTooManyRequests:
		return turn.RateLimit
	case e.status == http.StatusBadRequest || e.status == http.StatusRequestEntityTooLarge || e.status == http.StatusUnprocessableEntity:
		// Only these can be about the content of one request.
		return turn.BadRequest
	}
	return turn.Outage
}

// The guide promises no reset time. Use one if the provider sends it anyway.
func (p problem) until(header http.Header, now time.Time) time.Time {
	if at, ok := p.ResetsAt.(float64); ok && at > 0 && at < 1<<40 {
		return time.Unix(int64(at), 0)
	}
	if in, ok := p.ResetsIn.(float64); ok && in > 0 && in < 1<<30 {
		return now.Add(time.Duration(in) * time.Second)
	}
	if ms, err := strconv.Atoi(header.Get("Retry-After-Ms")); err == nil && ms > 0 && ms < 1<<40 {
		return now.Add(time.Duration(ms) * time.Millisecond)
	}
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 && seconds < 1<<30 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if at, err := http.ParseTime(raw); err == nil {
		return at
	}
	return time.Time{}
}
