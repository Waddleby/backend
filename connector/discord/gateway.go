package discord

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/coder/websocket"
	"waddleby.local/waddleby/connector"
)

// Run takes an existing session from the host's credential store. A run is
// tied to exactly one Discord principal. Changing channels requires a new
// configuration. No login, credential collection, or background REST reads.
func (c *Client) Run(ctx context.Context, secret string) error {
	if secret == "" || strings.ContainsAny(secret, " \r\n\t") {
		return ErrSession
	}
	s, err := discordgo.New(secret)
	if err != nil || !s.IsUser {
		return ErrSession
	}
	return c.run(ctx, s)
}

type update struct {
	ready, disconnected bool
	guilds              []string
	gap                 string
	event               connector.Event
}

func (c *Client) run(parent context.Context, s *discordgo.Session) error {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return ErrRunning
	}
	c.running = true
	c.mu.Unlock()
	ctx, stop := context.WithCancelCause(parent)
	defer func() {
		stop(nil)
		c.offline(s)
		_ = s.Close()
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()
	// Use the provider's heartbeat and our own connection backoff. Never let
	// the SDK replay a POST after an ambiguous network or rate-limit response.
	s.ShouldReconnectOnError = false
	s.ShouldRetryOnRateLimit = false
	s.MaxRestRetries = 0
	s.StateEnabled = false
	s.LogLevel = -1
	s.GatewayDialTimeout = 20 * time.Second
	s.Client.Timeout = 15 * time.Second
	s.Client.CheckRedirect = denyRedirect
	s.GatewayHTTPClient = &http.Client{CheckRedirect: denyRedirect, Transport: handshake{c}}
	s.RESTResponseHook = func(_ *http.Request, res *http.Response, body []byte) {
		c.throttle(res, body)
		if res.StatusCode == http.StatusUnauthorized {
			stop(ErrSession)
		}
	}
	queue := make(chan update, 128)
	push := func(u update) {
		select {
		case <-ctx.Done():
		case queue <- u:
		default:
			stop(errOverflow)
		}
	}
	// The fork dispatches both typed and raw events. Consume messages once,
	// via the raw wrapper, to keep the provider sequence for replay detection.
	var previous int64
	s.EventHandler = func(v any) {
		if ctx.Err() != nil {
			return
		}
		switch ev := v.(type) {
		case *discordgo.UserRequiredActionUpdate:
			if ev.RequiredAction != "" {
				stop(ErrSession)
			}
		case *discordgo.ChannelDelete:
			if ev.Channel != nil && c.channels[ev.ID].ID != "" {
				stop(ErrScope)
			}
		case *discordgo.ThreadDelete:
			if ev.Channel != nil && c.channels[ev.ID].ID != "" {
				stop(ErrScope)
			}
		case *discordgo.GuildDelete:
			if ev.Guild != nil && !ev.Unavailable && slices.Contains(c.guilds, ev.ID) {
				stop(ErrScope)
			}
		case *discordgo.ChannelRecipientRemove:
			if ev.User != nil && ev.User.ID == c.user && c.channels[ev.ChannelID].ID != "" {
				stop(ErrScope)
			}
		case *discordgo.InvalidAuth:
			stop(ErrSession)
		case *discordgo.Disconnect:
			c.offline(s)
			push(update{disconnected: true})
		case *discordgo.Event:
			if ready, ok := ev.Struct.(*discordgo.Ready); ok {
				if ready.User == nil || ready.User.ID != c.user || ready.User.Bot || ready.RequiredAction != "" {
					stop(ErrSession)
					return
				}
				if previous != 0 {
					push(update{gap: "reconnect"})
				}
				previous = ev.Sequence
				c.places.reset(ready)
				guilds := c.guilds
				if c.disabled {
					guilds = nil
				} else if c.follow {
					c.notifications = preferences(c.user, ready)
					if !c.limit {
						guilds = nil
						for _, g := range ready.Guilds {
							if g != nil && ValidSnowflake(g.ID) {
								guilds = append(guilds, g.ID)
							}
						}
					}
				}
				c.online(ctx, s)
				push(update{ready: true, guilds: guilds})
				return
			}
			if previous == 0 {
				return
			}
			if ev.Sequence <= previous {
				return
			}
			if ev.Sequence != previous+1 {
				push(update{gap: "reconnect"})
			}
			previous = ev.Sequence
			if _, ok := ev.Struct.(*discordgo.Resumed); ok {
				c.online(ctx, s)
				push(update{ready: true})
				return
			}
			c.places.update(ev.Struct)
			if c.follow && c.notifications != nil {
				c.notifications.update(ev.Struct)
				if g, ok := ev.Struct.(*discordgo.GuildCreate); ok && !c.limit && g.Guild != nil && ValidSnowflake(g.ID) {
					push(update{guilds: []string{g.ID}})
				}
			}
			for _, event := range c.observations(ev, time.Now().UTC()) {
				push(update{event: event})
			}
		}
	}
	return c.serve(ctx, s, queue)
}

