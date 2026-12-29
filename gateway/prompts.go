package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/widget"
)

// Prompts are the approvals of this gateway, open and just settled. Arguments
// and results stay here until the owner opens one.
func (c *Service) Prompts() []integration.Prompt {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	out := []integration.Prompt{}
	lookup := c.linkLookup()
	for _, v := range c.reviews {
		if v.visible(lookup) {
			out = append(out, c.prompt(v))
		}
	}
	slices.SortFunc(out, func(a, b integration.Prompt) int {
		return cmp.Or(a.Expires.Compare(b.Expires), strings.Compare(a.ID, b.ID))
	})
	return out
}

// Prompt opens one approval. Only a pending one comes with its details.
func (c *Service) Prompt(id string) (integration.Prompt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	v := c.reviews[id]
	if v == nil || !v.visible(c.lookup) {
		return integration.Prompt{}, integration.ErrPromptGone
	}
	p := c.prompt(v)
	if p.State == "pending" {
		p.Details = c.details(v)
	}
	return p, nil
}

func (v *review) visible(lookup func(string) (target, policy, error)) bool {
	if v.creating || !integration.ValidID(v.topic) {
		return false
	}
	if v.State != "pending" {
		return true
	}
	_, _, _, ok := v.access(lookup)
	return ok
}

var promptSymbols = map[string]string{
	"gmail": "mail", "calendar": "calendar", "tasks": "tasks", "drive": "drive", "docs": "note", "sheets": "note", "slides": "note",
	"slack": "chat", "discord": "chat", "github": "pull", "linear": "issue", "notion": "note", home.ID: "home",
}

// promptHomes are where the owner can check an action nobody could confirm.
var promptHomes = map[string]string{
	"gmail": "https://mail.google.com/", "calendar": "https://calendar.google.com/", "tasks": "https://tasks.google.com/",
	"drive": "https://drive.google.com/", "docs": "https://docs.google.com/document/", "sheets": "https://docs.google.com/spreadsheets/", "slides": "https://docs.google.com/presentation/",
	"slack": "https://app.slack.com/", "discord": "https://discord.com/app", "github": "https://github.com/", "linear": "https://linear.app/", "notion": "https://www.notion.so/",
}

var promptStates = map[string]string{
	"pending": "pending", "running": "running", "submitting": "running", "completed": "done", "denied": "declined",
	"expired": "expired", "changed": "changed", "unconfirmed": "unknown",
}

func (c *Service) prompt(v *review) integration.Prompt {
	account := v.Provider
	if v.Label != "" && v.Label != v.Provider {
		account += " · " + v.Label
	}
	p := integration.Prompt{ID: v.ID, Version: 1, Kind: integration.PromptApproval, State: promptStates[v.State], Topic: v.topic, Group: v.origin, Workflow: v.Workflow,
		Symbol: promptSymbols[v.Service], Title: integration.Visible(v.Card.Title), Line: integration.Visible(v.line()), Account: integration.Visible(account)}
	if v.reserving {
		// A decision is being written down. A repeated one must not take it for open.
		p.State, p.Result = "running", "Saving your decision…"
		return p
	}
	switch p.State {
	case "pending":
		for _, w := range c.unusual(v) {
			p.Warnings = append(p.Warnings, integration.PromptWarning{Code: w.Code, Text: integration.Visible(w.Text)})
		}
		p.Expires, p.Remind = v.Expires.Truncate(time.Second), v.Remind.Truncate(time.Second)
	case "unknown":
		if home := promptHomes[cmp.Or(v.Via, v.Service)]; home != "" {
			p.Links = []widget.Link{{Kind: "web", Label: "Open " + v.Provider, URL: home, Own: true}}
		}
	}
	p.Again = v.renewable()
	p.Result = v.outcome(c.zone())
	return p
}

// line says what an approval is about in a few words.
func (v *review) line() string {
	f := v.subject()
	if f.Label == "To" {
		return "To " + f.Value
	}
	return f.Value
}

