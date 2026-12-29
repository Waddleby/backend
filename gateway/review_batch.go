package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func editableField(service, tool string) string {
	switch service + "/" + tool {
	case "gmail/create_draft", "gmail/update_draft", "gmail/send_message", "gmail/reply":
		return "body"
	case "slack/slack_send_message", "discord/send_message":
		return "text"
	}
	return ""
}

// The owner may replace only the text of a supported message, in the same
// operation that approves it. Never accept addresses, threads or tool names.
func (c *Service) editText(v *review, text string) error {
	field := editableField(v.Service, v.Query.Tool)
	// Only what the card offered, and never with a character the owner cannot see.
	if field == "" || strings.TrimSpace(text) == "" || integration.Visible(text) != text || c.details(v).Edit == nil {
		return errDenied
	}
	var args map[string]string
	if json.Unmarshal([]byte(v.Query.Arguments), &args) != nil || args[field] == "" {
		return errDenied
	}
	args[field] = text
	encoded, err := encode(args)
	if err != nil || len(encoded) > 8192 {
		return errDenied
	}
	switch v.Service {
	case "gmail":
		_, err = parseGoogle(v.Service, v.Query.Tool, encoded)
	case "slack":
		_, err = slackArgs(v.Query.Tool, encoded)
	case "discord":
		link := c.discordLinks[v.Query.Account]
		if link == nil {
			return errDenied
		}
		_, err = discord.Draft(link.client, encoded)
	}
	if err != nil {
		return err
	}
	v.Query.Arguments = encoded
	return nil
}

// Results never enter the durable journal. After restart a pending action
// derived from those results needs a fresh decision rather than blind reuse.
// Empty responses are valid when the original source is still available.
func (c *Service) validWorkflowSources(topic string, sources map[string]string) bool {
	for id, origin := range sources {
		v := c.reviews[id]
		if v == nil || v.restored || !v.Workflow || v.topic != topic || v.origin != origin || v.State != "completed" || !time.Now().Before(v.Expires) {
			return false
		}
		_, p, e := c.lookup(v.Query.Account)
		if e != nil || p.Rev != v.rev {
			return false
		}
	}
	return true
}

// reserve checks every decision before the first one runs. All of them belong
// to one group.
func (c *Service) reserve(ctx context.Context, choices []integration.PromptDecision) ([]*review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	if len(choices) == 0 || len(choices) > 64 {
		return nil, errDenied
	}
	anchor := c.reviews[choices[0].ID]
	if anchor == nil {
		return nil, settings.ErrConflict
	}
	seen := map[string]bool{}
	var batch []*review
	for _, choice := range choices {
		v := c.reviews[choice.ID]
		if seen[choice.ID] || choice.Selections != nil || v != nil && (v.topic != anchor.topic || v.origin != anchor.origin || v != anchor && anchor.origin == "") {
			return nil, errDenied
		}
		if v == nil || v.creating || v.reserving || v.State != "pending" {
			return nil, settings.ErrConflict
		}
		seen[v.ID] = true
		next := *v
		switch choice.Action {
		case "approve":
			if !c.validWorkflowSources(v.topic, v.sources) {
				return nil, settings.ErrConflict
			}
			if choice.Text != nil && c.editText(&next, *choice.Text) != nil {
				return nil, errDenied
			}
			next.State = "running"
		case "decline":
			if choice.Text != nil {
				return nil, errDenied
			}
			next.State = "denied"
			next.settle()
		default:
			return nil, errDenied
		}
		batch = append(batch, &next)
	}
	if err := c.commit(ctx, batch); err != nil {
		return nil, err
	}
	return batch, nil
}

// commit replaces pending reviews once the journal has moved all of them out
// of pending. Whoever comes second gets a conflict. Call with c.mu held.
func (c *Service) commit(ctx context.Context, batch []*review) error {
	// Keep the old snapshots visible but prevent duplicate decisions. The
	// worker conditionally transitions the entire batch before dispatch.
	for _, v := range batch {
		c.reviews[v.ID].reserving = true
	}
	c.mu.Unlock()
	err := c.record(ctx, "pending", batch...)
	c.mu.Lock()
	for _, v := range batch {
		if old := c.reviews[v.ID]; old != nil {
			old.reserving = false
		} else if err == nil {
			// A stopped workflow cannot be reconstructed from a stale reply.
			err = settings.ErrConflict
		}
	}
	if err != nil {
		return err
	}
	for _, v := range batch {
		c.reviews[v.ID] = v
	}
	c.reviewChanged()
	return nil
}

