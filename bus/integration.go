package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"waddleby.local/waddleby/integration"
)

// Owner control and worker persistence are separate from the tool subject.
// Each has exactly one publishing role and a private return namespace.
type Lane string

const (
	Control Lane = "waddleby.v1.integration.control"
	State   Lane = "waddleby.v1.integration.state"
)

func (l Lane) replies() string {
	if l == Control {
		return "_WADDLEBY_CONTROL."
	}
	return "_WADDLEBY_STATE."
}

var ErrUnavailable = errors.New("integration service unavailable")

// Requests are never persisted or retried. An absent acknowledgement may
// mean the gateway committed the operation before losing the connection.
func (b *Bus) Call(ctx context.Context, l Lane, operation string, data []byte) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	inbox := l.replies() + strings.TrimPrefix(nats.NewInbox(), "_INBOX.")
	sub, err := b.nc.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer unsubscribe(sub)
	msg := nats.NewMsg(string(l))
	msg.Reply = inbox
	msg.Data = data
	msg.Header.Set("Operation", operation)
	if until, ok := ctx.Deadline(); ok {
		msg.Header.Set("Deadline", until.UTC().Format(time.RFC3339Nano))
	}
	if err = b.nc.PublishMsg(msg); err != nil {
		return nil, err
	}
	response, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		if ctx.Err() != nil {
			_ = b.nc.Publish(string(l)+".cancel", []byte(inbox))
		}
		return nil, err
	}
	switch response.Header.Get("Error") {
	case "":
		return response.Data, nil
	case "conflict":
		return nil, integration.ErrConflict
	default:
		return nil, ErrUnavailable
	}
}

type Handler func(context.Context, string, []byte) ([]byte, error)

// Process cancellation on the same queue as the request to preserve
// ordering even if all handlers are busy. Never queue approvals for later.
func (b *Bus) ServeLane(ctx context.Context, l Lane, handle Handler, ready func()) error {
	queue := make(chan *nats.Msg, 32)
	sub, err := b.nc.ChanSubscribe(string(l)+".cancel", queue)
	if err != nil {
		return err
	}
	defer unsubscribe(sub)
	calls, err := b.nc.ChanSubscribe(string(l), queue)
	if err != nil {
		return err
	}
	defer unsubscribe(calls)
	if err = b.nc.FlushTimeout(3 * time.Second); err != nil {
		return err
	}
	if ready != nil {
		ready()
	}
	var active sync.Map
	slots := make(chan struct{}, 12)
	var wg sync.WaitGroup
	scope, stop := context.WithCancel(ctx)
	defer wg.Wait()
	defer stop()
	for {
		select {
		case <-scope.Done():
			return nil
		case m := <-queue:
			if m == nil {
				return nats.ErrConnectionClosed
			}
			if m.Subject == string(l)+".cancel" {
				if cancel, ok := active.Load(string(m.Data)); ok {
					cancel.(context.CancelFunc)()
				}
				continue
			}
			if m.Subject != string(l) || !strings.HasPrefix(m.Reply, l.replies()) {
				continue
			}
			reply := nats.NewMsg(m.Reply)
			select {
			case slots <- struct{}{}:
			default:
				reply.Header.Set("Error", "busy")
				_ = b.nc.PublishMsg(reply)
				continue
			}
			until, err := time.Parse(time.RFC3339Nano, m.Header.Get("Deadline"))
			if err != nil || until.After(time.Now().Add(time.Minute)) {
				until = time.Now().Add(time.Minute)
			}
			call, cancel := context.WithDeadline(scope, until)
			active.Store(m.Reply, cancel)
			wg.Go(func() {
				defer func() { cancel(); active.Delete(m.Reply); <-slots }()
				if call.Err() != nil {
					return
				}
				data, err := handle(call, m.Header.Get("Operation"), m.Data)
				if errors.Is(err, integration.ErrConflict) {
					reply.Header.Set("Error", "conflict")
				} else if err != nil || int64(len(data)) > b.nc.MaxPayload() {
					reply.Header.Set("Error", "unavailable")
				} else {
					reply.Data = data
				}
				if b.nc.PublishMsg(reply) != nil {
					b.Metrics.Transport("respond")
				}
			})
		}
	}
}
