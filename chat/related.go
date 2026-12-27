package chat

import (
	"context"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

type issueMatch struct{ key string }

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
						item.match = &issueMatch{r.ID}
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
