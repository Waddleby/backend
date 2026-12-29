// Package bus carries ephemeral inference traffic and acknowledged results.
// No database login, prompt history or ChatGPT login lives in NATS configuration.
package bus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

const (
	Sync         = "waddleby.v1.sync"
	Preview      = "waddleby.v1.preview."
	previewReset = Preview + "reset"
	infer        = "waddleby.v1.infer."
	control      = "waddleby.v1.control."
	result       = "waddleby.v1.result."
	delta        = "waddleby.v1.delta."
)

type Bus struct {
	Metrics *telemetry.Metrics
	nc      *nats.Conn
	js      jetstream.JetStream
	results jetstream.Stream
}

func Connect(url, role, password string) (*Bus, error) {
	prefix := "_INBOX"
	if role == "agent" {
		prefix = "_WADDLEBY_AGENT"
	}
	if id, ok := strings.CutPrefix(role, "connector_"); ok {
		prefix = replies + id
	}
	nc, err := nats.Connect(url, nats.CustomInboxPrefix(prefix), nats.Name("waddleby-"+role), nats.UserInfo(role, strings.TrimSpace(password)), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second), nats.ReconnectBufSize(-1), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		slog.Warn("bus error", "reason", telemetry.Reason(err))
	}))
	if err != nil {
		return nil, err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return &Bus{nc: nc, js: js}, nil
}

func (b *Bus) Observe(m *telemetry.Metrics) {
	b.Metrics = m
	m.NATS(b.IsConnected, func() uint64 { return b.nc.Stats().Reconnects })
	b.nc.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { m.Warn("nats", err) })
	b.nc.SetDisconnectErrHandler(func(_ *nats.Conn, err error) {
		if err != nil {
			m.Warn("nats", err)
		}
	})
}

func (b *Bus) Close()            { b.nc.Close() }
func (b *Bus) IsConnected() bool { return b.nc.IsConnected() }

func (b *Bus) Notify() { _ = b.nc.Publish(Sync, nil) }

func (b *Bus) progress(subject string, p turn.Progress) {
	if !p.Valid() {
		return
	}
	msg := nats.NewMsg(subject)
	msg.Header.Set("Waddleby-Progress", string(p.Phase))
	if p.Activity != "" {
		msg.Header.Set("Waddleby-Activity", string(p.Activity))
	}
	_ = b.nc.PublishMsg(msg)
}

func progressOf(h nats.Header) turn.Progress {
	return turn.Progress{Phase: turn.Phase(h.Get("Waddleby-Progress")), Activity: turn.Activity(h.Get("Waddleby-Activity"))}
}

func (b *Bus) Preview(id, text string) { _ = b.nc.Publish(Preview+id, []byte(text)) }

// Attach registers hints only. Subscribers recover missed hints from SQL.
func (b *Bus) Attach(invalidate func(), preview func(string, string, turn.Progress)) error {
	b.nc.SetReconnectHandler(func(*nats.Conn) {
		if preview == nil {
			// An API that stayed connected missed both clears and commits.
			// Clients recover completed replies from history.
			_ = b.nc.Publish(previewReset, nil)
			b.Notify()
			return
		}
		// Open sockets may have missed preview clears and SQL changes.
		preview("", "", turn.Progress{})
		invalidate()
	})
	if _, err := b.nc.Subscribe(Sync, func(*nats.Msg) { invalidate() }); err != nil {
		return err
	}
	if preview != nil {
		if _, err := b.nc.Subscribe(Preview+"*", func(m *nats.Msg) {
			if m.Subject == previewReset {
				preview("", "", turn.Progress{})
				return
			}
			preview(strings.TrimPrefix(m.Subject, Preview), string(m.Data), progressOf(m.Header))
		}); err != nil {
			return err
		}
	}
	return b.nc.FlushTimeout(3 * time.Second)
}

