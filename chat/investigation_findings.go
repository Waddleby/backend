package chat

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// No model-supplied address, provider operation, account or resource key.
type suggestedDraft struct {
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body"`
}

func (j *Job) origin(item wakeItem) connector.Evidence {
	return connector.Evidence{Source: item.connector, Account: item.account, Resource: item.Resource, Version: item.version}
}

func (j *Job) validDecision(item wakeItem, d decision) bool {
	if state, _, _ := d.outcome(false); state == "failed" {
		return false
	}
	if d.Challenge != "" && (d.Challenge != "conflicting_records" || j.stage != turn.Route || d.Decision != "investigate") {
		return false
	}
	if j.stage != "" && (d.Evidence != "" || d.Reply != "") {
		return false
	}
	if d.Worker != "" {
		target, ok := j.routes[d.Worker]
		if !ok || target.Topic != d.Topic || d.Decision != "forward" || d.Finding != "" || d.Draft != nil || j.critical || d.Historical || d.Urgency != "" || len(d.Summary) > 1024 {
			return false
		}
	}
	switch d.Decision {
	case "investigate":
		if j.stage != turn.Route || d.Historical {
			return false
		}
	case "remember":
		if j.stage == "" || d.Historical || item.Resource == "" {
			return false
		}
	case "forward":
		if j.stage == "" || d.Historical || d.Worker == "" && (j.targets[d.Topic] == 0 || d.Topic == j.topic) || len(d.Summary) > 1024 {
			return false
		}
	}
	if d.Finding == "" {
		// A draft or citation without an evidence set is never actionable.
		return len(d.Citations) == 0 && d.Draft == nil
	}
	if j.stage != turn.Investigate || j.investigation == nil || d.Historical || d.Decision == "remember" ||
		item.Resource == "" || item.version == "" || len(d.Citations) < 1 || len(d.Citations) > 6 {
		return false
	}
	switch d.Finding {
	case "conflict", "opportunity", "update", "uncertain", "resolved":
	default:
		return false
	}
	seen := map[connector.Evidence]bool{j.origin(item): true}
	for _, h := range d.Citations {
		e, ok := j.investigation.offered[h]
		if !ok || seen[e] {
			return false
		}
		seen[e] = true
	}
	p := d.Draft
	if p == nil {
		return true
	}
	if d.Finding == "uncertain" || d.Finding == "resolved" || (d.Decision != "notify" && d.Decision != "background") ||
		(p.Target != "origin" && !slices.Contains(d.Citations, p.Target)) || len(p.Body) > 1024 ||
		!agenttools.Text(strings.ReplaceAll(p.Body, "\n", " "), 1024) || strings.Contains(p.Body, "://") {
		return false
	}
	switch p.Kind {
	case "reply":
		return agenttools.Text(p.Subject, 160) && !strings.Contains(p.Subject, "://")
	case "comment":
		return p.Subject == ""
	}
	return false
}

// Stable across arrival order and which side triggered the investigation.
// Revisions and membership are checked separately from the identity.
func (j *Job) evidenceSet(item wakeItem, d decision) (string, []connector.Evidence) {
	members := []connector.Evidence{j.origin(item)}
	for _, h := range d.Citations {
		members = append(members, j.investigation.offered[h])
	}
	slices.SortFunc(members, func(a, b connector.Evidence) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Account, b.Account), cmp.Compare(a.Resource, b.Resource))
	})
	h := sha256.New()
	for _, e := range members {
		// Source, account and resource have already passed connector validation.
		for _, key := range []string{e.Source, e.Account, e.Resource} {
			h.Write([]byte(key))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil)), members
}

// The optional comparator never supplies hints to the model. Binding its
// generation catches third observations such as a new cancellation.
type comparison struct {
	reference, state, thread string
	generation               int64
	exact                    bool
}

func (j *Job) compareSources(ctx context.Context, tx pgx.Tx, members []connector.Evidence) (comparison, error) {
	var c comparison
	first := j.events[0] // An investigation covers one account.
	if first.connector != "google" {
		return c, nil
	}
	for _, e := range members {
		if e.Source != "google" || e.Account != first.account {
			continue
		}
		_, r, ok := j.investigation.resource(e)
		if !ok {
			return c, ErrWorkChanged
		}
		if r.Thread != "" && len(members) == 2 {
			c.thread = r.Thread
		}
		if r.Booking != nil {
			if c.reference != "" && r.Booking.Reference != c.reference {
				// Unrelated explicit references cannot qualify as
				// a single unkeyed email even with a thread ID.
				return comparison{state: "ambiguous", thread: c.thread}, nil
			}
			c.reference = r.Booking.Reference
		}
	}
	if c.reference == "" {
		return c, nil
	}
	err := tx.QueryRow(ctx, `SELECT generation,state,members @> $3::jsonb AND members <@ $3::jsonb
		FROM booking_findings WHERE account=$1 AND reference=$2 AND mode<>'off'`,
		first.account, c.reference, members).Scan(&c.generation, &c.state, &c.exact)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	if err == nil && c.generation != j.investigation.generations[c.reference] {
		// A third record (e.g. a cancellation) can invalidate the
		// investigation without changing either original member.
		return c, ErrWorkChanged
	}
	return c, err
}

