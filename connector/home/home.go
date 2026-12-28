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
	visible, control map[string]bool
	progress         progress

	// refused remembers that Home Assistant rejected the token. Each further
	// try counts as a failed login there and can get this address banned. The
	// gateway makes a new client once the owner replaces the token.
	refused atomic.Bool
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
	c := &Client{origin: origin, cfg: cfg, visible: map[string]bool{}, control: map[string]bool{}, echo: echoes{until: map[string]time.Time{}}}
	for _, id := range cfg.Visible {
		if !ValidDevice(id) || c.visible[id] {
			return nil, ErrConfig
		}
		c.visible[id] = true
	}
	for _, id := range cfg.Controls {
		if !c.visible[id] || c.control[id] {
			return nil, ErrConfig
		}
		c.control[id] = true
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
func (c *Client) show(m states, labels map[string]label, services catalog) {
	c.mu.Lock()
	c.live, c.labels, c.services = m, labels, services
	c.mu.Unlock()
}

// Run follows the picked devices until ctx ends. It returns early only if the
// token is refused, since repeating that can lock the owner out.
func (c *Client) Run(ctx context.Context, exchange connector.Exchange) error {
	if exchange == nil {
		return ErrConfig
	}
	// Home Assistant reads a missing or empty device list as every device.
	if len(c.visible) == 0 {
		<-ctx.Done()
		return nil
	}
	delay := retryAfter
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx, exchange)
		c.show(nil, nil, nil)
		if ctx.Err() != nil {
			break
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

// Tests wait less.
var retryAfter, snapshotEvery = time.Second, 5 * time.Second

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
	devices := slices.Sorted(keys(c.visible))
	labels, err := s.registry(setup)
	if err != nil {
		return err
	}
	services := catalog{}
	if len(c.control) > 0 {
		if err := s.call(setup, "get_services", nil, &services); err != nil {
			return err
		}
	}
	m, err := s.subscribe(setup, devices)
	if err != nil {
		return err
	}
	// Subscribe first, then look back, so nothing falls in between.
	since := c.progress.since()
	missed, complete, err := s.missed(setup, since, m)
	if err != nil {
		return err
	}
	cancel()
	c.show(m, labels, services)

	account := connector.Account{ID: ID, User: s.user}
	client := connector.Client{Account: account, Exchange: exchange}
	queue := make(chan observation, 256)
	group, ctx := errgroup.WithContext(parent)
	group.Go(func() error { return s.keepAlive(ctx) })
	group.Go(func() error { return c.publish(ctx, client, queue) })

	mu := &c.mu
	var watches watchBuffer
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
		missed[i].diagnostic = labels[missed[i].entity].diagnostic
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
			call := connector.Call{Account: account, Captured: time.Now().UTC(), Edges: watches.take(), Gap: gap, Covered: covered, Reports: reports}
			call.Account.Resources = m.resources(devices, labels)
			gap, reports = "", nil
			mu.Unlock()
			result, err := exchange(ctx, call)
			if errors.Is(err, connector.ErrRetired) {
				return err
			}
			mu.Lock()
			if err != nil || !result.OK {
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
			covered = time.Time{}
			watches.predicates = result.Watched
			if watches.predicates == nil {
				watches.predicates = map[string][]string{}
			}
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
	group.Go(func() error {
		for {
			d, err := s.next(ctx)
			if err != nil {
				return err
			}
			var pending []observation
			mu.Lock()
			m.apply(c.visible, d, func(o observation) {
				o.diagnostic = labels[o.entity].diagnostic
				keep(o)
				if !watches.covers(o) {
					pending = append(pending, o)
				}
			})
			mu.Unlock()
			forward(pending)
		}
	})
	return group.Wait()
}

func hash(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\n"))))
}
