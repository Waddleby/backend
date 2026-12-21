package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/settings"
)

type reviewChoice struct {
	ID     string  `json:"id"`
	Action string  `json:"action"`
	Text   *string `json:"text,omitempty"`
}
type reviewOutcome struct {
	ID    string `json:"id"`
	State string `json:"state"`
}
type reviewBatch struct {
	State    string          `json:"state"`
	Outcomes []reviewOutcome `json:"outcomes"`
}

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
	if field == "" || text == "" || strings.TrimSpace(text) == "" {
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
		_, err = discord.Draft(link.client.Account(), encoded)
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

func (c *Service) reserve(ctx context.Context, id string, choices []reviewChoice) ([]*review, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	anchor := c.reviews[id]
	if anchor == nil || len(choices) == 0 || len(choices) > 64 {
		return nil, settings.ErrConflict
	}
	seen := map[string]bool{}
	var batch []*review
	for _, choice := range choices {
		v := c.reviews[choice.ID]
		if v == nil || v.creating || v.reserving || seen[v.ID] || v.State != "pending" || v.topic != anchor.topic || v.origin != anchor.origin || v != anchor && anchor.origin == "" {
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
		case "deny":
			if choice.Text != nil {
				return nil, errDenied
			}
			next.State = "denied"
			next.Expires = time.Now().UTC().Truncate(time.Second).Add(10 * time.Minute)
		default:
			return nil, errDenied
		}
		batch = append(batch, &next)
	}
	if !seen[id] {
		return nil, errDenied
	}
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
		return nil, err
	}
	for _, v := range batch {
		c.reviews[v.ID] = v
	}
	c.reviewChanged()
	return batch, nil
}

func (c *Service) decideBatch(ctx context.Context, id string, choices []reviewChoice) (reviewBatch, error) {
	out := reviewBatch{State: "settled"}
	batch, err := c.reserve(ctx, id, choices)
	if err != nil {
		return out, err
	}
	for _, v := range batch {
		state := "denied"
		if v.State == "running" {
			state = c.dispatchReview(ctx, v)
		}
		c.Metrics.Review(state)
		out.Outcomes = append(out.Outcomes, reviewOutcome{v.ID, state})
	}
	return out, nil
}

// Call with c.mu held. A workflow always asks, including for a read
// that would normally run immediately. permitted verifies the read policy.
func (c *Service) reviewAccess(v *review) (target, policy, rule, bool) {
	t, p, err := c.lookup(v.Query.Account)
	r, ok := permitted(t, p, v.Query, false)
	return t, p, r, err == nil && v.rev == p.Rev && ok && (r.Mode == "ask" || v.Workflow) && time.Now().Before(v.Expires)
}

func (c *Service) dispatchReview(ctx context.Context, v *review) string {
	c.mu.Lock()
	t, p, r, ok := c.reviewAccess(v)
	ready := ok && ctx.Err() == nil && c.validWorkflowSources(v.topic, v.sources)
	var err error
	c.mu.Unlock()
	var result string
	if ready {
		deadline, cancel := context.WithDeadline(ctx, v.Expires)
		defer cancel()
		if t.Service == "discord" {
			timer := c.Metrics.Provider(t.Service, false)
			result, err = c.executeDiscord(deadline, t, p, v.Query, v)
			timer.Finish(gatewayOutcome(deadline, err))
		} else {
			result, err = c.executeVersion(deadline, t, p, r, v.Query, v.etag)
		}
	}
	c.mu.Lock()
	finished := *v
	switch {
	case !ready:
		finished.State = "expired"
	case errors.Is(err, errEventChanged):
		finished.State = "changed"
	case err != nil:
		finished.State = "unconfirmed"
	default:
		finished.State = "completed"
		finished.result = result
		if (t.Service == "calendar" || t.Service == "tasks") && r.Read {
			c.rememberEvents(v.topic, p, v.Query, result)
		}
	}
	finished.Expires = time.Now().UTC().Truncate(time.Second).Add(10 * time.Minute)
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

func (c *Service) decide(ctx context.Context, in gatewayEdit) (string, error) {
	batch, err := c.decideBatch(ctx, in.ID, []reviewChoice{{ID: in.ID, Action: in.Action}})
	if err != nil {
		return "", err
	}
	state := batch.Outcomes[0].State
	if state == "expired" {
		return "", settings.ErrConflict
	}
	return state, nil
}
