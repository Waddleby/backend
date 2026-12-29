package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/turn"
)

func (c *Service) ServeReviewReturns(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	clean := time.NewTicker(time.Minute)
	defer clean.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-clean.C:
			if c.journal != nil {
				if err := c.journal.ClearReviews(ctx); err != nil && ctx.Err() == nil {
					// A worker restart must not tear down provider sessions.
					c.Metrics.Transport("journal")
				}
			}
		case <-tick.C:
			c.returnReviews(ctx)
		}
	}
}
func (c *Service) returnReviews(ctx context.Context) {
	if c.Resume == nil {
		return
	}
	c.endRevoked(ctx)
	c.mu.Lock()
	c.prune()
	batches := map[string][]integration.ToolApproval{}
	waiting, news := map[string]bool{}, map[string]bool{}
	for _, v := range c.reviews {
		if v.origin == "" || v.returned || v.creating {
			continue
		}
		if v.reserving || v.State == "running" || v.State == "submitting" {
			// The rest of the same decision follows within a minute.
			waiting[v.origin] = true
			continue
		}
		// Pip said so itself when it withdrew one. An open one is no news, and
		// an expired one offers to ask again without another message.
		if v.State != "pending" && v.Progress != "withdrawn" && (v.State != "expired" || !v.renewable()) {
			news[v.origin] = true
		}
		batches[v.origin] = append(batches[v.origin], v.receipt())
	}
	c.mu.Unlock()
	for origin, batch := range batches {
		if waiting[origin] {
			continue
		}
		if !news[origin] {
			continue
		}
		slices.SortFunc(batch, func(a, b integration.ToolApproval) int { return strings.Compare(a.ID, b.ID) })
		done, err := c.Resume(ctx, batch[0].Topic, origin, batch)
		if err != nil && ctx.Err() == nil {
			c.Metrics.Transport("resume")
		}
		if err == nil && done {
			c.mu.Lock()
			for _, r := range batch {
				if v := c.reviews[r.ID]; v != nil && r.State != "pending" {
					v.returned = true
				}
			}
			c.mu.Unlock()
		}
	}
}

func (c *Service) blockResume(origin string) {
	if origin == "" {
		return
	}
	if c.incomplete == nil {
		c.incomplete = map[string]bool{}
	}
	c.incomplete[origin] = true
}

// family is the owner message that everything goes back to.
func (v *review) family() string { return cmp.Or(v.Root, v.origin) }

func (c *Service) family(origin string) string {
	for _, v := range c.reviews {
		if v.origin == origin {
			return v.family()
		}
	}
	return origin
}

// about is the subject of a change or, for something new, who gets it.
func about(q turn.ToolQuery) string {
	var to struct {
		To string `json:"to"`
	}
	if s := subject(q); s != "" || json.Unmarshal([]byte(q.Arguments), &to) != nil {
		return s
	}
	return strings.ToLower(to.To)
}

// Access is limited to the accounts whose grants were reviewed. The
// continuation cannot repeat a write or change account to avoid a denial.
func (c *Service) resumeAllowed(scope turn.Scope, q turn.ToolQuery, r rule, rev string) bool {
	if c.incomplete[scope.Resume] {
		return false
	}
	matched := false
	root := c.family(scope.Resume)
	for _, item := range c.reviews {
		if item.topic != scope.Topic || item.Progress == "withdrawn" {
			continue
		}
		if item.origin != scope.Resume {
			// Another follow-up of the same request may have asked for this.
			if !r.Read && item.family() == root && item.Query.Account == q.Account && item.Query.Tool == q.Tool && (item.Query == q || about(q) != "" && about(q) == about(item.Query)) {
				return false
			}
			continue
		}
		// What still waits neither allows nor forbids the rest. It only must
		// not be asked for a second time.
		open := item.State == "pending"
		if item.State != "completed" && !open {
			return false
		}
		if item.Query.Account == q.Account {
			if !r.Read && item.Query.Tool == q.Tool {
				return false
			}
			if item.Query == q {
				return false
			}
			if rev != item.rev {
				return false
			}
			matched = matched || !open
		}
	}
	return matched && (r.Read || scope.Depth < 3)
}
