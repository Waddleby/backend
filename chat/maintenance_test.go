package chat

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestReminderDuringMaintenance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var dispatched atomic.Int32
		started, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			runSchedule(ctx, func() { dispatched.Add(1) }, func() {
				close(started)
				<-ctx.Done()
			}, func() {})
		}()
		<-started
		synctest.Wait()
		before := dispatched.Load()
		time.Sleep(3 * time.Second)
		synctest.Wait()
		cancel()
		<-done
		if dispatched.Load() < before+3 {
			t.Fatal("maintenance stalled reminders")
		}
	})
}