func (v *review) subject() connector.ApprovalField {
	for _, f := range v.Card.Fields {
		if slices.Contains([]string{"Meeting", "Title", "To", "Channel", "File", "Update", "Repair", "Device", "Area", "Event ID"}, f.Label) {
			f.Value = strings.Join(strings.Fields(cmp.Or(v.Subject, f.Value)), " ")
			if runes := []rune(f.Value); len(runes) > 120 {
				f.Value = string(runes[:119]) + "…"
			}
			return f
		}
	}
	return connector.ApprovalField{}
}

func (v *review) sends() bool { return v.Card.Reject == "Don’t send" }

func (v *review) outcome(zone *time.Location) string {
	word := func(sending, other string) string {
		if v.sends() {
			return sending
		}
		return other
	}
	at := func(text string) string {
		if v.Settled.IsZero() {
			return text
		}
		return text + " " + moment(v.Settled.In(zone))
	}
	switch v.Progress {
	case "repeated":
		return at("Ended") + ". You approved the same request later, and it was done."
	case "uncertain":
		return at("Ended") + ". You approved the same request later, and it may have been done. Check " + v.Provider + "."
	}
	switch promptStates[v.State] {
	case "running":
		return word("Sending…", "Working on it…")
	case "done":
		switch v.Progress {
		case "unreported":
			return at("Finished") + ", but Home Assistant reports no version yet. Check it there."
		case "started":
			return at("Started") + ". It can take a while."
		case "accepted":
			return at("Finished") + ", but Home Assistant still reports the old version. It may need a restart."
		}
		return at(word("Sent", "Done"))
	case "declined":
		if v.Progress == "withdrawn" {
			return at("Withdrawn") + word(". Nothing was sent.", ". Nothing was changed.")
		}
		return word("Not sent", "Not done")
	case "expired":
		if v.Progress == "access" {
			return at("Ended") + word(". Nothing was sent.", ". Nothing was changed.") + " The account or its permission is not the same anymore."
		}
		return at("Expired") + word(". Nothing was sent.", ". Nothing was changed.")
	case "changed":
		if v.Progress == "refused" {
			return v.Provider + " refused it. Nothing was sent. Check the account in Settings."
		}
		nothing := word("Nothing was sent.", "Nothing was changed.")
		switch v.Progress {
		case "stopped":
			return nothing + " An action before it was not done, so this one was not started."
		case "unsure":
			return nothing + " An action before it could not be confirmed, so this one was not started."
		case "interrupted":
			return nothing + " The connection ended or the time ran out before it started."
		case "unchecked":
			return nothing + " Couldn’t check in " + v.Provider + " whether this is still current."
		}
		if v.Changes != "" {
			return nothing + "\n" + integration.Visible(v.Changes)
		}
		return nothing + " It changed in the meantime."
	case "unknown":
		return word("It may have been sent.", "It may be done already.") + " Check " + v.Provider + " before you ask again."
	}
	return ""
}

func (c *Service) details(v *review) *integration.PromptDetails {
	card := v.Card
	d := &integration.PromptDetails{Fields: []integration.PromptField{}, Effect: integration.Visible(card.Effect),
		Exact:   integration.ExactCall{Account: v.Query.Account, Tool: v.Query.Tool, Arguments: integration.Visible(v.Query.Arguments)},
		Approve: integration.PromptButton{Label: integration.Visible(card.Confirm), Destructive: card.Destructive}, Decline: integration.PromptButton{Label: integration.Visible(card.Reject)}}
	// Text with a hidden character is shown but never offered for editing, so
	// the owner cannot send on what they cannot see.
	var args map[string]any
	text := ""
	if v.EditField != "" && json.Unmarshal([]byte(v.Query.Arguments), &args) == nil {
		text, _ = args[v.EditField].(string)
	}
	if found := c.unusual(v); len(found) > 0 {
		var lines []string
		for _, w := range found {
			lines = append(lines, integration.Visible(w.Text))
		}
		d.Fields = append(d.Fields, integration.PromptField{Label: integration.WarningField, Value: strings.Join(lines, "\n")})
	}
	editable := text != "" && integration.Visible(text) == text
	for _, f := range card.Fields {
		if editable && f.Label == messageField && f.Value == text {
			d.Edit = &integration.PromptField{Label: f.Label, Value: f.Value}
			continue
		}
		d.Fields = append(d.Fields, integration.PromptField{Label: integration.Visible(f.Label), Value: integration.Visible(f.Value)})
	}
	return d
}

