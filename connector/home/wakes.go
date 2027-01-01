package home

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/connector"
)

const (
	// Discrete activity settles for a minute. Readings are far more frequent
	// and rarely matter alone, so they are grouped for hours.
	debounce  = time.Minute
	telemetry = 6 * time.Hour
	// Allow for a clock that differs from Home Assistant's.
	skew = time.Minute
	// Bound what waits for an unavailable worker.
	urgentLimit, regularLimit = 512, 8
)

// Numeric extremes help distinguish a spike from routine drift.
type readingsRange struct {
	low, high float64
	unit      string
}

type observation struct {
	at                                       time.Time
	reading                                  *readingsRange
	item                                     connector.Observation
	entity, contextID, before, after, class  string
	telemetry, important, urgent, diagnostic bool
}

type latest struct {
	initial   string
	first     observation // The first change, while a later one may hide it.
	reading   *readingsRange
	item      connector.Observation
	since     time.Time
	count     int
	telemetry bool
}

// Discrete activity and telemetry have separate clocks. A lamp changing
// should not empty six hours of sensor readings into the inference queue.
type batch struct {
	due, first, settle, readings time.Time
	pending                      map[string]latest
}

func (o observation) sample() *connector.Sample {
	if o.important || o.diagnostic {
		return nil
	}
	if strings.HasPrefix(o.entity, "light.") {
		// A dimmable lamp adds its brightness, as in on (60%).
		before, _, _ := strings.Cut(o.before, " ")
		after, _, _ := strings.Cut(o.after, " ")
		if (before == "on" || before == "off") && (after == "on" || after == "off") {
			return &connector.Sample{Kind: "light-" + after, Changes: 1}
		}
		return nil
	}
	r := o.reading
	if r == nil || !strings.HasPrefix(o.entity, "sensor.") {
		return nil
	}
	s := connector.Sample{Low: r.low, High: r.high, Changes: 1}
	switch {
	case o.class == "temperature" && r.unit == "°C":
		s.Kind = "celsius"
	case o.class == "temperature" && r.unit == "°F":
		s.Kind = "fahrenheit"
	case o.class == "humidity" && r.unit == "%":
		s.Kind = "humidity"
	case o.class == "illuminance" && r.unit == "lx":
		s.Kind = "illuminance"
	default:
		return nil
	}
	if !s.Valid() {
		return nil
	}
	return &s
}

func (b *batch) add(o observation, now time.Time) {
	if b.pending == nil {
		b.pending = make(map[string]latest)
	}
	next := b.pending[o.entity]
	if next.item.ID == o.item.ID {
		return // the same change, live and from history
	}
	// Only plain light state is reversible by default. Switches can drive
	// appliances, and sensor excursions and incidents are meaningful.
	if strings.HasPrefix(o.entity, "light.") {
		if next.count == 0 && available(o.before) {
			next.initial = o.before
		}
		if !available(o.after) {
			next.initial = ""
		}
		if next.initial != "" && next.initial == o.after {
			delete(b.pending, o.entity)
			return
		}
	}
	// An attribute update must not demote a pending state transition.
	next.telemetry = o.telemetry && (next.count == 0 || next.telemetry)
	if o.reading != nil && next.reading != nil && o.reading.unit == next.reading.unit {
		next.reading.low = min(next.reading.low, o.reading.low)
		next.reading.high = max(next.reading.high, o.reading.high)
	} else {
		next.reading = o.reading
	}
	if o.contextID != "" {
		o.item.Related = hash(o.contextID)[:16]
	}
	v := o.sample()
	if v != nil && next.count > 0 {
		// Mixed, unknown and unavailable transitions never qualify.
		lamp := strings.HasPrefix(v.Kind, "light-")
		if next.item.Sample == nil || !lamp && (next.item.Sample.Kind != v.Kind || next.reading == nil) {
			v = nil
		} else {
			if !lamp {
				v.Low, v.High = next.reading.low, next.reading.high
			}
			v.Changes = next.count + 1
		}
	}
	o.item.Sample = v
	if next.count == 0 || o.at.Before(next.since) {
		next.since, next.first = o.at, o
	}
	// A change recovered from history can be older than the pending one.
	if next.count == 0 || !o.at.Before(next.item.At) {
		next.item = o.item
	}
	next.count++
	b.pending[o.entity] = next
	if next.telemetry {
		if b.readings.IsZero() {
			b.readings = now.Add(telemetry)
		}
	} else {
		if b.first.IsZero() {
			b.first = now
		}
		b.settle = now.Add(debounce)
		if limit := b.first.Add(3 * debounce); b.settle.After(limit) {
			b.settle = limit
		}
	}
	b.schedule(b.ready(next))
}

