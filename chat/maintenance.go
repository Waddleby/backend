package chat

import (
	"context"
	"time"
)

// Reminders may arrive during a long inference turn or a content scan.
func (s *Store) Reminders(ctx context.Context) {
	runSchedule(ctx, func() {
		if _, err := s.dispatch(ctx, time.Now(), true); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("reminder", err)
		}
		if err := s.tellAlarms(ctx); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("outage", err)
		}
		if err := s.wakeTasks(ctx, time.Now()); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("task", err)
		}
	}, func() { s.maintain(ctx) }, func() {
		if err := s.adapt(ctx, time.Now()); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("preferences", err)
		}
	})
}

// Keep maintenance serial, but never make the one-second dispatch tick wait
// for it. The caller cancels both loops and joins them before closing the pool.
func runSchedule(ctx context.Context, dispatch, maintain, adapt func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			dispatch()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	defer func() { <-done }()
	learn := time.NewTimer(time.Minute)
	defer learn.Stop()
	expiry := time.NewTicker(15 * time.Second)
	defer expiry.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-learn.C:
			adapt()
			learn.Reset(30 * time.Minute)
		case <-expiry.C:
			maintain()
		}
	}
}

func (s *Store) maintain(ctx context.Context) {
	if err := s.releaseQuestions(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("area", err)
	}
	if err := s.resumeSnoozes(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("snooze", err)
	}
	if err := s.checkConnections(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("connections", err)
	}
	if _, err := s.db.Exec(ctx, "DELETE FROM chat_file_parts WHERE created_at<now()-interval '24 hours'"); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("uploads", err)
	}
	if err := s.maintainPictures(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("uploads", err)
	}
	if err := s.expireSide(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("side", err)
	}
	if err := s.expireCalls(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("expiry", err)
	}
	if err := s.expireCodes(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("codes", err)
	}
	if err := s.followCommitments(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("commitments", err)
	}
	if err := s.expireMonitors(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("monitors", err)
	}
	if err := s.advancePlans(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("planning", err)
	}
	if err := s.advancePriceChecks(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("prices", err)
	}
	if err := s.advanceDocuments(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("documents", err)
	}
	if err := s.reviewProjects(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("reviews", err)
	}
	if err := s.prepareBriefs(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("preparation", err)
	}
	if err := s.morningBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("morning", err)
	}
	if err := s.namedBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("schedule", err)
	}
	if err := s.reviewQuiet(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("quiet_check", err)
	}
	if err := s.eveningBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("evening", err)
	}
	// Before the expiry, so that updates of the last day are marked in time.
	if err := s.followOutage(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("outage", err)
	}
	if err := s.expireConnectors(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("expiry", err)
	}
	// Collection has its own five-minute cadence. Neither scan time nor
	// a failed cleanup should cost today's scheduled delivery window.
	if err := s.collectContent(ctx); err != nil && ctx.Err() == nil {
		s.Metrics.Warn("collection", err)
	}
}
