package gateway

import (
	"context"
	"encoding/json/v2"
	"time"

	"waddleby.local/waddleby/integration"
)

type reviewJournal interface {
	LoadReviews(context.Context) ([]integration.ReviewRecord, error)
	RecordReviews(context.Context, string, []integration.ReviewRecord) error
	ClearReviews(context.Context) error
}

type storedReview struct {
	Sources                       map[string]string `json:",omitempty"`
	Item                          review
	Topic, Origin, Revision, ETag string
}

func (c *Service) RestoreReviews(ctx context.Context, journal reviewJournal) error {
	rows, err := journal.LoadReviews(ctx)
	if err != nil {
		return err
	}
	c.journal = journal
	c.reviews = map[string]*review{}
	c.incomplete = nil
	for _, row := range rows {
		var record storedReview
		if err = json.Unmarshal(row.Payload, &record); err != nil {
			return err
		}
		v := &record.Item
		v.sources = record.Sources
		v.restored = row.State == "completed"
		v.topic, v.origin, v.rev, v.etag = record.Topic, record.Origin, record.Revision, record.ETag
		if row.Incomplete {
			c.blockResume(v.origin)
		}
		v.ID, v.State, v.Expires = row.ID, row.State, row.Expires.UTC()
		if v.State == "expired" && v.Settled.IsZero() {
			// The worker ended it while this gateway was away.
			v.Settled = v.Expires.Add(-aDay)
		}
		if v.State == "running" {
			v.State = "unconfirmed"
			if err = c.record(ctx, "running", v); err != nil {
				return err
			}
			c.Metrics.Review("recovered")
		}
		c.reviews[v.ID] = v
	}
	c.saveRepeated(ctx)
	return nil
}

func (c *Service) record(ctx context.Context, from string, items ...*review) error {
	if c.journal == nil {
		return nil
	}
	rows := make([]integration.ReviewRecord, 0, len(items))
	for _, v := range items {
		copy := *v
		if v.State != "pending" {
			if !v.renewable() {
				copy.Query.Arguments, copy.Warnings = "", nil
			}
			copy.Card, copy.Seen = v.remembered(), nil
		}
		raw, err := json.Marshal(storedReview{v.sources, copy, v.topic, v.origin, v.rev, v.etag})
		if err != nil {
			return err
		}
		until := v.Expires
		if v.State == "running" {
			until = time.Now().UTC().Add(10 * time.Minute)
		}
		rows = append(rows, integration.ReviewRecord{Origin: v.origin, ID: v.ID, State: v.State, Payload: raw, Expires: until})
	}
	return c.journal.RecordReviews(ctx, from, rows)
}

// The stop transaction already removed the pending receipt. In-flight
// dispatches own their results and must never be reclassified as cancelled.
func (c *Service) DiscardPendingReview(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if item := c.reviews[id]; item != nil && item.State == "pending" && item.Workflow {
		delete(c.reviews, id)
		c.reviewChanged()
	}
}
