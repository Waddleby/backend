package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// renewable reports whether the owner can ask for the same again. A step
// belongs to its workflow, and an account that changed keeps no arguments.
func (v *review) renewable() bool {
	return !v.Workflow && v.Query.Arguments != "" &&
		(v.State == "expired" && v.Progress == "" || v.State == "changed" && !slices.Contains([]string{"refused", "repeated", "uncertain"}, v.Progress))
}

// order is the place of a request among the actions of one decision.
func (v *review) order() time.Time { return cmp.Or(v.Order, v.Asked) }

// same is a digest of what a request does. The order of its fields, empty ones
// and space around a value make no difference.
func same(q turn.ToolQuery) string {
	var args map[string]any
	if json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return digest(q.Account + "\n" + q.Tool + "\n" + q.Arguments)
	}
	plain, _ := json.Marshal(trimmed(args), json.Deterministic(true))
	return digest(q.Account + "\n" + q.Tool + "\n" + string(plain))
}

func trimmed(value any) any {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = trimmed(x)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, x := range v {
			if x = trimmed(x); x != nil && x != "" {
				out[k] = x
			}
		}
		return out
	}
	return value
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
		// The mark already counts here. Without the journal it is found again
		// after a restart.
		_ = c.rewrite(ctx, v.State, v)
	}
}

// dismiss forgets an ended request before its day is over. The text goes first.
// If that fails, the owner hears it and the card stays.
func (c *Service) dismiss(ctx context.Context, id string) (integration.PromptOutcome, error) {
	c.mu.Lock()
	v := c.reviews[id]
	if v == nil || v.reserving || v.State != "expired" && v.State != "changed" {
		c.mu.Unlock()
		return integration.PromptOutcome{}, integration.ErrPromptChanged
	}
	v.reserving = true
	ended := *v
	c.mu.Unlock()
	err := c.retire(ctx, ended)
	if errors.Is(err, settings.ErrConflict) {
		err = c.forgotten(ctx, id)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v.reserving = false
	if err != nil {
		return integration.PromptOutcome{}, err
	}
	// A group without all of its answers still starts nothing else.
	c.blockResume(v.origin)
	delete(c.reviews, id)
	c.reviewChanged()
	return integration.PromptOutcome{ID: id, State: promptStates[ended.State], Result: "Removed"}, nil
}

// forgotten confirms that the journal has no text of a request anymore. That is
// so if an earlier removal arrived and only its reply was lost.
func (c *Service) forgotten(ctx context.Context, id string) error {
	rows, err := c.journal.LoadReviews(ctx)
	if err == nil && slices.ContainsFunc(rows, func(r integration.ReviewRecord) bool { return r.ID == id && r.State != "replaced" }) {
		err = settings.ErrConflict
	}
	return err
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
	if why := c.crowded(old.origin); why != "" {
		c.mu.Unlock()
		return integration.PromptOutcome{ID: id, State: promptStates[old.State], Result: why + " Decide on some of them first."}, nil
	}
	old.reserving = true
	scope, q, state := turn.Scope{Topic: old.topic, Origin: old.origin}, old.Query, promptStates[old.State]
	// Only the turn that wrote the text could find this one.
	q.Elsewhere = slices.ContainsFunc(old.Warnings, func(w integration.PromptWarning) bool { return w.Code == warnElsewhere })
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
	// A second one of the old request would lead to the same new one.
	_ = c.retire(ctx, ended)
	return integration.PromptOutcome{ID: id, State: state, Next: made.ID}, nil
}

// retire blanks an ended request in the journal. The caller does not hold c.mu
// and takes it out of c.reviews. After a failure the request would come back
// with a restart until its day is over.
func (c *Service) retire(ctx context.Context, v review) error {
	from := v.State
	v.State, v.Expires = "replaced", v.Settled
	return c.rewrite(ctx, from, v)
}

// rewrite saves an ended request again. Its new state decides what is kept.
func (c *Service) rewrite(ctx context.Context, from string, v review) error {
	if c.journal == nil {
		return nil
	}
	// The worker may not have noticed the deadline yet.
	err := c.journal.ClearReviews(ctx)
	if err == nil {
		err = c.record(ctx, from, &v)
	}
	if err != nil {
		c.Metrics.Transport("journal")
	}
	return err
}
