// Package home follows the Home Assistant devices an owner picked, reads
// their history and runs one approved action at a time. It uses the official
// WebSocket API with the owner's token. Picking nothing shares nothing.
package home

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

// ID is the route for the one home whose live states the worker follows.
const ID = "homeassistant"

// DeviceLimit bounds a selection, the live snapshot and the settings request.
const DeviceLimit = 1000

var (
	ErrConfig      = errors.New("invalid Home Assistant address, token or device selection")
	ErrSignIn      = errors.New("rejected Home Assistant token")
	ErrUnavailable = errors.New("cannot reach Home Assistant")
	ErrRequest     = agenttools.ErrHomeRequest
	ErrDevice      = agenttools.ErrHomeDevice
	ErrAdmin       = agenttools.ErrHomeAdmin
	ErrChanged     = errors.New("device changed since the request")
	ErrRejected    = errors.New("request rejected by Home Assistant")
)

type Config struct {
	URL, Token string
	AllowHTTP  bool
	// Visible devices can be read. Controls is the subset that may be changed
	// after approval. Both are exact entity IDs, never patterns.
	Visible, Controls []string
	// All shares the whole home instead, now and later, except for Except.
	All    bool
	Except []Exception
	// Learn stores the exceptions with what they cover now. If it fails,
	// nothing is shared. Optional.
	Learn func([]Exception) error
	// Access holds the optional features the owner turned on. Anything that is
	// missing is off.
	Access map[string]string
	// Cursor is the time up to which every change was delivered.
	Cursor time.Time
	// Save stores a later cursor. Optional.
	Save func(time.Time)
}

type Client struct {
	cfg              Config
	http             *http.Client
	origin, endpoint string
	echo             echoes
	progress         progress
	// shared is what Pip may see right now. While a whole home is shared it is
	// nil until the current session knows which devices to leave out.
	shared atomic.Pointer[scope]
	// except is Except with what was learned since. Only Run uses it.
	except []Exception

	// refused remembers that Home Assistant rejected the token. Each further
	// try counts as a failed login there and can get this address banned. The
	// gateway makes a new client once the owner replaces the token.
	refused atomic.Bool
	// heard is when the worker last had news from Home Assistant, in Unix
	// nanoseconds, or when Run started to look for it. Without shared devices
	// it is when Home Assistant last answered.
	heard atomic.Int64
	// paused ends a break for requests outside the socket, in Unix nanoseconds.
	paused atomic.Int64

	// mu guards the live view of the current session.
	mu       sync.Mutex
	live     states
	labels   map[string]label
	services catalog
}

var entityID = regexp.MustCompile("^[a-z][a-z0-9_]*[.][a-z0-9_]+$")

// ValidDevice reports whether s is an exact entity ID.
func ValidDevice(s string) bool { return len(s) <= 100 && entityID.MatchString(s) }

// Origin identifies one Home Assistant server, or is empty if the address is
// not usable. It accepts the address of the MCP server used before.
func Origin(address string) string {
	raw := strings.TrimSuffix(strings.TrimRight(address, "/"), "/api/mcp")
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || len(u.Host) > 100 || u.User != nil || u.Path != "" || strings.ContainsAny(raw, "?#") || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

func New(cfg Config) (*Client, error) {
	origin := Origin(cfg.URL)
	secure := strings.HasPrefix(origin, "https://")
	if origin == "" || !secure && !cfg.AllowHTTP || cfg.Token == "" || len(cfg.Visible) > DeviceLimit || !agenttools.ValidHomeAccess(cfg.Access) {
		return nil, ErrConfig
	}
	c := &Client{origin: origin, cfg: cfg, except: cfg.Except, echo: echoes{until: map[string]time.Time{}}}
	if cfg.All {
		if len(cfg.Visible)+len(cfg.Controls) > 0 || slices.ContainsFunc(cfg.Except, func(e Exception) bool { return !e.Valid() }) {
			return nil, ErrConfig
		}
	} else {
		picked := &scope{visible: map[string]bool{}, control: map[string]bool{}}
		for _, id := range cfg.Visible {
			if !ValidDevice(id) || picked.visible[id] {
				return nil, ErrConfig
			}
			picked.visible[id] = true
		}
		for _, id := range cfg.Controls {
			if !picked.visible[id] || picked.control[id] {
				return nil, ErrConfig
			}
			picked.control[id] = true
		}
		c.shared.Store(picked)
	}
	c.endpoint = "ws" + strings.TrimPrefix(c.origin, "http") + "/api/websocket"
	c.http = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c.progress.at = cfg.Cursor
	return c, nil
}

func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live != nil
}

// offlineAfter leaves time for a restart of either side.
const offlineAfter = time.Minute

// Offline reports that nothing gets from Home Assistant to the worker, no
// matter which of them is missing.
func (c *Client) Offline() bool {
	at := c.heard.Load()
	return at > 0 && time.Since(time.Unix(0, at)) > offlineAfter
}

