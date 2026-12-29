package api

import (
	"context"
	"time"

	"github.com/coder/websocket"
)

const presenceEvery = 10 * time.Second

func (s *Server) seen(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.store.Seen(ctx); err != nil {
		s.Metrics.Warn("presence", err)
	}
}

// inFront notes the owner's presence until the returned function is called. A
// closed laptop or a suspended phone does not answer the ping.
func (s *Server) inFront(ctx context.Context, conn *websocket.Conn) (leave func()) {
	ctx, cancel := context.WithCancel(ctx)
	s.seen(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(presenceEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			ping, stop := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(ping)
			stop()
			if err == nil {
				s.seen(ctx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
