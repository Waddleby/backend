package chat

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/integration"
)

type (
	Prompt         = integration.Prompt
	PromptDecision = integration.PromptDecision
	PromptOutcome  = integration.PromptOutcome
)

var (
	ErrPromptInvalid = integration.ErrPromptInvalid
	ErrPromptChanged = integration.ErrPromptChanged
	ErrPromptGone    = integration.ErrPromptGone
)

// Prompts is the one list of what waits for the owner. Partial means that the
// gateway did not answer, so its approvals are missing rather than settled.
type Prompts struct {
	Items   []Prompt `json:"items"`
	Partial bool     `json:"partial,omitzero"`
}

// Approvals is the gateway, which holds them. This store holds the questions.
type Approvals interface {
	Prompts(context.Context) ([]Prompt, error)
	Prompt(context.Context, string) (Prompt, error)
	Decide(context.Context, []PromptDecision) ([]PromptOutcome, error)
}

// ListPrompts joins both engines for a page that already read its requests.
func (s *Store) ListPrompts(ctx context.Context, w *Workspace) *Prompts {
	out := &Prompts{Items: []Prompt{}}
	if w != nil {
		out.Items = append(out.Items, asPrompts(w.Requests)...)
	}
	if s.Approvals == nil {
		return out
	}
	approvals, err := s.Approvals.Prompts(ctx)
	out.Partial = err != nil
	out.Items = append(out.Items, approvals...)
	return out
}