func (c *Client) show(m states, labels map[string]label, services catalog) {
	c.mu.Lock()
	c.live, c.labels, c.services = m, labels, services
	c.mu.Unlock()
}

// Run follows the shared devices until ctx ends. It returns early only if the
// token is refused, since repeating that can lock the owner out.
func (c *Client) Run(ctx context.Context, exchange connector.Exchange) error {
	if exchange == nil {
		return ErrConfig
	}
	// Home Assistant reads a missing or empty device list as every device.
	session := func(ctx context.Context) error { return c.session(ctx, exchange) }
	if !c.cfg.All && len(c.scope().visible) == 0 {
		if len(c.cfg.Access) == 0 {
			<-ctx.Done()
			return nil
		}
		session = c.linger
	}
	c.heard.Store(time.Now().UnixNano())
	delay := retryAfter
	for ctx.Err() == nil {
		start := time.Now()
		err := session(ctx)
		c.show(nil, nil, nil)
		if c.cfg.All {
			c.shared.Store(nil)
		}
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, errMoved) {
			// Share nothing until the registry settles and is read again.
			select {
			case <-ctx.Done():
			case <-time.After(settle):
			}
			continue
		}
		if errors.Is(err, ErrSignIn) || errors.Is(err, connector.ErrRetired) {
			return err
		}
		if time.Since(start) > time.Minute {
			delay = retryAfter
		}
		slog.Warn("Home Assistant unavailable, reconnecting", "error", err, "delay", delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
	return nil
}

// linger only finds out whether Home Assistant answers. The optional features
// connect on their own when they are used, so nobody else would notice.
func (c *Client) linger(ctx context.Context) error {
	setup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s, err := c.dial(setup)
	if err != nil {
		return err
	}
	defer s.close()
	alive := func() { c.heard.Store(time.Now().UnixNano()) }
	alive()
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return s.keepAlive(ctx, alive) })
	group.Go(func() error {
		for { // an answer to a ping only arrives while something reads
			if _, err := s.receive(ctx); err != nil {
				return err
			}
		}
	})
	return group.Wait()
}

// Tests wait less.
var (
	retryAfter, snapshotEvery = time.Second, 5 * time.Second
	// settle follows a change that can hide something. A device that is only
	// new can wait for others that arrive with it.
	settle, newDevices = time.Second, 30 * time.Second
	// Some integrations, such as weather warnings, add entities all the time.
	betweenLooks = 5 * time.Minute
)

// Queued events expire on the server after a day. Older history is noise.
const historyWindow = 24 * time.Hour

