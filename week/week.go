// Package week models a synthetic supplier watch on a virtual UTC clock.
package week

import (
	"context"
	"time"
)

type Decision struct {
	At        string  `json:"at"`
	Outcome   string  `json:"outcome"`
	Reason    string  `json:"reason"`
	Coverage  string  `json:"coverage"`
	Revision  int     `json:"revision"`
	Assessed  bool    `json:"assessed"`
	Summary   *string `json:"summary"`
	NextCheck string  `json:"nextCheck,omitempty"`
}

type Assessment struct {
	Summary  string
	Complete bool
}

// A revision can change without a change to the delivery status.
type sample struct {
	status   string
	revision int
}

func Replay(ctx context.Context, assess func(context.Context, string) (Assessment, error)) ([]Decision, error) {
	const pending = "The supplier has not confirmed a delivery date."
	const delayed = "Delivery moved to Friday. The receiving team needs the new date."
	const confirmed = "The supplier confirmed delivery for Friday."
	const received = "The receiving team confirmed delivery."
	days := []sample{{pending, 1}, {delayed, 2}, {delayed, 3}, {confirmed, 4}, {received, 5}, {received, 5}, {received, 5}}
	var results []Decision
	var baseline string
	var incomplete bool
	for day, event := range days {
		for _, hour := range []int{8, 15} {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			at := time.Date(2026, 12, 7+day, hour, 0, 0, 0, time.UTC)
			d := Decision{At: at.Format("2006-01-02T15:04:05.000Z"), Revision: event.revision, Coverage: "complete", Reason: "unchanged", Outcome: "silent"}
			if len(results) > 0 {
				results[len(results)-1].NextCheck = d.At
			}
			summary := event.status
			partial := day == 2 && hour == 8
			if !partial && baseline != "" && baseline != event.status {
				a, err := assess(ctx, event.status)
				if err != nil {
					return nil, err
				}
				d.Assessed = true
				partial = !a.Complete
				summary = a.Summary
			}
			switch {
			case partial:
				d.Reason, d.Coverage = "incomplete_source", "partial"
				summary = "Supplier sync is incomplete. Delivery status is unverified."
			case baseline == "":
				d.Reason = "baseline"
			case d.Assessed:
				d.Reason = "shipment_changed"
			case incomplete:
				d.Reason = "coverage_restored"
				summary = "Supplier sync recovered. " + summary
			}
			if !partial {
				baseline = event.status
			}
			incomplete = partial
			if hour == 8 {
				d.Outcome = "brief"
			} else if d.Reason != "unchanged" {
				d.Outcome = "record"
			}
			if d.Outcome != "silent" {
				d.Summary = &summary
			}
			results = append(results, d)
		}
	}
	return results, nil
}