// messageField is what presenters call the text that the owner may change.
const messageField = "Message"

// Decide settles approvals of one group. An error that is not one of the
// refusals means that nobody knows whether something ran.
func (c *Service) Decide(ctx context.Context, decisions []integration.PromptDecision) ([]integration.PromptOutcome, error) {
	ctx, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	if len(decisions) == 1 && (decisions[0].Action == "again" || decisions[0].Action == "dismiss") {
		act := c.askAgain
		if decisions[0].Action == "dismiss" {
			act = c.dismiss
		}
		out, err := act(ctx, decisions[0].ID)
		return []integration.PromptOutcome{out}, err
	}
	batch, err := c.reserve(ctx, decisions)
	switch {
	case errors.Is(err, settings.ErrConflict), errors.Is(err, integration.ErrConflict):
		return nil, integration.ErrPromptChanged
	case errors.Is(err, errDenied):
		return nil, integration.ErrPromptInvalid
	case err != nil:
		return nil, err
	}
	c.run(ctx, batch)
	c.saveRepeated(context.WithoutCancel(ctx))
	out := make([]integration.PromptOutcome, 0, len(batch))
	for _, v := range batch {
		c.mu.Lock()
		c.Metrics.Review(v.State)
		out = append(out, integration.PromptOutcome{ID: v.ID, State: promptStates[v.State], Result: v.outcome(c.zone())})
		c.mu.Unlock()
	}
	return out, nil
}

// run carries out the approved requests in the order in which Pip asked for
// them. One of them can say that another happened, so the first that does not
// get done stops the rest.
func (c *Service) run(ctx context.Context, batch []*review) {
	order := slices.DeleteFunc(slices.Clone(batch), func(v *review) bool { return v.State != "running" })
	slices.SortStableFunc(order, func(a, b *review) int { return a.order().Compare(b.order()) })
	skip := ""
	for i, v := range order {
		if skip != "" && ctx.Err() != nil {
			skip = "interrupted"
		}
		same := map[*review]*sighting{}
		for _, o := range order[i+1:] {
			if skip != "" || !o.follows(v) {
				continue
			}
			if slices.Contains([]string{"calendar", "gmail", "slack"}, v.Service) {
				same[o] = nil
			} else if before := c.untouched(ctx, o); before != nil {
				same[o] = before
			}
		}
		switch state := c.dispatchReview(ctx, v, skip); {
		case state == "completed":
			for o, before := range same {
				c.wrote(ctx, v, o, before)
			}
		case skip != "":
		case state == "unconfirmed":
			skip = "unsure"
		default:
			skip = "stopped"
		}
	}
}

func (c *Service) reviewChanged() {
	if c.ReviewChanged != nil {
		c.ReviewChanged()
	}
}

// receipt is what a follow-up turn learns about a settled approval.
func (v *review) receipt() integration.ToolApproval {
	return integration.ToolApproval{ID: v.ID, Topic: v.topic, Origin: v.origin, Label: v.Label, Title: v.Card.Title, Detail: v.line(), State: v.told()}
}

// remembered is all the journal keeps of a card once it is decided.
func (v *review) remembered() connector.ApprovalCard {
	card := connector.ApprovalCard{Title: v.Card.Title, Reject: v.Card.Reject}
	f := v.subject()
	card.Add(f.Label, f.Value)
	return card
}
