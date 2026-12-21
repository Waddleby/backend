package chat

import "sync"

// Closing the current channel wakes every subscriber. Bursts coalesce, and a
// slow subscriber never blocks a commit. History remains the source of truth.
type changes struct {
	signal func()
	mu     sync.Mutex
	next   chan struct{}
}

func (c *changes) watch() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next == nil {
		c.next = make(chan struct{})
	}
	return c.next
}

func (c *changes) notify() {
	c.local()
	if c.signal != nil {
		c.signal()
	}
}
func (c *changes) local() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next != nil {
		close(c.next)
		c.next = nil
	}
}
