// Provider multiplexes independent, non-stored turns. A socket is leased
// exclusively until completion. Only a turn's own tool continuations carry
// a parent ID. No stream, transcript or grant crosses a login change.
package plan

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

type Provider struct {
	dir     string
	leasing sync.Mutex // Serialize authorization without blocking returns to the idle pool.
	mu      sync.Mutex
	idle    []*lane
	closed  bool
}

func New(dir string) *Provider { return &Provider{dir: dir} }
func (p *Provider) Close() {
	p.leasing.Lock()
	defer p.leasing.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, l := range p.idle {
		l.close()
	}
	p.idle = nil
}

func (p *Provider) lease(ctx context.Context) (*lane, error) {
	p.leasing.Lock()
	defer p.leasing.Unlock()
	if p.closed {
		return nil, errors.New("provider stopped")
	}
	var a connection
	err := withAccount(ctx, p.dir, false, func(v *connection, path string) error {
		if e := v.authorize(ctx, path); e != nil {
			return e
		}
		if v.Subject == "" || v.ClientID == "" {
			return errors.New("sign in again")
		}
		a = *v
		return nil
	})
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.idle) > 0 {
		l := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		if l.account.Token.Access == a.Token.Access && time.Since(l.last) < 50*time.Second {
			return l, nil
		}
		l.close()
	}
	return &lane{account: &a}, nil
}
func (p *Provider) release(l *lane, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !ok || p.closed || l.sock == nil || len(p.idle) >= 8 {
		l.close()
		return
	}
	l.last = time.Now()
	p.idle = append(p.idle, l)
}
func (p *Provider) Run(ctx context.Context, r turn.Request, updates <-chan turn.Update, emit func(string) error, ext inference.Options) (ans turn.Answer, err error) {
	ctx, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	l, err := p.lease(ctx)
	if err != nil {
		return ans, err
	}
	defer func() { p.release(l, err == nil) }()
	socket := l.sock != nil
	if !socket {
		// HTTP is safe only when the upgrade failed before a request was sent.
		if e := l.connect(ctx); e == nil {
			socket = true
		} else if ctx.Err() != nil {
			return ans, ctx.Err()
		}
	}
	send := l.account.send
	if socket {
		send = l.send
	}
	owner := fmt.Sprintf("pip-%x", sha256.Sum256([]byte(l.account.Host+"|"+l.account.Subject)))
	return run(ctx, r, updates, emit, ext, send, socket, owner)
}
