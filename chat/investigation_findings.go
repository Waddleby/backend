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
func (j *Job) recordFinding(ctx context.Context, tx pgx.Tx, item wakeItem, d decision) (string, error) {
	key, members := j.evidenceSet(item, d)
	c, err := j.compareSources(ctx, tx, members)
	if errors.Is(err, ErrWorkChanged) {
		return "superseded", nil
	}
	if err != nil {
		return "", err
	}
	var revision int64
	var duplicate bool
	err = tx.QueryRow(ctx, `SELECT revision,members=$2::jsonb AND generation=$3 AND reference=$4
		FROM event_findings WHERE identity=$1 ORDER BY revision DESC LIMIT 1`,
		key, members, c.generation, c.reference).Scan(&revision, &duplicate)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if duplicate {
		return "duplicate_finding", nil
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
		return stale, nil
	}
	if err != nil {
		return "", err
	}
	return "", nil
}
