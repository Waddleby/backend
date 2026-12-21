package bus

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

const events = "waddleby.events."

func lane(e connector.Event) string {
	if e.Critical || len(e.Items) == 1 && e.Items[0].Critical {
		return "critical"
	}
	if len(e.Items) == 1 && e.Items[0].Priority {
		return "priority"
	}
	return "routine"
}

// Deliver separates durable observations from ephemeral inventory, write
// claims and receipts. Never replay a claim through a durable consumer.
func (b *Bus) Deliver(ctx context.Context, c connector.Call) (connector.Result, error) {
	if c.Event == nil {
		return b.Exchange(ctx, c)
	}
	if !c.Account.Valid() || !c.Event.Valid() || c.Receipt != nil || c.Resume || c.Read != nil || c.Heartbeat || c.Gap != "" {
		return connector.Result{}, errors.New("invalid observation")
	}
	e := *c.Event
	if len(e.Items) == 0 {
		return connector.Result{OK: true}, b.publishEvent(ctx, c.Account, e)
	}
	// Split before publishing. A critical edge cannot promote its neighbors
	// or wait for a full routine stream. Partial retries use the same IDs.
	for _, critical := range []bool{true, false} {
		for _, o := range e.Items {
			if o.Critical != critical {
				continue
			}
			if err := b.publishEvent(ctx, c.Account, connector.Event{ID: o.ID, Text: "Observation", Items: []connector.Observation{o}}); err != nil {
				return connector.Result{}, err
			}
		}
	}
	return connector.Result{OK: true}, nil
}

type observation struct {
	Account connector.Account `json:"account"`
	Event   connector.Event   `json:"event"`
}

func (b *Bus) publishEvent(ctx context.Context, a connector.Account, e connector.Event) error {
	identity := connector.Account{ID: a.ID, User: a.User}
	// Preserve sender-specific preferences without shipping the entire inbox.
	if agenttools.Provider(a.ID) == "google" && len(e.Items) == 1 && strings.HasPrefix(e.Items[0].Resource, "mail:") {
		o := e.Items[0]
		for _, r := range a.Resources {
			if r.ID == o.Resource && r.Version == o.Version {
				identity.Resources = []connector.Resource{r}
				break
			}
		}
	}
	data, err := json.Marshal(observation{identity, e})
	if err != nil {
		return err
	}
	key := sha256.Sum256([]byte(a.ID + "\x00" + a.User + "\x00" + e.ID))
	call, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	_, err = b.js.Publish(call, events+agenttools.Provider(a.ID)+"."+lane(e), data, jetstream.WithMsgID(fmt.Sprintf("%x", key)))
	return err
}

type Ingest func(context.Context, connector.Account, connector.Event, time.Time) error

// ServeEvents has a separate backlog and consumer per urgency. A confirmed
// SQL commit precedes every ACK. Redelivery is safe across the commit/ACK gap.
func (b *Bus) ServeEvents(ctx context.Context, ingest Ingest) error {
	group, ctx := errgroup.WithContext(ctx)
	for _, kind := range []string{"critical", "priority", "routine"} {
		group.Go(func() error {
			err := b.consumeLane(ctx, kind, ingest)
			// Shutdown can arrive while another lane is still binding its consumer.
			// Treat that like cancellation while waiting for the next event.
			if errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled) {
				return nil
			}
			return err
		})
	}
	return group.Wait()
}

func (b *Bus) consumeLane(ctx context.Context, kind string, ingest Ingest) error {
	name := "WADDLEBY_EVENTS_" + strings.ToUpper(kind)
	size := int64(32 << 20)
	if kind == "routine" {
		size = 128 << 20
	}
	stream, err := b.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name: name, Subjects: []string{events + "*." + kind}, Retention: jetstream.WorkQueuePolicy, Storage: jetstream.FileStorage,
		MaxAge: 24 * time.Hour, MaxBytes: size, MaxMsgSize: 32 << 10, Discard: jetstream.DiscardNew, Duplicates: 2 * time.Minute})
	if err != nil {
		return fmt.Errorf("prepare %s: %w", name, err)
	}
	consumer, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: "ingest", AckPolicy: jetstream.AckExplicitPolicy, AckWait: 30 * time.Second, MaxAckPending: 64})
	if err != nil {
		return fmt.Errorf("prepare %s consumer: %w", kind, err)
	}
	iter, err := consumer.Messages(jetstream.PullMaxMessages(16))
	if err != nil {
		return err
	}
	defer releaseFetched(iter)
	for ctx.Err() == nil {
		m, err := iter.Next(jetstream.NextContext(ctx))
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			_ = m.Nak()
			return nil
		}
		var ev observation
		md, err := m.Metadata()
		if err != nil || json.Unmarshal(m.Data(), &ev, json.RejectUnknownMembers(true)) != nil || !ev.Account.Valid() || len(ev.Account.Operations) > 0 || len(ev.Account.Resources) > 1 || !ev.Event.Valid() || len(ev.Event.Items) > 1 || lane(ev.Event) != kind || m.Subject() != events+agenttools.Provider(ev.Account.ID)+"."+kind {
			slog.Warn("invalid connector observation", "lane", kind)
			_ = m.Term()
			continue
		}
		call, cancel := context.WithTimeout(ctx, 8*time.Second)
		err = ingest(call, ev.Account, ev.Event, md.Timestamp)
		cancel()
		if errors.Is(err, connector.ErrRetired) {
			_ = m.Term()
			continue
		}
		if err != nil {
			_ = m.NakWithDelay(2 * time.Second)
			if md.NumDelivered == 1 {
				slog.Warn("connector ingestion deferred", "lane", kind)
			}
			continue
		}
		_ = m.Ack()
	}
	return nil
}

// Stop discards prefetched deliveries and leaves them leased until AckWait.
// Unsubscribe first, then release buffered work for the replacement worker.
// If the broker is down the normal redelivery timeout remains authoritative.
func releaseFetched(iter jetstream.MessagesContext) {
	iter.Drain()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		m, err := iter.Next(jetstream.NextContext(ctx))
		if err != nil {
			return
		}
		_ = m.Nak()
	}
}
