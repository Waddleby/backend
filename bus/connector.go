package bus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"iter"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

const ingress = "waddleby.v1.connector."
const replies = "_WADDLEBY_CONNECTOR."

// Each connector has one publish subject and a private reply prefix.
// Neither the agent nor other connectors can publish a delivery.
func (b *Bus) Exchange(ctx context.Context, call connector.Call) (connector.Result, error) {
	var result connector.Result
	if !call.Account.Valid() {
		return result, errors.New("invalid connector account")
	}
	raw, err := json.Marshal(call)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if len(raw) > maxSnapshot {
		return result, errors.New("connector snapshot exceeds 32 MiB")
	}
	subject := ingress + agenttools.Provider(call.Account.ID)
	// Resume is read only. Inventory can be larger than one reply.
	if call.Resume {
		if len(raw) > partSize {
			return result, errors.New("oversized checkpoint request")
		}
		return b.checkpoint(ctx, subject, raw)
	}
	// A full inventory can exceed NATS max_payload. Only the last part requests
	// delivery. Never retry a write claim after an ambiguous response.
	if len(raw) > partSize {
		for more, m := range parts(subject, raw) {
			reply, err := b.nc.RequestMsgWithContext(ctx, m)
			if err != nil {
				return result, err
			}
			if more {
				if string(reply.Data) != "more" {
					return result, errors.New("connector snapshot interrupted")
				}
				continue
			}
			return exchangeResult(reply.Data)
		}
	}
	msg, err := b.nc.RequestWithContext(ctx, subject, raw)
	if err != nil {
		return result, err
	}
	return exchangeResult(msg.Data)
}

// Use a private sub-subject so a multiplexed request subscription can
// never consume one of these parts. Losing the final part only costs a read.
func (b *Bus) checkpoint(ctx context.Context, subject string, raw []byte) (connector.Result, error) {
	var result connector.Result
	inbox := b.nc.NewRespInbox() + ".checkpoint"
	sub, err := b.nc.SubscribeSync(inbox)
	if err != nil {
		return result, err
	}
	defer unsubscribe(sub)
	if err = b.nc.PublishRequest(subject, inbox, raw); err != nil {
		return result, err
	}
	var t transfer
	for {
		m, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return result, err
		}
		data, bad := t.receive(m)
		if bad {
			return result, errors.New("invalid checkpoint response")
		}
		if data != nil {
			return exchangeResult(data)
		}
	}
}

func parts(subject string, raw []byte) iter.Seq2[bool, *nats.Msg] {
	return func(yield func(bool, *nats.Msg) bool) {
		hash := sha256.Sum256(raw)
		digest, size := hex.EncodeToString(hash[:]), strconv.Itoa(len(raw))
		for off := 0; off < len(raw); off += partSize {
			m := nats.NewMsg(subject)
			m.Header.Set("Snapshot", digest)
			m.Header.Set("Offset", strconv.Itoa(off))
			m.Header.Set("Size", size)
			m.Data = raw[off:min(off+partSize, len(raw))]
			if !yield(off+partSize < len(raw), m) {
				return
			}
		}
	}
}

func exchangeResult(data []byte) (connector.Result, error) {
	var result connector.Result
	if json.Unmarshal(data, &result, json.RejectUnknownMembers(true)) != nil || !result.OK {
		return result, errors.New("connector request rejected")
	}
	return result, nil
}

const partSize = 512 << 10
const maxSnapshot = 32 << 20

// One bounded assembly per connector. Only a complete
// ordered snapshot with the advertised digest can reach SQL.
type transfer struct {
	digest string
	data   []byte
}

func (t *transfer) receive(m *nats.Msg) ([]byte, bool) {
	key := m.Header.Get("Snapshot")
	if key == "" {
		return m.Data, len(m.Data) > partSize
	}
	n, e1 := strconv.Atoi(m.Header.Get("Size"))
	off, e2 := strconv.Atoi(m.Header.Get("Offset"))
	if e1 != nil || e2 != nil || n <= partSize || n > maxSnapshot || off < 0 || off >= n || len(key) != 64 || len(m.Data) != min(partSize, n-off) {
		return nil, true
	}
	if off == 0 {
		*t = transfer{digest: key}
	}
	if t.digest != key || len(t.data) != off {
		return nil, true
	}
	t.data = append(t.data, m.Data...)
	if len(t.data) < n {
		return nil, false
	}
	raw := t.data
	*t = transfer{}
	digest := sha256.Sum256(raw)
	return raw, hex.EncodeToString(digest[:]) != key
}

func (b *Bus) ServeConnectors(ctx context.Context, apply connector.Exchange, ready func()) error {
	uploads := map[string]*transfer{}
	inbox := make(chan *nats.Msg, 128)
	sub, err := b.nc.ChanQueueSubscribe(ingress+"*", "connectors", inbox)
	if err != nil {
		return err
	}
	defer unsubscribe(sub)
	if err = b.nc.FlushTimeout(3 * time.Second); err != nil {
		return err
	}
	ready()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg := <-inbox:
			if msg == nil {
				return nats.ErrConnectionClosed
			}
			id := strings.TrimPrefix(msg.Subject, ingress)
			if !connector.ValidName(id) || !strings.HasPrefix(msg.Reply, replies+id+".") {
				continue
			}
			var call connector.Call
			t := uploads[id]
			if t == nil {
				t = &transfer{}
				uploads[id] = t
			}
			payload, invalid := t.receive(msg)
			if invalid || payload != nil {
				delete(uploads, id)
			} else {
				_ = msg.Respond([]byte("more"))
				continue
			}
			if invalid || json.Unmarshal(payload, &call, json.RejectUnknownMembers(true)) != nil || agenttools.Provider(call.Account.ID) != id {
				_ = msg.Respond([]byte("{}"))
				continue
			}
			bounded, stop := context.WithTimeout(ctx, 4*time.Second)
			result, err := apply(bounded, call)
			stop()
			if err != nil {
				result = connector.Result{}
			}
			raw, _ := json.Marshal(result)
			switch {
			case len(raw) <= partSize:
				_ = msg.Respond(raw)
			case call.Resume && len(raw) <= maxSnapshot:
				for _, m := range parts(msg.Reply, raw) {
					if msg.RespondMsg(m) != nil {
						break
					}
				}
			default:
				_ = msg.Respond([]byte("{}"))
			}
		}
	}
}
