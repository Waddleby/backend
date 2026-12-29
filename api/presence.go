package api

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// presence counts the open apps that are in front.
type presence struct {
	mu    sync.Mutex
	front int
}

const presenceEvery = 15 * time.Second

func (s *Server) seen(ctx context.Context, front bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := s.store.Seen(ctx, front); err != nil {
		s.Metrics.Warn("presence", err)
	}
}

// inFront holds the owner's presence until the returned function is called. A
// suspended phone does not answer the ping, so its presence runs out.
func (s *Server) inFront(ctx context.Context, conn *websocket.Conn) (leave func()) {
	ctx, cancel := context.WithCancel(ctx)
	s.presence.mu.Lock()
	s.presence.front++
	s.seen(ctx, true)
	s.presence.mu.Unlock()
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
				s.seen(ctx, true)
			}
		}
	}()
	return func() {
		cancel()
		<-done
		s.presence.mu.Lock()
		defer s.presence.mu.Unlock()
		s.presence.front--
		select {
		case <-s.closing: // The apps connect again after a restart.
		default:
			if s.presence.front == 0 {
				s.seen(ctx, false)
			}
		}
	}
}
