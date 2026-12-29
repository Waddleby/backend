// Provider multiplexes independent, non-stored turns. A socket is leased
// exclusively until completion. Only a turn's own tool continuations carry
// a parent ID. No stream, transcript or grant crosses a login change.
package plan

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	// lacking is when the plan last refused the model of calls.
	lacking time.Time
	// Connecting can hold back a new connection. Several evaluations share one
	// account, and the provider refuses about 90 new connections in a minute.
	Connecting func(context.Context) error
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

func (p *Provider) lease(ctx context.Context, role turn.Role) (*lane, error) {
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
			return signedOut("sign in again")
		}
		a = *v
		return nil
	})
	if err != nil {
		if _, known := errors.AsType[*turn.ProviderError](err); !known && ctx.Err() == nil {
			// The registration is locked or unreadable. No request has left.
			err = refusal{err, turn.Outage}
		}
		return nil, err
	}
	// Turns of one role share their tools and instructions, across topics too.
	a.session = fmt.Sprintf("pip-%x", sha256.Sum256([]byte(a.Host+"|"+a.Subject+"|"+string(role))))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.idle = slices.DeleteFunc(p.idle, func(l *lane) bool {
		stale := l.account.Token.Access != a.Token.Access || time.Since(l.last) >= 50*time.Second
		if stale {
			l.close()
		}
		return stale
	})
	for i, l := range slices.Backward(p.idle) {
		if l.account.session == a.session {
			p.idle = slices.Delete(p.idle, i, i+1)
			return l, nil
		}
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

// Run plays one turn. A call has no model setting, so on a plan without its
// model it uses the earlier one. Other turns fail and name their setting.
func (p *Provider) Run(ctx context.Context, r turn.Request, updates <-chan turn.Update, emit func(string) error, ext inference.Options) (turn.Answer, error) {
	without, ok := ext.Profiles.WithoutSol(r)
	if !ok {
		return p.turn(ctx, r, updates, emit, ext)
	}
	p.mu.Lock()
	lacks := time.Since(p.lacking) < lackingFor
	p.mu.Unlock()
	if !lacks {
		a, err := p.turn(ctx, r, updates, emit, ext)
		if !lacksModel(a, err) {
			return a, err
		}
		p.mu.Lock()
		p.lacking = time.Now()
		p.mu.Unlock()
	}
	ext.Profiles = without
	return p.turn(ctx, r, updates, emit, ext)
}

// lackingFor spares each request of a call or topic the refusal. Another plan or a new
// sign-in gets the usual model after this time at the latest.
const lackingFor = time.Hour

// lacksModel is a refusal before any work, because this plan does not offer the model.
func lacksModel(a turn.Answer, err error) bool {
	failure, ok := errors.AsType[*providerFailure](err)
	return ok && a.Metrics.Tokens == 0 && (failure.param == "model" || strings.HasPrefix(failure.code, "model_"))
}

func (p *Provider) turn(ctx context.Context, r turn.Request, updates <-chan turn.Update, emit func(string) error, ext inference.Options) (ans turn.Answer, err error) {
	ctx, stop := r.Bound(ctx, 2*time.Minute)
	defer stop()
	if ext.LookUp == nil && r.Interactive && r.Tools {
		ext.LookUp = p.lookUp(r, ext.Profiles)
	}
	lane := r.Role
	switch {
	case r.Quick:
		lane = "look_up"
	case r.Research:
		// The provider refuses web search on a connection that was opened
		// without it, such as the one of a team's lead.
		lane += "_web"
	}
	l, err := p.lease(ctx, lane)
	if err != nil {
		return ans, err
	}
	defer func() { p.release(l, err == nil) }()
	socket := l.sock != nil
	if !socket {
		if p.Connecting != nil {
			if err := p.Connecting(ctx); err != nil {
				return ans, err
			}
		}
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
	if ext.Observed != nil {
		send = observed(send, socket, ext.Observed)
	}
	if ext.Web != nil && r.Research {
		send = savedWeb(send, ext.Web, socket)
	}
	if r.Browse {
		return browse(ctx, r, updates, ext, send, socket, l.account.session)
	}
	return run(ctx, r, updates, emit, ext, send, socket, l.account.session)
}

// A lookup has its own connection and request. It cannot see the turn that asked.
func (p *Provider) lookUp(r turn.Request, profiles inference.Profiles) inference.LookUp {
	return func(ctx context.Context, question string) (turn.Answer, error) {
		ctx, stop := context.WithTimeout(ctx, 25*time.Second)
		defer stop()
		q := inference.LookUpRequest(r, question)
		a, err := p.Run(ctx, q, nil, nil, inference.Options{Profiles: profiles})
		if lacksModel(a, err) {
			a, err = p.Run(ctx, q, nil, nil, inference.Options{Profiles: profiles.WithLookUpModel(profiles.TurnProfile(r).Model)})
		}
		return a, err
	}
}