func (b *batch) ready(item latest) time.Time {
	if item.telemetry {
		return b.readings
	}
	return b.settle
}

func (b *batch) schedule(at time.Time) {
	if b.due.IsZero() || at.Before(b.due) {
		b.due = at
	}
}

func (b *batch) flush(now time.Time) connector.Event {
	b.due = time.Time{}
	var changes, sensors []string
	for id, item := range b.pending {
		switch at := b.ready(item); {
		case at.After(now):
			b.schedule(at)
		case item.telemetry:
			sensors = append(sensors, id)
		default:
			changes = append(changes, id)
		}
	}
	if !b.settle.After(now) {
		b.first = time.Time{}
	}
	if !b.readings.After(now) {
		b.readings = time.Time{}
	}
	if len(changes) > 0 {
		slices.Sort(changes)
		if len(sensors) > 0 {
			b.readings = now
			b.schedule(now)
		}
		return b.pack(changes, now)
	}
	if len(sensors) == 0 {
		return connector.Event{}
	}
	slices.Sort(sensors)
	return b.pack(sensors, now)
}

const grouped = "Grouped Home Assistant updates. Only the latest transition per entity is shown."

func (b *batch) pack(keys []string, now time.Time) connector.Event {
	var body strings.Builder
	body.WriteString(grouped)
	sum := sha256.New()
	var observations []connector.Observation
	for _, key := range keys {
		item := b.pending[key]

		line := fmt.Sprintf("\n%d change(s). %s", item.count, item.item.Text)
		if r := item.reading; r != nil && item.count > 1 {
			line += fmt.Sprintf(" Observed range %g to %g.", r.low, r.high)
		}
		// Opened and shut again within a minute. Only the end would remain.
		if item.first.item.ID != item.item.ID && telling(key, item.first.class) && !item.first.telemetry {
			line += connector.EarlierChange + item.first.item.Text
		}
		// End a full batch before the transport's encoded event limit.
		candidate := connector.Event{ID: strings.Repeat("0", 64), Text: body.String() + line}
		candidate.Items = observations
		o := item.item
		o.Text = strings.TrimSpace(line)
		candidate.Items = append(observations, o)
		if !candidate.Valid() {
			b.schedule(now)
			break
		}
		observations = candidate.Items
		_, _ = fmt.Fprintln(sum, item.item.ID)
		body.WriteString(line)
		delete(b.pending, key)
	}
	return connector.Event{ID: fmt.Sprintf("%x", sum.Sum(nil)), Text: body.String(), Items: observations}
}

// Progress outlives a connection. What the worker has not accepted stays
// here, and the cursor never passes it, so history can rebuild it after a
// restart.
type progress struct {
	mu              sync.Mutex
	at              time.Time
	batch           batch
	urgent, regular []connector.Event
	changed         chan struct{}
}

func (p *progress) since() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.at
}