func (b *Bus) Prepare(ctx context.Context) error {
	var err error
	b.results, err = b.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: "WADDLEBY_RESULT", Subjects: []string{result + "*"}, Storage: jetstream.FileStorage, MaxAge: 10 * time.Minute, MaxBytes: 64 << 20, Discard: jetstream.DiscardNew, Duplicates: time.Minute})
	return err
}

// notBrowsing is the answer to an action that the worker can't read or do.
var notBrowsing = turn.BrowserView{Problem: "The browser is not available.", Stop: true}

// One monitor per attempt. Sequence numbers let the agent reject duplicate
// steering after a reconnect while the SQL inbox retains all original input.
func (b *Bus) Turn(ctx context.Context, r turn.Request, updates <-chan turn.Update, preview func(string)) (turn.Answer, error) {
	var a turn.Answer
	if r.ID == "" {
		var id [16]byte
		rand.Read(id[:])
		r.ID = hex.EncodeToString(id[:])
	}
	if !validAttempt(r.ID) {
		return a, errors.New("invalid attempt identifier")
	}
	ctx, cancel := r.Bound(ctx, 130*time.Second)
	defer cancel()
	if b.results == nil {
		return a, errors.New("worker result stream is not prepared")
	}
	r.AdmitBefore = time.Now().Add(4 * time.Second).UnixMilli()
	if deadline, ok := ctx.Deadline(); ok {
		r.AdmitBefore = min(deadline.UnixMilli(), r.AdmitBefore)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return a, err
	}
	frames := make(chan *nats.Msg, 256)
	sub, err := b.nc.ChanSubscribe(delta+r.ID, frames)
	if err != nil {
		return a, err
	}
	defer unsubscribe(sub)
	lane := "background"
	if r.Interactive {
		lane = "interactive"
	}
	start := time.Now()
	// Stop even when the acknowledgement is lost. The admission deadline
	// covers a queued request that has no control subscription yet.
	defer func() { _ = b.nc.Publish(control+r.ID, []byte("stop")) }()
	accept, stop := context.WithDeadline(ctx, time.UnixMilli(r.AdmitBefore))
	m, err := b.nc.RequestWithContext(accept, infer+lane, raw)
	stop()
	if errors.Is(err, nats.ErrNoResponders) {
		b.Metrics.Count("admission", "no_responder")
		return a, errors.Join(turn.ErrBusy, turn.ErrNoAgent)
	}
	if err == nil && string(m.Data) == "busy" {
		b.Metrics.Count("admission", "busy")
		return a, turn.ErrBusy
	}
	if err != nil {
		return a, err
	}
	if string(m.Data) != "accepted" {
		b.Metrics.Count("admission", "rejected")
		return a, errors.New("agent unavailable")
	}
	b.Metrics.Count("admission", "accepted")
	slog.Debug("turn started", "attempt", r.ID, "lane", lane)
	tick := time.NewTicker(min(2*time.Second, aliveEvery))
	defer tick.Stop()
	var reads errgroup.Group
	reads.SetLimit(turn.ReadsAhead)
	defer func() { _ = reads.Wait() }()
	var firstPreview *int64
	var lookupFailed bool
	// Tell the agent that someone still waits, and notice when it is gone.
	heard, told := time.Now(), time.Time{}
	for {
		select {
		case <-ctx.Done():
			if lookupFailed && ctx.Err() == context.DeadlineExceeded {
				return a, errors.Join(ctx.Err(), errors.New("durable result lookup failed"))
			}
			return a, ctx.Err()
		case u, ok := <-updates:
			if !ok {
				updates = nil
				continue
			}
			data, err := json.Marshal(u)
			if err != nil {
				return a, err
			}
			if err = b.nc.Publish(control+r.ID, data); err != nil {
				// Stop advancing the applied sequence past an unsent input.
				updates = nil
				slog.Warn("steer delayed", "attempt", r.ID)
			}
			continue
		case f := <-frames:
			if f == nil {
				return a, nats.ErrConnectionClosed
			}
			if f.Reply != "" {
				if !strings.HasPrefix(f.Reply, "_WADDLEBY_AGENT.") {
					continue
				}
				if len(f.Data) > 0 && f.Data[0] == 'G' {
					var q turn.ToolQuery
					if !r.MCP || r.Invoke == nil || len(f.Data) > 32<<10 || json.Unmarshal(f.Data[1:], &q, json.RejectUnknownMembers(true)) != nil {
						_ = f.Respond(nil)
						continue
					}
					answer := func() error {
						out, e := r.Invoke(q)
						msg := nats.NewMsg(f.Reply)
						if category, ok := errors.AsType[turn.GatewayFailure](e); ok {
							msg.Header.Set("Waddleby-Failure", string(category))
						} else if e == nil {
							msg.Data = []byte(out)
						}
						_ = f.RespondMsg(msg)
						return nil
					}
					if !q.Ahead || !reads.TryGo(answer) {
						_ = answer()
					}
					continue
				}
				if len(f.Data) > 0 && f.Data[0] == 'B' {
					var q turn.BrowserAction
					view := notBrowsing
					if r.Browse && r.Act != nil && len(f.Data) <= 32<<10 && json.Unmarshal(f.Data[1:], &q, json.RejectUnknownMembers(true)) == nil {
						if out, e := r.Act(q); e == nil {
							view = out
						}
					}
					raw, _ := json.Marshal(view)
					_ = f.Respond(raw)
					continue
				}
				if len(f.Data) > 0 && f.Data[0] == 'A' {
					// A job takes minutes. The attempt has to stay alive meanwhile.
					go func() {
						var q turn.BrowserTask
						var out string
						if r.Browser && r.Ask != nil && len(f.Data) <= 8<<10 && json.Unmarshal(f.Data[1:], &q, json.RejectUnknownMembers(true)) == nil && q.Valid() {
							out, _ = r.Ask(q)
						}
						_ = f.Respond([]byte(out))
					}()
					continue
				}
				if len(f.Data) > 2048 {
					continue
				}
				// This subject exists only for the lifetime of one attempt.
				// Keep memory separate from the device snapshot query format.
				if len(f.Data) > 0 && f.Data[0] == 'M' {
					var q turn.MemoryQuery
					var raw []byte
					if r.Recall != nil && json.Unmarshal(f.Data[1:], &q, json.RejectUnknownMembers(true)) == nil {
						if result, e := r.Recall(q); e == nil {
							raw, _ = json.Marshal(result)
						}
					}
					_ = f.Respond(raw)
					continue
				}
				var q turn.SnapshotQuery
				if r.Lookup == nil || json.Unmarshal(f.Data, &q, json.RejectUnknownMembers(true)) != nil {
					continue
				}
				page, err := r.Lookup(q)
				if err != nil {
					// Fail the scoped lookup immediately, without disclosing a
					// database error or waiting out the agent's request timeout.
					_ = f.Respond(nil)
				} else {
					raw, err := json.Marshal(page)
					if err == nil {
						_ = f.Respond(raw)
					}
				}
				continue
			}
			heard = time.Now()
			if f.Header.Get(aliveHeader) != "" {
				continue
			}
			if f.Header.Get("Waddleby-Search") != "" {
				var queries []string
				if r.Research && !r.Monitor && r.Search != nil && len(f.Data) <= 16<<10 && json.Unmarshal(f.Data, &queries) == nil {
					r.Search(queries)
				}
				continue
			}
			if f.Header.Get("Waddleby-Visit") != "" {
				if r.Research && r.Visit != nil && len(f.Data) <= 253 {
					r.Visit(string(f.Data))
				}
				continue
			}
			if p := progressOf(f.Header); p.Phase != "" {
				if r.PreviewID != "" && p.Valid() {
					b.progress(Preview+r.PreviewID, p)
				}
				continue
			}
			if len(f.Data) > 0 {
				if firstPreview == nil {
					elapsed := time.Since(start)
					ms := elapsed.Milliseconds()
					firstPreview = &ms
					slog.Debug("first preview", "attempt", r.ID, "elapsed", elapsed)
				}
				if preview != nil && len(f.Data) <= 32<<10 {
					preview(string(f.Data))
				}
				continue
			}
		case <-tick.C:
			if r.Long && time.Since(told) >= aliveEvery {
				_ = b.nc.Publish(control+r.ID, []byte("alive"))
				told = time.Now()
			}
		}
		// Completion hints can be lost. Only read the acknowledged JetStream record.
		lookup, stop := context.WithTimeout(ctx, 2*time.Second)
		a, found, err := b.Result(lookup, r.ID, r.Tools)
		stop()
		if !found {
			// Retry the read only. A successful empty read clears a prior outage.
			if ctx.Err() == nil {
				lookupFailed = err != nil
			}
			if r.Long && time.Since(heard) > aliveWithin {
				return a, turn.ErrAgentGone
			}
			continue
		}
		a.Metrics.FirstPreviewMS = firstPreview
		if err != nil {
			return a, err
		}
		slog.Debug("turn returned", "attempt", r.ID, "lane", lane, "elapsed", time.Since(start),
			"accepted", len(a.Accepted), "tools", len(a.Proposals), "searches", a.Metrics.Searches,
			"reads", a.Metrics.Reads, "reported_tokens", a.Metrics.Tokens)
		return a, nil
	}
}

