package gateway

import (
	"context"
	"encoding/json/v2"
	"slices"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/turn"
)

// renewable reports whether the owner can ask for the same again. A step
// belongs to its workflow, and an account that changed keeps no arguments.
func (v *review) renewable() bool {
	return !v.Workflow && v.Query.Arguments != "" &&
		(v.State == "expired" && v.Progress == "" || v.State == "changed" && !slices.Contains([]string{"refused", "repeated", "uncertain"}, v.Progress))
}

// repeated ends the offer to ask again for what an identical, later request
// did or may have done. The mark stays on the ended request for as long as the
// owner sees it. Caller holds c.mu and saves what it returns.
func (c *Service) repeated() []*review {
	var out []*review
	for _, old := range c.reviews {
		if !old.renewable() || old.reserving || old.Same == "" {
			continue
		}
		for _, v := range c.reviews {
			// One that is on its way counts as well. It may still succeed.
			after := v.ID != old.ID && v.Same == old.Same && v.Asked.After(old.Asked)
			if !after || !slices.Contains([]string{"running", "submitting", "completed", "unconfirmed"}, v.State) {
				continue
			}
			if v.State == "completed" {
				old.Progress = "repeated"
			} else {
				old.Progress = "uncertain"
			}
			out = append(out, old)
			break
		}
	}
	return out
}

// saveRepeated writes these marks down, so that a restart does not lose them.
// The request that ran is in the journal for long enough to find them again.
func (c *Service) saveRepeated(ctx context.Context) {
	c.mu.Lock()
	var rows []review
	for _, v := range c.repeated() {
		rows = append(rows, *v)
	}
	if len(rows) > 0 {
		c.reviewChanged()
	}
	c.mu.Unlock()
	for _, v := range rows {
		c.settleEnded(ctx, v)
	}
}

// dismiss forgets an ended request before its day is over.
func (c *Service) dismiss(ctx context.Context, id string) (integration.PromptOutcome, error) {
	c.mu.Lock()
	v := c.reviews[id]
	if v == nil || v.reserving || v.State != "expired" && v.State != "changed" {
		c.mu.Unlock()
		return integration.PromptOutcome{}, integration.ErrPromptChanged
	}
	// A group without all of its answers still starts nothing else.
	c.blockResume(v.origin)
	ended := *v
	delete(c.reviews, id)
	c.reviewChanged()
	c.mu.Unlock()
	c.retire(ctx, ended)
	return integration.PromptOutcome{ID: id, State: promptStates[ended.State], Result: "Removed"}, nil
}

// askAgain makes a new request with the arguments of an ended one. It takes
// the way of any other request, so the permission, the card, the deadline and
// what it is compared with are those of now. It approves nothing.
func (c *Service) askAgain(ctx context.Context, id string) (integration.PromptOutcome, error) {
	c.saveRepeated(ctx)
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
	from := v.State
	v.State, v.Expires = "replaced", v.Settled
	c.rewrite(ctx, from, v)
}

// settleEnded blanks the arguments of an ended request that stays visible.
func (c *Service) settleEnded(ctx context.Context, v review) { c.rewrite(ctx, v.State, v) }

func (c *Service) rewrite(ctx context.Context, from string, v review) {
	if c.journal == nil {
		return
	}
	// The worker may not have noticed the deadline yet.
	err := c.journal.ClearReviews(ctx)
	if err == nil {
		err = c.record(ctx, from, &v)
	}
	if err != nil {
		c.Metrics.Transport("journal")
	}
}