func (c *Client) session(parent context.Context, exchange connector.Exchange) error {
	setup, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	s, err := c.dial(setup)
	if err != nil {
		return err
	}
	defer s.close()
	shared, m, err := c.open(setup, s)
	if err != nil {
		return err
	}
	services := catalog{}
	if len(shared.control) > 0 {
		if err := s.call(setup, "get_services", nil, &services); err != nil {
			return err
		}
	}
	account := connector.Account{ID: ID, User: s.user}
	var watches watchBuffer
	// The owner may have shared more before, picked one by one or not. Until the
	// first inventory names what is hidden now, the worker uses nothing.
	result, err := exchange(setup, connector.Call{Account: account, Resume: true})
	if err != nil {
		return err
	}
	withdrawn := shared.hidden(result.Waiting)
	past := m
	if c.cfg.All {
		// Most of a whole home changes all the time. Only what is watched or can
		// start a check is worth its history.
		watches.watch(result.Watched)
		past = m.notable(watches.predicates)
	}
	// Subscribe first, then look back, so nothing falls in between.
	since := c.progress.since()
	missed, complete, err := s.missed(setup, since, past, watches.predicates)
	if err != nil {
		return err
	}
	cancel()
	c.show(m, shared.labels, services)

	client := connector.Client{Account: account, Exchange: exchange}
	queue := make(chan observation, 256)
	group, ctx := errgroup.WithContext(parent)
	group.Go(func() error { return s.keepAlive(ctx, func() {}) })
	group.Go(func() error { return c.publish(ctx, client, queue) })

	mu := &c.mu
	covered := since
	var reports map[string]time.Time
	gap := ""
	if !complete {
		covered, gap = time.Time{}, "reconnect"
	}
	keep := func(o observation) {
		if watches.add(o) {
			covered, gap = time.Time{}, "overflow"
		}
	}
	for i := range missed {
		missed[i].diagnostic = c.quiet(shared.labels[missed[i].entity])
		keep(missed[i])
	}
	forward := func(list []observation) {
		for _, o := range list {
			select {
			case queue <- o:
			case <-ctx.Done():
				return
			}
		}
	}
	var inventory pace
	group.Go(func() error {
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
			timer.Reset(snapshotEvery)
			mu.Lock()
			if c.shared.Load() == nil {
				mu.Unlock()
				return nil // the session is ending, because something has to be hidden
			}
			now := time.Now()
			call := connector.Call{Account: account, Captured: now.UTC(), Edges: watches.take(), Gap: gap, Covered: covered, Reports: reports}
			if call.Partial = !inventory.due(now, len(m)); call.Partial {
				call.Account.Resources = m.resources(watches.devices(shared.visible), shared.labels, c.cfg.All)
			} else {
				call.Account.Resources = m.resources(shared.devices, shared.labels, c.cfg.All)
				call.Withdrawn = withdrawn
				inventory.changed = false
			}
			gap, reports = "", nil
			mu.Unlock()
			result, err := exchange(ctx, call)
			if errors.Is(err, connector.ErrRetired) {
				return err
			}
			mu.Lock()
			if err == nil && result.OK {
				c.heard.Store(time.Now().UnixNano())
			}
			if err != nil || !result.OK {
				inventory.changed = true
				// Send the same changes again. The worker ignores what it has seen.
				watches.edges = append(call.Edges, watches.edges...)
				if gap == "" {
					gap = call.Gap
				}
				if len(watches.edges) > connector.EdgeLimit {
					watches.edges, covered, gap = nil, time.Time{}, "overflow"
				}
				mu.Unlock()
				continue
			}
			if !call.Partial {
				inventory.sent, withdrawn = now, nil
			}
			covered = time.Time{}
			watches.watch(result.Watched)
			// The watched devices are known now. Whatever no watch covers gets
			// the normal treatment, including changes from before the connection.
			var late []observation
			for _, o := range missed {
				if !watches.covers(o) {
					late = append(late, o)
				}
			}
			missed = nil
			mu.Unlock()
			forward(late)
		}
	})
	group.Go(func() error {
		ticker := time.NewTicker(reportsEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
			}
			mu.Lock()
			silent := watches.silent()
			mu.Unlock()
			if found := c.reports(ctx, silent); len(found) > 0 {
				mu.Lock()
				reports = found
				mu.Unlock()
			}
		}
	})
	s.frames = make(chan frame)
	group.Go(func() error { return s.pump(ctx) })
	group.Go(func() error {
		// Whatever is new stays aside until the registry says where it belongs.
		present, aside, waiting := maps.Clone(shared.known), map[string]bool{}, states{}
		var look <-chan time.Time
		var looked time.Time
		for {
			d, due, err := s.await(ctx, look)
			if err != nil {
				return err
			}
			if due {
				look = nil
				next, offered, err := c.look(ctx, s, shared, present)
				if err != nil {
					return err
				}
				if looked = time.Now(); next == nil {
					look = time.After(newDevices) // the registry changed in between
					continue
				}
				mu.Lock()
				for id := range next.visible {
					if x, ok := waiting[id]; ok {
						m[id] = x
					}
				}
				shared, c.labels, c.services = next, next.labels, offered
				c.shared.Store(next)
				inventory.changed = true
				mu.Unlock()
				aside, waiting = map[string]bool{}, states{}
				continue
			}
			hides, news := shared.outdated(d, len(shared.except) > 0)
			if hides {
				c.shared.Store(nil) // at once, even if the rest of the session ends slowly
				return errMoved
			}
			if c.cfg.All {
				for id := range d.Added {
					present[id] = true
					if !shared.known[id] {
						aside[id] = true
					}
				}
				waiting.apply(aside, d, nil)
				for _, id := range d.Removed {
					delete(present, id)
				}
			}
			if news && c.cfg.All && look == nil {
				look = time.After(max(newDevices, betweenLooks-time.Since(looked)))
			}
			var pending []observation
			mu.Lock()
			before := len(m)
			m.apply(shared.visible, d, func(o observation) {
				o.diagnostic = c.quiet(shared.labels[o.entity])
				inventory.changed = inventory.changed || !o.telemetry
				if o.urgent {
					inventory.sent = time.Time{} // evidence for the check that follows
				}
				keep(o)
				if !watches.covers(o) {
					pending = append(pending, o)
				}
			})
			inventory.changed = inventory.changed || len(m) != before
			mu.Unlock()
			forward(pending)
		}
	})
	return group.Wait()
}

// quiet reports what never starts a check on its own.
func (c *Client) quiet(l label) bool { return l.diagnostic || c.cfg.All && l.technical() }

// A pace keeps a large home from being stored every few seconds. In between
// the worker only gets what watches need.
type pace struct {
	sent    time.Time
	changed bool
}

const (
	smallHome = 256
	// Readings can be a minute old. Everything else follows within seconds.
	readingsAge, changesAge = time.Minute, 15 * time.Second
)

func (p pace) due(now time.Time, devices int) bool {
	age := now.Sub(p.sent)
	return devices <= smallHome || age >= readingsAge || p.changed && age >= changesAge
}

func hash(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\n"))))
}
