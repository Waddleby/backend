package t3code

import (
	"context"
	"time"
)

// The three changes that matter to an owner. T3 Code keeps the latest 1,000
// in memory and leaves out subagents.
const (
	Settled  = "thread.run_settled"
	Needs    = "thread.needs_input"
	Resolved = "thread.input_resolved"
)

var Events = []string{Settled, Needs, Resolved}

type Event struct {
	Type       string    `json:"type"`
	At         time.Time `json:"occurredAt"`
	Project    string    `json:"projectId"`
	Thread     string    `json:"threadId"`
	Run        string    `json:"runId"`
	Outcome    string    `json:"outcome"`
	Request    string    `json:"requestId"`
	Kind       string    `json:"kind"` // user_input or approval
	Resolution string    `json:"resolution"`
	Subagent   bool      `json:"isSubagentChild"`
}

type Feed struct {
	Events []Event
	Cursor string
	// Gap means events were lost, for example after a restart of T3 Code.
	Gap  bool
	Next time.Duration
}

// Poll reads what happened after a cursor. An empty one starts from now.
func (c *Client) Poll(ctx context.Context, name, cursor string) (Feed, error) {
	feed := Feed{Cursor: cursor}
	for range 5 {
		var from any
		if feed.Cursor != "" {
			from = feed.Cursor
		}
		var page struct {
			Events []struct {
				Data Event `json:"data"`
			} `json:"events"`
			Cursor    string `json:"cursor"`
			Truncated bool   `json:"truncated"`
			More      bool   `json:"hasMore"`
			Next      int    `json:"nextPollMs"`
		}
		if err := c.call(ctx, "events/poll", name, map[string]any{"cursor": from, "maxEvents": 200}, &page); err != nil {
			return Feed{}, err
		}
		if page.Cursor == "" || len(page.Cursor) > 200 {
			return Feed{}, ErrUnavailable
		}
		for _, e := range page.Events {
			if e.Data.Type == name && !e.Data.Subagent && ValidID(e.Data.Thread) {
				feed.Events = append(feed.Events, e.Data)
			}
		}
		feed.Cursor, feed.Next = page.Cursor, time.Duration(page.Next)*time.Millisecond
		feed.Gap = feed.Gap || page.Truncated
		if !page.More {
			break
		}
	}
	return feed, nil
}
