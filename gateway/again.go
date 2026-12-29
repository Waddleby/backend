package gateway

import (
	"context"
	"encoding/json/v2"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/turn"
)

// renewable reports whether the owner can ask for the same again. A step
// belongs to its workflow, and an account that changed keeps no arguments.
func (v *review) renewable() bool {
	return !v.Workflow && v.Query.Arguments != "" &&
		(v.State == "expired" && v.Progress == "" || v.State == "changed" && v.Progress != "refused")
}

// askAgain makes a new request with the arguments of an ended one. It takes
// the way of any other request, so the permission, the card, the deadline and
// what it is compared with are those of now. It approves nothing.
func (c *Service) askAgain(ctx context.Context, id string) (integration.PromptOutcome, error) {
	c.mu.Lock()
	c.prune()
	old := c.reviews[id]
	for _, v := range c.reviews {
		if v.Replaces == id && !v.creating {
			c.mu.Unlock()
			return integration.PromptOutcome{ID: id, State: "expired", Next: v.ID}, nil
		}
	}
	if old == nil || old.reserving || !old.renewable() {
		c.mu.Unlock()
		return integration.PromptOutcome{}, integration.ErrPromptChanged
	}
	old.reserving = true
	scope, q, state := turn.Scope{Topic: old.topic, Origin: old.origin}, old.Query, promptStates[old.State]
	c.mu.Unlock()
	text, err := c.invoke(ctx, scope, q, id)
	var made struct {
		State string `json:"state"`
		ID    string `json:"reviewId"`
	}
	if err == nil {
		// Anything else than a new request is an answer for a model.
		_ = json.Unmarshal([]byte(text), &made)
	}
	c.mu.Lock()
	old.reserving = false
	if made.State != "pending" || c.reviews[made.ID] == nil {
		defer c.mu.Unlock()
		why := "This is not possible anymore. Ask Pip what changed."
		switch gatewayOutcome(ctx, err) {
		case "policy":
			why = "Pip is not allowed to do this right now. Check the account in Settings."
		case "timeout", "unavailable", "rate", "canceled":
			why = "Couldn’t reach " + old.Provider + ". Try again."
		}
		return integration.PromptOutcome{ID: id, State: state, Result: why}, nil
	}
	ended := *old
	delete(c.reviews, id)
	c.reviewChanged()
	c.mu.Unlock()
	c.retire(ctx, ended)
	return integration.PromptOutcome{ID: id, State: state, Next: made.ID}, nil
}

// retire blanks an ended request in the journal. The caller already took it
// out of c.reviews and does not hold c.mu. If it fails, the request comes back
// after a restart until its day is over.
func (c *Service) retire(ctx context.Context, v review) {
	if c.journal == nil {
		return
	}
	from := v.State
	v.State, v.Expires = "replaced", v.Settled
	// The worker may not have noticed the deadline yet.
	err := c.journal.ClearReviews(ctx)
	if err == nil {
		err = c.record(ctx, from, &v)
	}
	if err != nil {
		c.Metrics.Transport("journal")
	}
}
