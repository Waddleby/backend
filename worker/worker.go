// Package worker admits independent conversations while preserving headroom
// for owner messages. SQL serializes chat turns while an isolated public search can run alongside them.
package worker

import (
	"context"

	"sync"
	"time"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/turn"
)

type Capacity struct {
	Total, Reserved      int
	FastModel, DeepModel string
}

func Run(ctx context.Context, s *chat.Store, capacity Capacity, run turn.Runner, preview func(string, string), connected func() bool) error {
	var group sync.WaitGroup
	group.Go(func() { s.Reminders(ctx) })
	group.Go(func() { s.RunPrograms(ctx) })
	defer group.Wait()
	type result struct {
		interactive, incident bool
		slots                 int
	}
	done := make(chan result, capacity.Total)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	active, background, incidents := 0, 0, 0
	backgroundMax := capacity.Total - capacity.Reserved
	s.Metrics.Slots("capacity", capacity.Total)
	s.Metrics.Slots("reserved", capacity.Reserved)
	defer s.Metrics.Slots("interactive", 0)
	defer s.Metrics.Slots("background", 0)
	defer s.Metrics.Slots("incident", 0)
	preferPrivate := false
	for ctx.Err() == nil {
		s.Metrics.Slots("interactive", active-background)
		s.Metrics.Slots("background", background-incidents)
		s.Metrics.Slots("incident", incidents)
		ready := s.Watch()
		if active < capacity.Total && connected() {
			// Keep one background slot for critical events if the deployment
			// has room for both routine and critical work.
			limit := backgroundMax
			if limit > 1 && incidents == 0 {
				limit--
			}
			// Alternate ordinary background work and private jobs so a
			// continuous connector feed cannot starve a brief. Owner input
			// and incidents keep priority regardless of this preference.
			privateFirst := background < limit && preferPrivate
			j, err := s.NextJob(ctx, background >= limit || privateFirst)
			if err == nil && j == nil && privateFirst {
				j, err = s.NextIncident(ctx)
			}
			if err == nil && j == nil && background < limit {
				j, err = s.NextPrivate(ctx)
				preferPrivate = false
				if j == nil && err == nil && privateFirst {
					j, err = s.NextJob(ctx, false)
				}
			} else if j != nil && !j.Interactive() && !j.Incident() {
				preferPrivate = true
			}
			if err == nil && j == nil && background >= limit && background < backgroundMax {
				j, err = s.NextIncident(ctx)
			}
			if err != nil && ctx.Err() == nil {
				s.Metrics.Warn("claim", err)
			}
			if err == nil && j != nil {
				slots := j.ReserveSlots(min(capacity.Total-active, limit-background))
				active += slots
				if j.Incident() {
					incidents++
				}
				if !j.Interactive() {
					background += slots
				}
				model := capacity.DeepModel
				if j.UseFastModel() {
					model = capacity.FastModel
				}
				// Return the original reservation even if a queued owner input
				// promotes a private report to a conversation during preparation.
				reservation := result{j.Interactive(), j.Incident(), slots}
				group.Go(func() {
					lane := "background"
					if reservation.interactive {
						lane = "interactive"
					} else if reservation.incident {
						lane = "incident"
					}
					work := s.Metrics.Begin(lane)
					s.Process(ctx, j, model, run, preview)
					work.End("processed")
					done <- reservation
				})
				continue
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case ended := <-done:
			active -= ended.slots
			if ended.incident {
				incidents--
			}
			if !ended.interactive {
				background -= ended.slots
			}
		case <-ready:
		case <-tick.C:
		}
	}
	return nil
}