// withdraw takes back a request that Pip made in this conversation and the
// owner has not decided yet. It never runs or approves anything. Call with
// c.mu held.
func (c *Service) withdraw(ctx context.Context, scope turn.Scope, id string) (string, error) {
	v := c.reviews[id]
	if scope.ReadOnly || scope.Scheduled || scope.Topic == "" || scope.Resume != "" || scope.StepRevision != "" ||
		v == nil || v.creating || v.Workflow || v.topic != scope.Topic {
		return "", errDenied
	}
	next := *v
	// An older gateway reads this as declined.
	next.State, next.Progress = "denied", "withdrawn"
	next.settle()
	err := settings.ErrConflict
	if v.State == "pending" && !v.reserving {
		err = c.commit(ctx, []*review{&next})
	}
	if errors.Is(err, settings.ErrConflict) {
		state := "decided"
		if now := c.reviews[id]; now != nil && now.State != "pending" {
			state = now.told()
		}
		return encode(map[string]string{"state": state, "error": "Not withdrawn. The owner decided first, or it expired. Report this state."})
	}
	if err != nil {
		return "", err
	}
	c.Metrics.Review(next.told())
	return encode(map[string]string{"state": next.told(), "reviewId": id})
}

// told is the state as Pip hears it.
func (v *review) told() string {
	if v.Progress == "withdrawn" || v.Progress == "refused" {
		return v.Progress
	}
	return v.State
}

// invitation names what an answer to an invitation is about. One calendar has
// several names, so only the account and the event count.
func invitation(q turn.ToolQuery) string {
	var args struct {
		Event string `json:"eventId"`
	}
	if q.Tool != "respond_to_event" && q.Tool != proposeTime || json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return ""
	}
	return q.Account + "/" + args.Event
}

// settle keeps the outcome readable for a few minutes, or for a day if the
// owner can ask for the same again.
func (v *review) settle() {
	v.Settled = time.Now().UTC().Truncate(time.Second)
	v.Expires = v.Settled.Add(10 * time.Minute)
	if v.renewable() {
		v.Expires = v.Settled.Add(aDay)
	}
}

// Call with c.mu held. A workflow always asks, including for a read
// that would normally run immediately. permitted verifies the read policy.
func (c *Service) reviewAccess(v *review) (target, policy, rule, bool) {
	return v.access(c.lookup)
}

func (v *review) access(lookup func(string) (target, policy, error)) (target, policy, rule, bool) {
	t, p, err := lookup(v.Query.Account)
	r, ok := permitted(t, p, v.Query, false)
	return t, p, r, err == nil && v.rev == p.Rev && ok && (r.Mode == "ask" || v.Workflow) && time.Now().Before(v.Expires)
}

// dispatchReview runs one approved request, or settles it without running it
// if skip says why.
func (c *Service) dispatchReview(ctx context.Context, v *review, skip string) string {
	allowed := func() (target, policy, rule, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		t, p, r, ok := c.reviewAccess(v)
		return t, p, r, ok && ctx.Err() == nil && c.validWorkflowSources(v.topic, v.sources)
	}
	deadline, cancel := context.WithDeadline(ctx, v.Expires)
	defer cancel()
	t, p, r, ready := allowed()
	var etag, changes, result string
	var err, unchecked error
	if skip == "" && ready {
		if etag, changes, unchecked = c.recheck(deadline, t, p, v); changes == "" && unchecked == nil {
			// Looking took a moment. Only what is allowed now counts.
			t, p, r, ready = allowed()
		}
	}
	switch {
	case skip != "" || !ready || changes != "" || unchecked != nil:
	case t.Service == "discord":
		timer := c.Metrics.Provider(t.Service, false)
		result, err = c.executeDiscord(deadline, t, p, v.Query, v)
		timer.Finish(gatewayOutcome(deadline, err))
	default:
		result, err = c.executeVersion(deadline, t, p, r, v.Query, etag)
	}
	c.mu.Lock()
	finished := *v
	switch {
	case skip != "":
		finished.State, finished.Progress = "changed", skip
	case (!ready || unchecked != nil) && ctx.Err() != nil:
		finished.State, finished.Progress = "changed", "interrupted"
	case !ready:
		finished.State = "expired"
		if time.Now().Before(v.Expires) {
			finished.Progress = "access"
		}
	case unchecked != nil:
		finished.State, finished.Progress = "changed", "unchecked"
	case changes != "":
		finished.State, finished.Changes = "changed", changes
	case errors.Is(err, errEventChanged):
		finished.State = "changed"
	case errors.Is(err, errNotSent):
		finished.State, finished.Progress = "changed", "refused"
	case err != nil:
		finished.State = "unconfirmed"
	default:
		finished.State = "completed"
		finished.finish(t, result)
		if (t.Service == "calendar" || t.Service == "tasks") && r.Read {
			c.rememberEvents(v.topic, p, v.Query, result)
		}
	}
	finished.settle()
	c.mu.Unlock()
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if err := c.record(save, "running", &finished); err != nil {
		finished.State = "unconfirmed"
		finished.result = ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	*v = finished
	c.reviewChanged()
	return v.State
}