// A long request has no deadline. Each side sends a sign of life and gives up
// only when the other one has been silent for several of them.
const aliveHeader = "Waddleby-Alive"

// Tests shorten these before they start any request.
var (
	aliveEvery  = 20 * time.Second
	aliveWithin = 2 * time.Minute
)

func validAttempt(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// Result only reads a durable answer. No new inference is requested when the
// worker starts up or a completion hint goes missing. An invalid record is
// terminal and must never be mistaken for a delayed publication.
func (b *Bus) Result(ctx context.Context, id string, tools bool) (turn.Answer, bool, error) {
	var a turn.Answer
	if !validAttempt(id) || b.results == nil {
		return a, false, errors.New("invalid result lookup")
	}
	msg, err := b.results.GetLastMsgForSubject(ctx, result+id)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return a, false, nil
	}
	if err != nil {
		b.Metrics.Warn("result_lookup", err)
		return a, false, err
	}
	if raw := msg.Header.Get("Waddleby-Metrics"); raw != "" && len(raw) <= 1024 {
		var metrics turn.Metrics
		if json.Unmarshal([]byte(raw), &metrics) == nil {
			a.Metrics = metrics
		}
	}
	decodeErr := json.Unmarshal(msg.Data, &a, json.RejectUnknownMembers(true))
	failure := turn.Answer{Metrics: a.Metrics, Steps: a.Steps}
	switch msg.Header.Get("Waddleby-Failure") {
	case "overload":
		return failure, true, errors.Join(turn.ErrOverloaded, reported(msg.Header))
	case "timeout":
		return failure, true, errors.Join(turn.ErrFailed, context.DeadlineExceeded)
	case "provider":
		return failure, true, errors.Join(turn.ErrFailed, reported(msg.Header))
	case "lost":
		return failure, true, errors.Join(turn.ErrFailed, turn.ErrLost)
	case "gone":
		return failure, true, errors.Join(turn.ErrFailed, turn.ErrAgentGone)
	}
	if decodeErr != nil || len(a.Final) > 32<<10 || strings.TrimSpace(a.Final) == "" || strings.ContainsRune(a.Final, 0) || len(a.Proposals) > agenttools.Limit || (!tools && len(a.Proposals) > 0) {
		return failure, true, turn.ErrFailed
	}
	for _, p := range a.Proposals {
		if !p.Valid() {
			return failure, true, turn.ErrFailed
		}
	}
	return a, true, nil
}

