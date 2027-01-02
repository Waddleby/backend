package bus

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// A separate ephemeral subject and reply namespace keep the login exchange
// out of inference, worker inboxes, result streams and replay.
const loginSubject = "waddleby.v1.plan"
const loginInbox = "_WADDLEBY_LOGIN."

func (b *Bus) Login(ctx context.Context, request string) string {
	timeout := 3 * time.Second
	switch {
	case strings.HasPrefix(request, "finish "):
		timeout = 40 * time.Second
	case strings.HasPrefix(request, "setup"), strings.HasPrefix(request, "change-setup "):
		timeout = 8 * time.Second // It asks the provider which models there are.
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inbox := loginInbox + strings.TrimPrefix(b.nc.NewInbox(), "_INBOX.")
	sub, err := b.nc.SubscribeSync(inbox)
	if err != nil {
		return "unavailable"
	}
	defer unsubscribe(sub)
	if b.nc.PublishRequest(loginSubject, inbox, []byte(request)) != nil {
		return "unavailable"
	}
	m, err := sub.NextMsgWithContext(ctx)
	if err != nil || len(m.Data) == 0 {
		return "unavailable"
	}
	return string(m.Data)
}

func (b *Bus) ServeLogin(ctx context.Context, handle func(context.Context, string) string) error {
	_, err := b.nc.Subscribe(loginSubject, func(m *nats.Msg) {
		if !strings.HasPrefix(m.Reply, loginInbox) || len(m.Data) > 8192 {
			return
		}
		op, stop := context.WithTimeout(ctx, 35*time.Second)
		defer stop()
		_ = m.Respond([]byte(handle(op, string(m.Data))))
	})
	return err
}
