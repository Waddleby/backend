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

type queue interface {
	NextJob(context.Context, bool) (*chat.Job, error)
	NextIncident(context.Context) (*chat.Job, error)
	NextPrivate(context.Context) (*chat.Job, error)
}

type admission struct {
	backgroundMax int
	preferPrivate bool
}

// The caller has a free slot. Reserve the last background slot for incidents
// only if there is also room for ordinary work.
func (a *admission) next(ctx context.Context, q queue, background, incidents int) (*chat.Job, int, error) {
	free := a.backgroundMax - background
	if a.backgroundMax > 1 && incidents == 0 {
		free--
	}
	if free <= 0 {
		j, err := q.NextJob(ctx, true)
		if err == nil && j == nil && background < a.backgroundMax {
			j, err = q.NextIncident(ctx)
		}
		return j, 1, err
	}

	// Alternate private and routine work without delaying owner input or incidents.
	if a.preferPrivate {
		if j, err := q.NextJob(ctx, true); err != nil || j != nil {
			return j, 1, err
		}
		if j, err := q.NextIncident(ctx); err != nil || j != nil {
			return j, 1, err
		}
		if j, err := q.NextPrivate(ctx); err != nil || j != nil {
			a.preferPrivate = false
			return j, free, err
		}
	}
	j, err := q.NextJob(ctx, false)
	if err == nil && j == nil && !a.preferPrivate {
		j, err = q.NextPrivate(ctx)
	} else if j != nil && !j.Interactive() && !j.Incident() {
		a.preferPrivate = true
	}
	return j, free, err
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
	admit := admission{backgroundMax: capacity.Total - capacity.Reserved}
	s.Metrics.Slots("capacity", capacity.Total)
	s.Metrics.Slots("reserved", capacity.Reserved)
	defer s.Metrics.Slots("interactive", 0)
	defer s.Metrics.Slots("background", 0)
	defer s.Metrics.Slots("incident", 0)
	for ctx.Err() == nil {
		s.Metrics.Slots("interactive", active-background)
		s.Metrics.Slots("background", background-incidents)
		s.Metrics.Slots("incident", incidents)
		ready := s.Watch()
		if active < capacity.Total && connected() {
			j, free, err := admit.next(ctx, s, background, incidents)
			if err != nil && ctx.Err() == nil {
				s.Metrics.Warn("claim", err)
			}
			if err == nil && j != nil {
				slots := j.ReserveSlots(min(capacity.Total-active, free))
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