// reported restores what the provider said. An older agent names no problem.
func reported(h nats.Header) error {
	p := turn.Problem(h.Get("Waddleby-Problem"))
	if !p.Valid() {
		return turn.ErrProvider
	}
	until, _ := time.Parse(time.RFC3339, h.Get("Waddleby-Until"))
	return &turn.ProviderError{Problem: p, Until: until}
}

type Run func(context.Context, turn.Request, <-chan turn.Update, func(string) error) (turn.Answer, error)

// Serve owns the subscription and all accepted turns. A single admission
// loop prevents a late callback from racing shutdown.
func (b *Bus) Serve(ctx context.Context, limit int, run Run, ready func()) error {
	if limit < 1 {
		return errors.New("agent capacity must be positive")
	}
	inbox := make(chan *nats.Msg, 256)
	sub, err := b.nc.ChanQueueSubscribe(infer+"*", "runtime", inbox)
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(limit)
	defer func() { _ = group.Wait() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		_ = sub.Unsubscribe()
		// Refuse queued requests which never acquired an execution slot.
		for len(inbox) > 0 {
			_ = (<-inbox).Respond([]byte("busy"))
		}
	}()
	if err = b.nc.FlushTimeout(3 * time.Second); err != nil {
		return err
	}
	if ready != nil {
		ready()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-inbox:
			if m == nil {
				return nats.ErrConnectionClosed
			}
			var r turn.Request
			if json.Unmarshal(m.Data, &r, json.RejectUnknownMembers(true)) != nil || !validAttempt(r.ID) || len(r.History) == 0 || r.Research && (r.Tools || r.Interactive || len(r.History) != 1) ||
				r.Browse && (r.Tools || r.Interactive || r.Research || r.MCP || r.Memory != nil || len(r.History) != 1) {
				b.Metrics.Count("admission", "invalid")
				_ = m.Respond([]byte("invalid"))
				continue
			}
			if time.Now().UnixMilli() >= r.AdmitBefore || ctx.Err() != nil || !group.TryGo(func() error { b.execute(ctx, m, r, run); return nil }) {
				b.Metrics.Count("admission", "busy")
				_ = m.Respond([]byte("busy"))
			}
		}
	}
}