// withdraw drops what was waiting for the worker about something that is left
// out now. A device that is only missing keeps its changes. No session delivers
// anything at that time.
func (p *progress) withdraw(shared *scope) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hidden := func(id string) bool { return len(shared.hidden([]string{id})) > 0 }
	maps.DeleteFunc(p.batch.pending, func(id string, _ latest) bool { return hidden(id) })
	for _, list := range []*[]connector.Event{&p.urgent, &p.regular} {
		var kept []connector.Event
		for _, e := range *list {
			items := slices.DeleteFunc(slices.Clone(e.Items), func(o connector.Observation) bool { return hidden(o.Resource) })
			if len(items) == 0 {
				continue
			}
			if len(items) < len(e.Items) {
				e.Items, e.Text = items, grouped
				ids := make([]string, len(items))
				for i, o := range items {
					e.Text += "\n" + o.Text
					ids[i] = o.ID
				}
				e.ID = hash(ids...)
			}
			kept = append(kept, e)
		}
		*list = kept
	}
}

// Caller holds mu.
func (p *progress) notify() chan struct{} {
	if p.changed == nil {
		p.changed = make(chan struct{})
	}
	return p.changed
}
func (p *progress) signal() {
	close(p.notify())
	p.changed = nil
}

func (p *progress) advance(now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := now.Add(-skew)
	hold := func(t time.Time) {
		if t = t.Add(-time.Second); t.Before(at) {
			at = t
		}
	}
	for _, item := range p.batch.pending {
		hold(item.since)
	}
	for _, list := range [][]connector.Event{p.urgent, p.regular} {
		for _, e := range list {
			for _, o := range e.Items {
				hold(o.At)
			}
		}
	}
	if at.After(p.at) {
		p.at = at
	}
	return p.at
}

func (c *Client) publish(ctx context.Context, client connector.Client, in <-chan observation) error {
	p := &c.progress
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return p.deliver(ctx, client, &p.urgent) })
	group.Go(func() error { return p.deliver(ctx, client, &p.regular) })
	group.Go(func() error { return c.collect(ctx, in) })
	return group.Wait()
}

// Deliver removes an event only after the worker has stored it.
func (p *progress) deliver(ctx context.Context, client connector.Client, list *[]connector.Event) error {
	for ctx.Err() == nil {
		p.mu.Lock()
		if len(*list) == 0 {
			changed := p.notify()
			p.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		event := (*list)[0]
		p.mu.Unlock()
		if err := client.Publish(ctx, event); err != nil {
			if errors.Is(err, connector.ErrRetired) {
				return err
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			continue
		}
		p.mu.Lock()
		*list = (*list)[1:]
		p.signal()
		p.mu.Unlock()
	}
	return nil
}

func (c *Client) collect(ctx context.Context, in <-chan observation) error {
	p := &c.progress
	save := time.NewTicker(time.Minute)
	defer save.Stop()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-save.C:
			if at := p.advance(time.Now()); c.cfg.Save != nil {
				c.cfg.Save(at)
			}
		case o := <-in:
			if !c.sees(o.entity) || !o.accepted() || c.cfg.All && !o.notable() || c.echo.own(o.contextID) {
				continue
			}
			p.mu.Lock()
			if o.urgent {
				o.item.Critical, o.item.Priority = true, true
				delete(p.batch.pending, o.entity)
				for len(p.urgent) >= urgentLimit {
					changed := p.notify()
					p.mu.Unlock()
					select {
					case <-ctx.Done():
						return nil
					case <-changed:
					}
					p.mu.Lock()
				}
				p.urgent = append(p.urgent, connector.Event{ID: o.item.ID, Text: o.item.Text, Items: []connector.Observation{o.item}})
				p.signal()
			} else {
				p.batch.add(o, time.Now())
			}
			if due := p.batch.due; !due.IsZero() {
				timer.Reset(time.Until(due))
			}
			p.mu.Unlock()
		case <-timer.C:
			p.mu.Lock()
			if len(p.regular) >= regularLimit {
				// Keep merging changes per device while the worker catches up.
				p.mu.Unlock()
				timer.Reset(5 * time.Second)
				continue
			}
			if now := time.Now(); !p.batch.due.IsZero() && !p.batch.due.After(now) {
				if event := p.batch.flush(now); event.ID != "" {
					p.regular = append(p.regular, event)
					p.signal()
				}
			}
			if due := p.batch.due; !due.IsZero() {
				timer.Reset(time.Until(due))
			}
			p.mu.Unlock()
		}
	}
}