// Prompt reads one prompt. Only an approval has more to show than the list.
func (s *Store) Prompt(ctx context.Context, id string) (Page, error) {
	p := Page{Mode: ProtocolMode, Messages: []Message{}}
	var found []Request
	err := s.db.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),(SELECT jsonb_agg(`+requestCard+`) FROM chat_requests r WHERE r.id=$1)`, id).Scan(&p.ChatID, &found)
	if err != nil {
		return Page{}, err
	}
	if len(found) == 1 {
		p.Prompt = new(found[0].prompt())
		return p, nil
	}
	if s.Approvals == nil {
		return Page{}, ErrPromptGone
	}
	v, err := s.Approvals.Prompt(ctx, id)
	if err != nil {
		return Page{}, err
	}
	p.Prompt = &v
	return p, nil
}

type promptCommand struct {
	ID        string           `json:"commandId"`
	Decisions []PromptDecision `json:"decisions"`
}

func (c promptCommand) valid() bool {
	if !ValidID(c.ID) || len(c.Decisions) < 1 || len(c.Decisions) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, d := range c.Decisions {
		if !ValidID(d.ID) || seen[d.ID] || d.Text != nil && (strings.TrimSpace(*d.Text) == "" || len(*d.Text) > 8192 || strings.ContainsRune(*d.Text, 0)) {
			return false
		}
		seen[d.ID] = true
		switch d.Action {
		case "answer":
			if d.Text == nil && len(d.Selections) == 0 || len(c.Decisions) > 1 {
				return false
			}
		case "approve":
			if d.Selections != nil {
				return false
			}
		case "decline", "dismiss", "again":
			if d.Text != nil || d.Selections != nil || d.Action != "decline" && len(c.Decisions) > 1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// DecidePrompts passes a decision to the engine that owns the prompt. The
// receipt is written before an approval leaves for the gateway, so a repeated
// command finds out what happened and never runs anything again. A receipt is
// never deleted, because another attempt of the same command may be under way.
func (s *Store) DecidePrompts(ctx context.Context, data []byte) ([]PromptOutcome, error) {
	var c promptCommand
	if json.Unmarshal(data, &c, json.RejectUnknownMembers(true)) != nil || !c.valid() {
		return nil, ErrPromptInvalid
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(encoded)
	var outcomes, saved []PromptOutcome
	var repeated, local bool
	err = s.withClock(ctx, "work", func(tx pgx.Tx) error {
		var existing []byte
		err := tx.QueryRow(ctx, "SELECT digest,outcomes FROM prompt_receipts WHERE id=$1", c.ID).Scan(&existing, &saved)
		switch {
		case err == nil && !bytes.Equal(existing, digest[:]):
			return ErrConflict
		case err == nil:
			repeated = true
			outcomes, err = c.settled(ctx, tx, saved)
			return err
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if outcomes, err = c.answer(ctx, tx); err != nil {
			return err
		}
		local = outcomes != nil
		for _, o := range outcomes {
			// The request keeps the owner's words. A second copy would outlive it.
			saved = append(saved, PromptOutcome{ID: o.ID, State: o.State})
		}
		if _, err := tx.Exec(ctx, "INSERT INTO prompt_receipts(id,digest,outcomes) VALUES($1,$2,$3)", c.ID, digest[:], saved); err != nil {
			return err
		}
		if local {
			return publishWork(ctx, tx)
		}
		return nil
	})
	if errors.Is(err, ErrWorkInvalid) {
		return nil, ErrPromptInvalid
	}
	if errors.Is(err, ErrWorkChanged) || errors.Is(err, ErrWorkBusy) {
		return nil, ErrPromptChanged
	}
	if err != nil {
		return nil, err
	}
	if local {
		s.changes.notify()
	}
	if outcomes != nil {
		return outcomes, nil
	}
	return s.decideApprovals(ctx, c, saved, repeated)
}

// settled is what the receipt already knows for every decision, or nothing if
// the gateway still has to be asked.
func (c promptCommand) settled(ctx context.Context, tx pgx.Tx, saved []PromptOutcome) ([]PromptOutcome, error) {
	if len(saved) < len(c.Decisions) {
		return nil, nil
	}
	var found []Request
	if err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+requestCard+`) FROM chat_requests r WHERE r.id=$1`, saved[0].ID).Scan(&found); err != nil {
		return nil, err
	}
	if len(found) == 1 {
		saved[0].Result = found[0].prompt().Result
	}
	return saved, nil
}

// answer settles a question of this store. Nothing means that it has none of
// these prompts.
func (c promptCommand) answer(ctx context.Context, tx pgx.Tx) ([]PromptOutcome, error) {
	ids := make([]string, 0, len(c.Decisions))
	for _, d := range c.Decisions {
		ids = append(ids, d.ID)
	}
	var tools []string
	if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(proposal->>'tool'),'{}') FROM chat_requests WHERE id=ANY($1::uuid[])", ids).Scan(&tools); err != nil {
		return nil, err
	}
	d := c.Decisions[0]
	if len(tools) == 0 {
		if d.Action == "answer" {
			return nil, ErrPromptInvalid
		}
		return nil, nil
	}
	if len(c.Decisions) != 1 {
		return nil, ErrPromptInvalid
	}
	change := WorkChange{Action: d.Action, Target: d.ID, Selections: d.Selections}
	if d.Text != nil {
		change.Answer = *d.Text
	}
	switch {
	case tools[0] == agenttools.CodingRequest && d.Action == "dismiss":
		change.Action = "decline"
	case tools[0] == "ask_feedback" && (d.Action == "answer" || d.Action == "decline"):
	default:
		return nil, ErrPromptInvalid
	}
	if err := change.resolve(ctx, tx); err != nil {
		return nil, err
	}
	var found []Request
	if err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+requestCard+`) FROM chat_requests r WHERE r.id=$1`, d.ID).Scan(&found); err != nil {
		return nil, err
	}
	if len(found) != 1 {
		return nil, ErrPromptChanged
	}
	p := found[0].prompt()
	return []PromptOutcome{{ID: p.ID, State: p.State, Result: p.Result}}, nil
}

func (s *Store) decideApprovals(ctx context.Context, c promptCommand, saved []PromptOutcome, repeated bool) ([]PromptOutcome, error) {
	if s.Approvals == nil {
		return nil, ErrPromptInvalid
	}
	// Asking again runs nothing, and the gateway answers a second time with the
	// same new request.
	action := c.Decisions[0].Action
	if repeated && action != "again" && action != "dismiss" {
		out, open, err := s.approvalStates(ctx, c, saved)
		if err != nil || !open {
			return out, err
		}
		// Every one is still pending, so the first attempt never arrived.
	}
	out, err := s.Approvals.Decide(ctx, c.Decisions)
	if err == nil {
		s.keepOutcomes(ctx, c.ID, out)
		return out, nil
	}
	if repeated && action == "dismiss" && errors.Is(err, ErrPromptChanged) {
		return []PromptOutcome{{ID: c.Decisions[0].ID, State: "expired", Result: "Removed"}}, nil
	}
	if repeated && errors.Is(err, ErrPromptChanged) {
		// The first attempt arrived after all, between the two calls.
		if out, open, e := s.approvalStates(ctx, c, saved); e == nil && !open {
			return out, nil
		}
	}
	return nil, err
}

// approvalStates reads what became of a command whose reply was lost. Open is
// true if all of it still waits. What it learns for certain is kept, because
// the gateway forgets an approval soon after it is settled.
func (s *Store) approvalStates(ctx context.Context, c promptCommand, saved []PromptOutcome) ([]PromptOutcome, bool, error) {
	items, err := s.Approvals.Prompts(ctx)
	if err != nil {
		return nil, false, err
	}
	known := map[string]PromptOutcome{}
	for _, p := range items {
		known[p.ID] = PromptOutcome{ID: p.ID, State: p.State, Result: p.Result}
	}
	for _, o := range saved {
		known[o.ID] = o
	}
	var out, certain []PromptOutcome
	open := true
	for _, d := range c.Decisions {
		o, ok := known[d.ID]
		if !ok {
			o = PromptOutcome{ID: d.ID, State: "unknown", Result: "Nobody can tell anymore whether this ran. Check before you ask again."}
		}
		open = open && o.State == "pending"
		out = append(out, o)
		if ok && o.State != "pending" && o.State != "running" {
			certain = append(certain, o)
		}
	}
	if len(certain) > len(saved) {
		s.keepOutcomes(ctx, c.ID, certain)
	}
	return out, open, nil
}

// keepOutcomes adds to a receipt and never takes from it. The owner may be
// gone by now. What happened must still be kept.
func (s *Store) keepOutcomes(ctx context.Context, id string, outcomes []PromptOutcome) {
	if _, err := s.db.Exec(context.WithoutCancel(ctx), "UPDATE prompt_receipts SET outcomes=$2 WHERE id=$1 AND coalesce(jsonb_array_length(outcomes),0)<$3", id, outcomes, len(outcomes)); err != nil {
		s.Metrics.Warn("prompts", err)
	}
}

func asPrompts(requests []Request) []Prompt {
	var out []Prompt
	for _, r := range requests {
		out = append(out, r.prompt())
	}
	return out
}

// earlierApproval is a decision from before approvals moved to the gateway.
// Migration 168 wrote it. It is never pending and only says what happened.
const earlierApproval = "earlier_approval"

func (r Request) prompt() Prompt {
	p := Prompt{ID: r.ID, Version: 1, Topic: r.Topic, Message: r.Message, Task: r.Task, Title: r.Proposal.Detail, Result: r.Answer, Continuation: r.Continuation,
		State: map[string]string{"pending": "pending", "answered": "done", "approved": "done", "declined": "declined", "cancelled": "expired"}[r.State]}
	switch r.Proposal.Tool {
	case agenttools.CodingRequest:
		p.Kind, p.Symbol, p.Questions = integration.PromptElsewhere, "terminal", []agenttools.CodingQuestion{}
		if c := r.Coding; c != nil {
			p.Thread = c.Thread
			p.Questions = append(p.Questions, c.Questions...)
			if c.Thread != nil {
				p.Title, p.Line = c.Thread.Title, c.Thread.Project
			}
			p.Result = map[string]string{"resolved": "Answered in T3 Code", "expired": "Expired in T3 Code", "cancelled": "No longer waiting"}[c.Outcome]
		}
		switch {
		case p.State == "pending":
			p.Result = ""
		case p.State == "declined":
			p.Result = "Dismissed here"
		case p.Result == "":
			p.Result = "No longer waiting"
		}
	case earlierApproval:
		p.Kind, p.Title, p.Line, p.Account, p.Result = integration.PromptApproval, r.Proposal.Title, r.Proposal.Detail, r.Proposal.Destination, r.Proposal.Goal
		p.State = cmp.Or(r.Proposal.Status, p.State)
	default:
		p.Kind, p.Question = integration.PromptQuestion, r.question()
		switch p.State {
		case "declined":
			p.Result = "Declined"
		case "expired":
			p.Result = "No longer needed"
		}
	}
	p.Title = cmp.Or(strings.TrimSpace(p.Title), "Question")
	return p
}

// choiceLabel is the limit in the contract. The model gets 80 characters. The
// weekly question puts a number and the name of the account before a summary.
const choiceLabel = 200

func (r Request) question() *integration.Question {
	q := &integration.Question{Mode: "text", Input: r.Proposal.Input}
	if len(r.Proposal.Choices) == 0 {
		return q
	}
	q.Mode = "single"
	if r.Proposal.Multiple != nil && *r.Proposal.Multiple {
		q.Mode = "multiple"
	}
	for i, label := range r.Proposal.Choices {
		q.Options = append(q.Options, integration.QuestionOption{ID: strconv.Itoa(i + 1), Label: clipRunes(label, choiceLabel)})
	}
	if len(r.Selections) > 0 {
		q.Selected = r.Selections
		_, q.Note, _ = strings.Cut(r.Answer, "\n")
	}
	return q
}
