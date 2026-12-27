package bus

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"
	"waddleby.local/waddleby/turn"
)

const gatewaySubject = "waddleby.v1.gateway"
const gatewayReplies = "_WADDLEBY_GATEWAY."

// The text may have 64 KiB. JSON inside JSON needs room for its escapes.
const gatewayLimit = 192 << 10

type gatewayRequest struct {
	Scope turn.Scope     `json:"scope"`
	Query turn.ToolQuery `json:"query"`
}

// Only the worker publishes here. Never put provider calls on a durable stream
// or retry a lost reply. The inbox is separate from model and connector RPCs.
func (b *Bus) Gateway(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (out turn.ToolResult, callErr error) {
	timer := b.Metrics.RPC()
	var transportTimeout bool
	defer func() {
		switch {
		case callErr == nil:
			timer.Finish("ok")
		case transportTimeout || ctx.Err() == context.DeadlineExceeded:
			timer.Finish("timeout")
		case ctx.Err() == context.Canceled:
			timer.Finish("canceled")
		default:
			if failure, ok := errors.AsType[turn.GatewayFailure](callErr); ok {
				timer.Finish(string(failure))
			} else if _, ok := errors.AsType[turn.GatewayDelay](callErr); ok {
				timer.Finish("rate")
			} else {
				timer.Finish("unavailable")
			}
		}
	}()
	data, err := json.Marshal(gatewayRequest{scope, q})
	if err != nil || len(data) > 32<<10 {
		b.Metrics.Transport("request_size")
		return out, errors.New("invalid tool request")
	}
	request, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	inbox := gatewayReplies + strings.TrimPrefix(b.nc.NewInbox(), "_INBOX.")
	sub, err := b.nc.SubscribeSync(inbox)
	if err != nil {
		b.Metrics.Transport("subscribe")
		return out, err
	}
	defer unsubscribe(sub)
	if err = b.nc.PublishRequest(gatewaySubject, inbox, data); err != nil {
		b.Metrics.Transport("publish")
		return out, err
	}
	msg, err := sub.NextMsgWithContext(request)
	if errors.Is(err, context.DeadlineExceeded) {
		b.Metrics.Transport("timeout")
		transportTimeout = true
		return out, errors.New("tool unavailable")
	}
	if err == nil && scope.Scheduled && scope.Topic == "" {
		if until, e := time.Parse(time.RFC3339Nano, msg.Header.Get("Waddleby-Retry-At")); e == nil {
			return out, turn.GatewayDelay{Until: until}
		}
	}
	if err == nil && msg.Header.Get("Waddleby-Failure") != "" {
		return out, turn.GatewayFailure(msg.Header.Get("Waddleby-Failure"))
	}
	if err != nil || len(msg.Data) == 0 || len(msg.Data) > gatewayLimit {
		if ctx.Err() == nil {
			switch {
			case err != nil:
				b.Metrics.Transport("receive")
			case len(msg.Data) == 0:
				b.Metrics.Transport("empty")
			default:
				b.Metrics.Transport("response_size")
			}
		}
		return out, errors.New("tool unavailable")
	}
	if err := json.Unmarshal(msg.Data, &out); err != nil {
		b.Metrics.Transport("decode")
		return turn.ToolResult{}, errors.New("tool unavailable")
	}
	return out, nil
}

func (b *Bus) ServeGateway(ctx context.Context, run turn.Gateway, ready func()) error {
	ch := make(chan *nats.Msg, 32)
	sub, err := b.nc.ChanSubscribe(gatewaySubject, ch)
	if err != nil {
		return err
	}
	defer unsubscribe(sub)
	if err := b.nc.FlushTimeout(3 * time.Second); err != nil {
		return err
	}
	ready()
	group, ctx := errgroup.WithContext(ctx)
	for range 8 {
		group.Go(func() error {
			for {
				select {
				case <-ctx.Done():
					return nil
				case m := <-ch:
					if m == nil {
						return nats.ErrConnectionClosed
					}
					b.replyGateway(ctx, m, run)
				}
			}
		})
	}
	return group.Wait()
}

func (b *Bus) replyGateway(ctx context.Context, m *nats.Msg, run turn.Gateway) {
	if !strings.HasPrefix(m.Reply, gatewayReplies) {
		b.Metrics.Transport("reply_subject")
		return
	}
	if len(m.Data) > 32<<10 {
		b.Metrics.Transport("request_size")
		return
	}
	reply := nats.NewMsg(m.Reply)
	var req gatewayRequest
	if json.Unmarshal(m.Data, &req, json.RejectUnknownMembers(true)) != nil {
		b.Metrics.Transport("decode")
	} else {
		call, stop := context.WithTimeout(ctx, 17*time.Second)
		result, err := run(call, req.Scope, req.Query)
		stop()
		delay, limited := errors.AsType[turn.GatewayDelay](err)
		switch {
		case limited && req.Scope.Scheduled && req.Scope.Topic == "":
			reply.Header.Set("Waddleby-Retry-At", delay.Until.UTC().Format(time.RFC3339Nano))
		case err != nil:
			failure, ok := errors.AsType[turn.GatewayFailure](err)
			if !ok {
				failure = "unavailable"
			}
			if limited {
				failure = "rate"
			}
			reply.Header.Set("Waddleby-Failure", string(failure))
		default:
			// A card is worth less than the answer.
			data, err := json.Marshal(result)
			if err == nil && len(data) > gatewayLimit && result.Views != nil {
				result.Views = nil
				data, err = json.Marshal(result)
			}
			if err != nil || len(result.Text) > 64<<10 || len(data) > gatewayLimit {
				b.Metrics.Transport("response_size")
				reply.Header.Set("Waddleby-Failure", "large")
				break
			}
			reply.Data = data
		}
	}
	// The operation may already have completed. A lost reply never triggers a retry.
	if err := m.RespondMsg(reply); err != nil {
		b.Metrics.Transport("respond")
	}
}