var errOverflow = errors.New("full Discord event queue")

// Invalidate pending approvals immediately on disconnect, even if the event
// sink is blocked. A later resume gets its own cancellation boundary.
func (c *Client) online(ctx context.Context, s *discordgo.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.disconnect != nil {
		c.disconnect()
	}
	c.lifetime, c.disconnect = context.WithCancel(ctx)
	c.active = s
}

func (c *Client) offline(s *discordgo.Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == s {
		c.disconnect()
		c.disconnect = nil
		c.active = nil
		c.lifetime = nil
	}
}

func (c *Client) serve(ctx context.Context, s *discordgo.Session, queue <-chan update) error {
	var subscribe <-chan time.Time
	var pending []string
	var connected time.Time
	attempts := 0
	retry := time.NewTimer(0)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), errOverflow) {
				gap, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				defer cancel()
				_, _ = c.exchange(gap, connector.Call{Account: c.Account(), Gap: "overflow"})
			}
			return context.Cause(ctx)
		case <-retry.C:
			if ctx.Err() != nil {
				continue
			}
			if attempts >= 6 {
				return ErrUnavailable
			}
			c.mu.Lock()
			until := c.nextConnect
			if c.retryAt.After(until) {
				until = c.retryAt
			}
			delay := time.Until(until)
			if delay <= 0 {
				c.nextConnect = time.Now().Add(15 * time.Second)
			}
			c.mu.Unlock()
			if delay > 0 {
				retry.Reset(delay)
				continue
			}
			attempts++
			if err := s.Open(); err != nil {
				c.offline(s)
				if websocket.CloseStatus(err) == 4004 || errors.Is(err, discordgo.ErrUnauthorized) || refused(err) && !isRateLimit(err) {
					return ErrSession
				}
				retry.Reset(backoff(attempts))
			}
		case <-subscribe:
			if ctx.Err() != nil {
				continue
			}
			if err := s.SubscribeGuild(discordgo.GuildSubscribeData{GuildID: pending[0], Threads: true}); err != nil {
				_ = s.Close()
				subscribe = nil
				continue
			}
			pending = pending[1:]
			subscribe = nil
			if len(pending) > 0 {
				subscribe = time.After(2 * time.Second)
			}
		case u := <-queue:
			if ctx.Err() != nil {
				continue
			}
			switch {
			case u.disconnected:
				subscribe = nil
				if !connected.IsZero() && time.Since(connected) > 5*time.Minute {
					attempts = 1
				}
				connected = time.Time{}
				retry.Reset(backoff(attempts))
			case u.ready:
				connected = time.Now()
				pending = u.guilds
				subscribe = nil
				if len(pending) > 0 {
					subscribe = time.After(2 * time.Second)
				}
			case len(u.guilds) > 0:
				pending = append(pending, u.guilds...)
				if subscribe == nil {
					subscribe = time.After(2 * time.Second)
				}
			default:
				call := connector.Call{Account: c.Account(), Gap: u.gap}
				if u.gap == "" {
					call.Event = &u.event
				}
				result, err := c.exchange(ctx, call)
				if errors.Is(err, connector.ErrRetired) {
					return connector.ErrRetired
				}
				if ctx.Err() == nil && (err != nil || !result.OK) {
					return ErrDelivery
				}
			}
		}
	}
}

func backoff(attempts int) time.Duration {
	return min(5*time.Minute, 15*time.Second<<min(5, max(0, attempts-1)))
}

func denyRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

type handshake struct{ client *Client }

func (h handshake) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if resp != nil {
		h.client.throttle(resp, nil)
	}
	return resp, err
}

func isRateLimit(err error) bool {
	_, ok := errors.AsType[*discordgo.RateLimitError](err)
	return ok
}

// A longer provider cooldown always wins over both local budgets. A proxy
// may send just a Retry-After header, without Discord's JSON body.
func (c *Client) throttle(res *http.Response, body []byte) {
	if res.StatusCode != 429 {
		return
	}
	var p struct {
		Retry float64 `json:"retry_after"`
	}
	_ = json.Unmarshal(body, &p)
	raw := res.Header.Get("Retry-After")
	seconds, _ := strconv.ParseFloat(raw, 64)
	delay := max(seconds, p.Retry)
	if at, err := http.ParseTime(raw); err == nil {
		delay = max(delay, time.Until(at).Seconds())
	}
	if delay <= 0 || math.IsNaN(delay) {
		delay = 60
	}
	until := time.Now().Add(time.Duration(math.Ceil(min(delay, 1e9))) * time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.retryAt) {
		c.retryAt = until
	}
}