// recordFinding runs under the existing clock lock. Never let a late
// investigation supersede a newer finding or post the same result twice.
func (j *Job) recordFinding(ctx context.Context, tx pgx.Tx, item wakeItem, d decision) (*reviewDraft, string, error) {
	key, members := j.evidenceSet(item, d)
	c, err := j.compareSources(ctx, tx, members)
	if errors.Is(err, ErrWorkChanged) {
		return nil, "superseded", nil
	}
	if err != nil {
		return nil, "", err
	}
	var revision int64
	var duplicate bool
	err = tx.QueryRow(ctx, `SELECT revision,members=$2::jsonb AND generation=$3 AND reference=$4
		FROM event_findings WHERE identity=$1 ORDER BY revision DESC LIMIT 1`,
		key, members, c.generation, c.reference).Scan(&revision, &duplicate)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", err
	}
	if duplicate {
		return nil, "duplicate_finding", nil
	}
	var stale string
	err = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		_, err := inner.Exec(ctx, `INSERT INTO event_findings(event_id,identity,revision,kind,members,reference,generation,comparator,thread)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, item.ID, key, revision+1, d.Finding, members, c.reference, c.generation, c.state, c.thread)
		if err != nil {
			return err
		}
		if err = inner.QueryRow(ctx, "SELECT reason FROM finding_status WHERE event_id=$1", item.ID).Scan(&stale); err != nil {
			return err
		}
		if stale != "" {
			return ErrWorkChanged
		}
		return nil
	})
	if errors.Is(err, ErrWorkChanged) {
		return nil, stale, nil
	}
	if err != nil {
		return nil, "", err
	}
	if _, err = retireStale(ctx, tx); err != nil {
		return nil, "", err
	}
	return j.reviewDraft(item, d, members, c), "", nil
}

// A draft waiting for the morning brief has no approval ID or digest. The
// normal write gate must still accept it at delivery, approval and claim.
type reviewDraft struct {
	Proposal agenttools.Proposal `json:"proposal"`
	Account  string              `json:"account"`
	Version  string              `json:"version"`
	Binding  connector.Binding   `json:"binding"`
}

func (j *Job) reviewDraft(item wakeItem, d decision, members []connector.Evidence, c comparison) *reviewDraft {
	p := d.Draft
	if p == nil {
		return nil
	}
	to := j.origin(item)
	if p.Target != "origin" {
		to = j.investigation.offered[p.Target]
	}
	a, r, ok := j.investigation.resource(to)
	if !ok {
		return nil
	}
	write := agenttools.Proposal{Tool: "connector_write", Integration: a.ID, Title: p.Subject, Detail: p.Body}
	draft := &reviewDraft{Account: a.User, Binding: connector.Binding{Investigation: item.ID}}
	switch p.Kind {
	case "reply":
		if a.ID != "google" || len(members) != 2 || !strings.HasPrefix(r.ID, "mail:") {
			return nil
		}
		for _, e := range members {
			if e != to && (e.Source != "google" || e.Account != a.User || !strings.HasPrefix(e.Resource, "calendar:")) {
				return nil
			}
		}
		if c.reference != "" {
			// Keep an incomplete or withdrawn reservation local. A matching
			// reference must cover the entire current occurrence.
			if c.state != "conflict" || !c.exact {
				return nil
			}
			draft.Binding.Reference = c.reference
			draft.Binding.Generation = c.generation
		} else if c.thread == "" || c.state != "" {
			return nil
		}
		draft.Binding.Thread = c.thread
		draft.Binding.Evidence = members
		sender, _, ok := strings.Cut(r.State, " · ")
		if !ok || !agenttools.Mailbox(sender) {
			return nil
		}
		write.Operation, write.Destination = "create_email", sender
	case "comment":
		if !r.Writable {
			return nil
		}
		for _, e := range members {
			switch e.Source {
			case "github", "linear", "notion":
			default:
				return nil
			}
			if e != to {
				draft.Binding.Evidence = append(draft.Binding.Evidence, e)
			}
		}
		// stageWrite adds the exact target to the evidence list.
		draft.Version = r.Version
		write.Operation, write.Destination = "create_comment", r.ID
	default:
		return nil
	}
	if !slices.Contains(a.Operations, write.Operation) || !write.Valid() {
		return nil
	}
	draft.Proposal = write
	return draft
}

// A changing account or permission can prevent review. Preserve the useful
// notification in that case without publishing a broken approval card.
func (d *reviewDraft) stage(ctx context.Context, tx pgx.Tx, topic, message string, when reviewDelivery) (bool, error) {
	err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		tag, err := inner.Exec(ctx, `UPDATE connector_events SET message_id=$2 WHERE id=$1 AND stage='investigate' AND state IN ('running','deferred')`, d.Binding.Investigation, message)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return stageReview(ctx, inner, topic, message, d.Proposal, d.Account, d.Version, when, d.Binding)
	})
	if errors.Is(err, ErrWorkChanged) || errors.Is(err, ErrWorkInvalid) {
		return false, nil
	}
	return err == nil, err
}
