package bus

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/triage"
)

const screening = "waddleby.v1.triage"
const screeningReplies = "_WADDLEBY_SCREEN."

func (b *Bus) Decide(ctx context.Context, input triage.Batch) (triage.Result, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return triage.Result{}, err
	}
	inbox := screeningReplies + strings.TrimPrefix(b.nc.NewInbox(), "_INBOX.")
	sub, err := b.nc.SubscribeSync(inbox)
	if err != nil {
		return triage.Result{}, err
	}
	defer unsubscribe(sub)
	if err := b.nc.PublishRequest(screening, inbox, data); err != nil {
		return triage.Result{}, err
	}
	reply, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return triage.Result{}, err
	}
	var result triage.Result
	if json.Unmarshal(reply.Data, &result) != nil || result.Tokens < 0 || len(result.Answers) == 0 {
		return triage.Result{}, errors.New("triage unavailable")
	}
	return result, nil
}

// The worker owns the durable backlog. Keep at most one outbound call
// running per process and let an unavailable scorer fall back to the agent.
func (b *Bus) ServeTriage(ctx context.Context, decide triage.Decide) error {
	sub, err := b.nc.QueueSubscribeSync(screening, "triage")
	if err != nil {
		return err
	}
	defer unsubscribe(sub)
	for {
		m, err := sub.NextMsgWithContext(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(m.Reply, screeningReplies) {
			continue
		}
		var input triage.Batch
		var data []byte
		if json.Unmarshal(m.Data, &input, json.RejectUnknownMembers(true)) == nil {
			call, cancel := context.WithTimeout(ctx, triage.Timeout)
			span := b.Metrics.Begin("triage")
			result, err := decide(call, input)
			span.End(telemetry.Reason(err))
			cancel()
			if err == nil {
				data, _ = json.Marshal(result)
			}
		} else {
			b.Metrics.Count("triage", "invalid")
		}
		if err := m.Respond(data); err != nil {
			b.Metrics.Warn("nats", err)
		}
	}
}