func steeringHandler(changes chan<- turn.Update, cancel context.CancelFunc, alive func()) nats.MsgHandler {
	// NATS serializes callbacks for this subscription.
	var seq int64
	var overflow bool
	return func(msg *nats.Msg) {
		if string(msg.Data) == "stop" {
			cancel()
			return
		}
		if string(msg.Data) == "alive" {
			alive()
			return
		}
		if overflow {
			return
		}
		var u turn.Update
		if json.Unmarshal(msg.Data, &u) != nil || u.Seq <= seq || len(u.Body) > 16<<10 || strings.TrimSpace(u.Body) == "" {
			return
		}
		select {
		case changes <- u:
			seq = u.Seq
		default:
			// Keep an ordered prefix. The worker reconciles missing inputs
			// against SQL before committing the reply or any tool effects.
			overflow = true
		}
	}
}

func (b *Bus) execute(parent context.Context, m *nats.Msg, r turn.Request, run Run) {
	if r.Call || r.Tools && !r.Interactive {
		r.Long = false
	}
	ctx, cancel := r.Bound(parent, 125*time.Second)
	defer cancel()
	var heard atomic.Int64
	alive := func() { heard.Store(time.Now().UnixNano()) }
	alive()
	chatRead := (r.Home || r.Google || r.Workers || r.Browsed || r.Records || r.Context) && r.Interactive && r.Tools && !r.Research && !r.Connector
	investigation := r.Connector && r.Stage == turn.Investigate && !r.Tools && !r.Interactive && !r.Research
	if r.Memory != nil && !r.Research {
		r.Recall = func(q turn.MemoryQuery) (turn.MemoryPage, error) {
			var page turn.MemoryPage
			raw, err := json.Marshal(q)
			if err != nil {
				return page, err
			}
			read, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			reply, err := b.nc.RequestWithContext(read, delta+r.ID, append([]byte{'M'}, raw...))
			if err != nil {
				return page, err
			}
			err = json.Unmarshal(reply.Data, &page, json.RejectUnknownMembers(true))
			return page, err
		}
	}
	if r.MCP {
		r.Invoke = func(q turn.ToolQuery) (string, error) {
			raw, err := json.Marshal(q)
			if err != nil {
				return "", err
			}
			read, stop := context.WithTimeout(ctx, 22*time.Second)
			defer stop()
			msg, err := b.nc.RequestWithContext(read, delta+r.ID, append([]byte{'G'}, raw...))
			if err == nil && msg.Header.Get("Waddleby-Failure") != "" {
				return "", turn.GatewayFailure(msg.Header.Get("Waddleby-Failure"))
			}
			if err != nil || len(msg.Data) == 0 {
				return "", errors.New("gateway unavailable")
			}
			return string(msg.Data), nil
		}
	}
	if r.Browse {
		r.Act = func(q turn.BrowserAction) (turn.BrowserView, error) {
			ask := func() (view turn.BrowserView, err error) {
				raw, err := json.Marshal(q)
				if err != nil {
					return view, err
				}
				// A fact can need another model turn, and a page can be slow.
				act, stop := context.WithTimeout(ctx, 100*time.Second)
				defer stop()
				msg, err := b.nc.RequestWithContext(act, delta+r.ID, append([]byte{'B'}, raw...))
				if err != nil {
					return view, err
				}
				// During an update the worker can be newer and say more.
				return view, json.Unmarshal(msg.Data, &view)
			}
			view, err := ask()
			if err == nil && view.Stop && view.Problem == notBrowsing.Problem && (q.Doing != "" || q.Findings != nil || q.URLs != nil || q.Tab != "") {
				// An older worker refuses what it doesn't know before it does anything.
				// The job can go on without these fields. Then it answers a save or
				// a tab with a problem, and the job does without them.
				q.Doing, q.Findings, q.URLs, q.Tab = "", nil, nil, ""
				view, err = ask()
			}
			return view, err
		}
	}
	if r.Browser && r.Research && r.Long {
		r.Ask = func(q turn.BrowserTask) (string, error) {
			raw, err := json.Marshal(q)
			if err != nil {
				return "", err
			}
			msg, err := b.nc.RequestWithContext(ctx, delta+r.ID, append([]byte{'A'}, raw...))
			if err == nil && len(msg.Data) == 0 {
				err = errors.New("browser unavailable")
			}
			if err != nil {
				return "", err
			}
			return string(msg.Data), nil
		}
	}
	if chatRead || investigation {
		r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			var page turn.SnapshotPage
			raw, err := json.Marshal(q)
			if err != nil {
				return page, err
			}
			read, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			msg, err := b.nc.RequestWithContext(read, delta+r.ID, raw)
			if err != nil {
				return page, err
			}
			err = json.Unmarshal(msg.Data, &page, json.RejectUnknownMembers(true))
			return page, err
		}
	}
	changes := make(chan turn.Update, 32)
	sub, err := b.nc.Subscribe(control+r.ID, steeringHandler(changes, cancel, alive))
	if err != nil {
		b.Metrics.Count("admission", "busy")
		_ = m.Respond([]byte("busy"))
		return
	}
	defer unsubscribe(sub)
	if time.Now().UnixMilli() >= r.AdmitBefore || ctx.Err() != nil {
		b.Metrics.Count("admission", "busy")
		_ = m.Respond([]byte("busy"))
		return
	}
	if err = m.Respond([]byte("accepted")); err != nil {
		return
	}
	if r.Long {
		go func() {
			tick := time.NewTicker(aliveEvery)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				if time.Since(time.Unix(0, heard.Load())) > aliveWithin {
					cancel()
					return
				}
				msg := nats.NewMsg(delta + r.ID)
				msg.Header.Set(aliveHeader, "1")
				_ = b.nc.PublishMsg(msg)
			}
		}()
	}
	if r.Interactive {
		r.Report = func(p turn.Progress) { b.progress(delta+r.ID, p) }
	}
	if r.Research && !r.Monitor {
		r.Search = func(queries []string) {
			msg := nats.NewMsg(delta + r.ID)
			msg.Header.Set("Waddleby-Search", "1")
			msg.Data, _ = json.Marshal(queries)
			_ = b.nc.PublishMsg(msg)
		}
		r.Visit = func(host string) {
			msg := nats.NewMsg(delta + r.ID)
			msg.Header.Set("Waddleby-Visit", "1")
			msg.Data = []byte(host)
			_ = b.nc.PublishMsg(msg)
		}
	}
	stream := prefixStream{send: func(prefix string) error { return b.nc.Publish(delta+r.ID, []byte(prefix)) }}
	a, err := run(ctx, r, changes, stream.append)
	if err == nil {
		_ = stream.flush()
	}
	if err != nil {
		b.Metrics.Warn("agent", err)
		a = turn.Answer{Metrics: a.Metrics, Steps: a.Steps}
	}
	failure := ""
	switch {
	case r.Browse && err != nil && parent.Err() != nil:
		// The agent shuts down, such as for an update. A browser job can go on
		// with another one, because it looks at its page first.
		failure = "gone"
	case errors.Is(err, turn.ErrOverloaded):
		failure = "overload"
	case errors.Is(err, context.DeadlineExceeded):
		failure = "timeout"
	case errors.Is(err, turn.ErrProvider):
		failure = "provider"
	case errors.Is(err, turn.ErrLost):
		failure = "lost"
	}
	problem, _ := errors.AsType[*turn.ProviderError](err)
	raw, err := json.Marshal(a)
	if err != nil {
		return
	}
	// Report a terminal outcome even when shutdown cancelled the model.
	// Bound this final publish independently of the provider deadline.
	pub, stop := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer stop()
	msg := nats.NewMsg(result + r.ID)
	msg.Data = raw
	if failure != "" {
		msg.Header.Set("Waddleby-Failure", failure)
	}
	if (failure == "provider" || failure == "overload") && problem != nil {
		msg.Header.Set("Waddleby-Problem", string(problem.Problem))
		if !problem.Until.IsZero() {
			msg.Header.Set("Waddleby-Until", problem.Until.UTC().Format(time.RFC3339Nano))
		}
	}
	if a.Metrics != (turn.Metrics{}) {
		if data, err := json.Marshal(a.Metrics); err == nil && len(data) <= 1024 {
			msg.Header.Set("Waddleby-Metrics", string(data))
		}
	}
	for pub.Err() == nil {
		if _, err = b.js.PublishMsg(pub, msg, jetstream.WithMsgID(r.ID)); err == nil {
			b.Metrics.Count("publish", "ok")
			_ = b.nc.Publish(delta+r.ID, nil)
			return
		}
		select {
		case <-pub.Done():
			b.Metrics.Warn("publish", pub.Err())
			return
		case <-time.After(time.Second):
		}
	}
	b.Metrics.Warn("publish", pub.Err())
}

// Prefixes are self-contained so dropping a preview never corrupts later text.
// Publish the first delta immediately and coalesce subsequent bursts.
type prefixStream struct {
	text strings.Builder
	last time.Time
	sent int
	send func(string) error
}

func (s *prefixStream) append(delta string) error {
	if s.text.Len()+len(delta) > 32<<10 {
		return errors.New("preview exceeds reply limit")
	}
	s.text.WriteString(delta)
	if time.Since(s.last) >= 40*time.Millisecond {
		return s.flush()
	}
	return nil
}
func (s *prefixStream) flush() error {
	if s.sent == s.text.Len() {
		return nil
	}
	s.last = time.Now()
	if err := s.send(s.text.String()); err != nil {
		// Reconnect buffering is disabled. Leave the prefix unsent for
		// the next flush without aborting the authoritative generation.
		if errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, nats.ErrDisconnected) {
			return nil
		}
		return err
	}
	s.sent = s.text.Len()
	return nil
}

func unsubscribe(sub *nats.Subscription) { _ = sub.Unsubscribe() }
