package chat

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

type issueMatch struct{ key, owner, version string }

var issueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]{0,29}-[1-9][0-9]*\b`)

// Require one distinct explicit key. A title mentioning several issues
// isn't enough evidence to pick a destination for a comment.
func referencedIssue(title string) string {
	var key string
	for {
		match := issueKey.FindStringIndex(title)
		if match == nil {
			return key
		}
		next := title[match[0]:match[1]]
		if key != "" && next != key {
			return ""
		}
		key = next
		title = title[match[1]:]
	}
}

func linkEvidence(ctx context.Context, tx pgx.Tx, source string, items []wakeItem) error {
	var accounts []connector.Account
	if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'user',account,'resources',resources) ORDER BY id),'[]') FROM connector_accounts WHERE id IN ('github','linear','notion') AND seen_at>now()-interval '60 seconds'`).Scan(&accounts); err != nil {
		return err
	}
	return matchEvidence(accounts, source, items)
}

func matchEvidence(accounts []connector.Account, source string, items []wakeItem) error {
	// Match only the current resource's summary. Event text also
	// contains the repository name, which can itself look like an issue.
	current := make(map[string]connector.Resource)
	for _, a := range accounts {
		if a.ID == source {
			for _, r := range a.Resources {
				current[r.ID] = r
			}
		}
	}
	// Index only keys in this batch. The first match in account and resource
	// order wins, even if a later resource references the same issue.
	wanted := make(map[string][]int)
	for i := range items {
		item := &items[i]
		origin, ok := current[item.Resource]
		if !ok || origin.Version != item.version {
			continue
		}
		key := item.Resource
		if source != "linear" {
			key = referencedIssue(origin.State)
		}
		if key != "" {
			wanted[key] = append(wanted[key], i)
		}
	}
	for _, a := range accounts {
		if (source == "linear") == (a.ID == "linear") {
			continue
		}
		seen := make(map[string]bool)
		for _, r := range a.Resources {
			if len(wanted) == 0 {
				return nil
			}
			key, label := r.ID, "Linear"
			if source == "linear" {
				key, label = referencedIssue(r.State), a.ID
			}
			if seen[key] || len(wanted[key]) == 0 {
				continue
			}
			seen[key] = true
			remaining := wanted[key][:0]
			for _, i := range wanted[key] {
				item := &items[i]
				item.cite(a, r, label)
				if item.Related == "" {
					remaining = append(remaining, i)
				}
				if source != "linear" {
					kind, _, _ := strings.Cut(r.State, " ")
					if kind == "started" || kind == "unstarted" || kind == "backlog" || kind == "triage" {
						item.match = &issueMatch{r.ID, a.User, r.Version}
					}
				}
			}
			if len(remaining) == 0 {
				delete(wanted, key)
			} else {
				wanted[key] = remaining
			}
		}
	}
	return nil
}

// An owner tap may prepare a comment, never approve it. Recheck BOTH
// principals and revisions, then consume the offer exactly once.
func (c WorkChange) draftComment(ctx context.Context, tx pgx.Tx, quiet bool) error {
	if c.Target == "" || c.Rev != 0 || c.Title != "" || c.Status != "" || c.Answer != "" || c.At != "" || c.Cooldown != "" || c.Booking != nil {
		return ErrWorkInvalid
	}
	var topic, source, resource, key, owner, version, sourceAccount, sourceRev string
	var merged bool
	err := tx.QueryRow(ctx, `SELECT e.topic_id::text,e.connector,e.resource_id,e.related_issue,l.account,e.related_version,e.account,e.resource_version,
 EXISTS(SELECT FROM jsonb_array_elements(a.resources) r WHERE r->>'id'=e.resource_id AND r->>'state' LIKE 'pull request merged · %')
  FROM connector_events e JOIN connector_accounts a ON e.connector=a.id AND e.account=a.account
 JOIN connector_accounts l ON l.id='linear' AND l.account=e.related_owner
 WHERE e.id=$1 AND e.state='delivered' AND e.connector IN ('github','notion')
 AND least(a.seen_at,l.seen_at)>now()-interval '60 seconds' AND 'create_comment'=ANY(l.operations)
 AND a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version))
 AND l.resources @> jsonb_build_array(jsonb_build_object('id',e.related_issue,'version',e.related_version,'writable',true))`, c.Target).Scan(&topic, &source, &resource, &key, &owner, &version, &sourceAccount, &sourceRev, &merged)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	origin := "GitHub " + resource
	if source == "notion" {
		origin = "Notion page " + resource
	}
	p := agenttools.Proposal{Tool: "connector_write", Integration: "linear", Destination: key, Operation: "create_comment", Detail: origin + " references " + key + ". Is any follow-up still needed here?"}
	if merged && source == "github" {
		p.Detail = origin + " was merged and references " + key + ". Can we close this issue, or is there remaining work?"
	}
	if !p.Valid() {
		return ErrWorkInvalid
	}
	mid := newID()
	if _, err = appendMessage(ctx, tx, topic, mid, "Review the proposed comment on "+key+".", nil, nil); err != nil {
		return err
	}
	if err = stageWrite(ctx, tx, topic, mid, p, owner, version, quiet, connector.Binding{Evidence: []connector.Evidence{
		{Source: source, Account: sourceAccount, Resource: resource, Version: sourceRev},
	}}); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE connector_events SET related_version=NULL WHERE id=$1", c.Target)
	return err
}
