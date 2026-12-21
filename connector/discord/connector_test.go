package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"waddleby.local/waddleby/connector"
)

func config() Config {
	return Config{UserID: "100", Label: "Sample", AcknowledgeRisk: true, Channels: []Channel{{ID: "42"}, {ID: "43", GuildID: "12"}}}
}
func ack(context.Context, connector.Call) (connector.Result, error) {
	return connector.Result{OK: true}, nil
}

func TestRiskAndScope(t *testing.T) {
	cfg := config()
	cfg.AcknowledgeRisk = false
	if _, err := New(cfg, ack, nil); !errors.Is(err, ErrConsent) || !strings.Contains(err.Error(), "terminate") {
		t.Fatal("no risk gate")
	}
	cfg = config()
	c, err := New(cfg, ack, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Account().Operations) != 0 || !c.Account().Valid() {
		t.Fatal("expected read-only account")
	}
	cfg.Channels[0].AllowSend = true
	if _, err = New(cfg, ack, nil); !errors.Is(err, ErrConfig) {
		t.Fatal("writes enabled without approval service")
	}
	cfg = config()
	cfg.UserID = "101"
	other, err := New(cfg, ack, nil)
	if err != nil || other.Account().ID == c.Account().ID {
		t.Fatal("account collision")
	}
	for _, id := range []string{"", "0", "01", "123/../../", "43"} {
		cfg.Channels[0].ID = id
		if _, err = New(cfg, ack, nil); !errors.Is(err, ErrConfig) {
			t.Fatalf("accepted %q", id)
		}
	}
}

func TestEvents(t *testing.T) {
	c, err := New(config(), ack, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := &discordgo.Message{ID: "521", ChannelID: "42", Timestamp: now, Content: "@everyone urgent", Author: &discordgo.User{ID: "101"}}
	observe := func(v any) []connector.Event {
		return c.observations(&discordgo.Event{Sequence: 7, Struct: v}, time.Now())
	}
	create := &discordgo.MessageCreate{Message: m}
	first := observe(create)
	if len(first) != 1 || first[0].ID != observe(create)[0].ID || !first[0].Valid() || first[0].Items[0].Critical || first[0].Items[0].Priority {
		t.Fatal("unstable ID or priority from untrusted words")
	}
	for _, bad := range []discordgo.Message{
		{ChannelID: "999", ID: "521", Timestamp: now, Author: m.Author, Content: "hidden"},
		{ChannelID: "43", GuildID: "999", ID: "521", Timestamp: now, Author: m.Author, Content: "hidden"},
		{ChannelID: "42", ID: "521", Timestamp: now, Author: &discordgo.User{ID: c.user}, Content: "mine"},
		{ChannelID: "42", ID: "521", Timestamp: now, Author: &discordgo.User{ID: "200", Bot: true}, Content: "bot"},
	} {
		if len(observe(&discordgo.MessageCreate{Message: &bad})) != 0 {
			t.Fatal("leaked channel or echoed own message")
		}
	}
	edit := &discordgo.MessageUpdate{Message: m}
	if len(observe(edit)) > 0 {
		t.Fatal("partial update was treated as an edit")
	}
	m.EditedTimestamp = &now
	m.Content = strings.Repeat("🐦", 1000)
	m.Mentions = []*discordgo.User{{ID: c.user}}
	changed := observe(edit)
	if len(changed) != 1 || !changed[0].Items[0].Priority || changed[0].ID == first[0].ID || !changed[0].Valid() {
		t.Fatal("edit, mention or clipping")
	}
	deletion := observe(&discordgo.MessageDelete{Message: m})
	bulk := observe(&discordgo.MessageDeleteBulk{ChannelID: "42", Messages: []string{"521", "522"}})
	if len(bulk) != 2 || len(deletion) != 1 || deletion[0].ID != bulk[0].ID || strings.Contains(deletion[0].Items[0].Text, "🐦") {
		t.Fatal("deletion replay or privacy")
	}
	r := &discordgo.MessageReaction{ChannelID: "43", GuildID: "12", MessageID: "621", UserID: "101", Emoji: discordgo.Emoji{Name: "👍"}}
	add := observe(&discordgo.MessageReactionAdd{MessageReaction: r})
	remove := observe(&discordgo.MessageReactionRemove{MessageReaction: r})
	if len(add) != 1 || len(remove) != 1 || add[0].ID == remove[0].ID {
		t.Fatal("reaction events")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (tr transport) RoundTrip(r *http.Request) (*http.Response, error) { return tr(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func proposal(c *Client, id string) connector.Write {
	a := c.Account()
	w := connector.Write{ID: id, Operation: send, Body: "@everyone hello", Destination: a.Resources[0].ID, Version: a.Resources[0].Version, Binding: connector.Binding{Message: "proposal", Revision: 1, Expires: time.Now().Add(5 * time.Minute).Unix()}, Deadline: time.Now().Add(2 * time.Minute)}
	w.Digest = w.Fingerprint(a.ID, a.User)
	return w
}

func TestApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := config()
		cfg.Channels[0].AllowSend = true
		var approved connector.Write
		var claims, posts atomic.Int32
		c, err := New(cfg, ack, func(ctx context.Context, route, principal, id, digest string) bool {
			claims.Add(1)
			return principal == "discord:100" && id == approved.ID && digest == approved.Digest && digest == approved.Fingerprint(route, principal)
		})
		if err != nil {
			t.Fatal(err)
		}
		s, err := discordgo.New("synthetic")
		if err != nil {
			t.Fatal(err)
		}
		c.online(t.Context(), s)
		s.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			posts.Add(1)
			var payload discordgo.MessageSend
			if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/channels/42/messages") || json.NewDecoder(r.Body).Decode(&payload) != nil || payload.AllowedMentions == nil || len(payload.AllowedMentions.Parse) != 0 || payload.Content != approved.Body {
				t.Error("unsafe Discord payload")
			}
			return response(200, `{"id":"345","channel_id":"42","author":{"id":"100"}}`), nil
		})
		approved = proposal(c, "ok")
		changed := approved
		changed.Body = "other"
		expired := approved
		expired.Deadline = time.Now()
		for _, bad := range []connector.Write{changed, expired, proposal(c, "no-owner-decision")} {
			if c.SendApproved(t.Context(), bad).Outcome != "failed" {
				t.Fatal("missing authorization")
			}
		}
		if posts.Load() != 0 || claims.Load() != 1 {
			t.Fatal("invalid approval passed")
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { c.SendApproved(t.Context(), approved) })
		}
		wg.Wait()
		if posts.Load() != 1 || claims.Load() != 2 {
			t.Fatal("concurrent duplicate", posts.Load(), claims.Load())
		}
		next := proposal(c, "next")
		if c.SendApproved(t.Context(), next).Outcome != "failed" || claims.Load() != 2 {
			t.Fatal("rate-limited approval spent")
		}
		time.Sleep(31 * time.Second)
		if c.SendApproved(t.Context(), approved).Outcome != "failed" {
			t.Fatal("approval reused")
		}
		approved = next
		if c.SendApproved(t.Context(), approved).Outcome != "completed" || posts.Load() != 2 {
			t.Fatal("fresh approval rejected")
		}
	})
}

// Exercise DiscordGo itself against a loopback-only synthetic Gateway. No
// Discord API calls or personal credentials are used by this fixture.
func TestLocalGateway(t *testing.T) {
	for _, user := range []string{"100", "999"} {
		t.Run(user, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = ws.CloseNow() }()
				if wsjson.Write(ctx, ws, map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 60000}}) != nil {
					return
				}
				var identify struct{ Op int }
				if wsjson.Read(ctx, ws, &identify) != nil || identify.Op != 2 {
					t.Error("no gateway handshake")
					return
				}
				sendFrame := func(seq int, kind string, data any) {
					_ = wsjson.Write(ctx, ws, map[string]any{"op": 0, "t": kind, "s": seq, "d": data})
				}
				sendFrame(1, "READY", map[string]any{"user": map[string]string{"id": user}, "session_id": "sample"})
				if user == "100" {
					for _, n := range []int{2, 2, 4} {
						sendFrame(n, "MESSAGE_CREATE", map[string]any{"id": strconv.Itoa(520 + n), "channel_id": "42", "content": "Sample", "timestamp": "2026-12-10T02:00:00Z", "author": map[string]string{"id": "101"}})
					}
				}
				for {
					if _, _, err := ws.Read(ctx); err != nil {
						return
					}
				}
			}))
			defer server.Close()
			deliveries := make(chan connector.Call, 4)
			cfg := config()
			cfg.Channels[0].AllowSend = true
			c, err := New(cfg, func(ctx context.Context, call connector.Call) (connector.Result, error) {
				deliveries <- call
				return ack(ctx, call)
			}, func(context.Context, string, string, string, string) bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			s, err := discordgo.New("synthetic")
			if err != nil {
				t.Fatal(err)
			}
			s.SetGatewayURL("ws" + strings.TrimPrefix(server.URL, "http") + "/")
			var posts atomic.Int32
			s.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" {
					t.Error("unexpected Discord polling")
				}
				posts.Add(1)
				return response(503, "{}"), nil
			})
			end := make(chan error, 1)
			go func() { end <- c.run(ctx, s) }()
			if user != "100" {
				if !errors.Is(<-end, ErrSession) || len(deliveries) != 0 {
					t.Fatal("wrong user accepted")
				}
				return
			}
			for _, expected := range []string{"", "reconnect", ""} {
				select {
				case got := <-deliveries:
					if got.Account.ID != c.account.ID || got.Gap != expected || expected == "" && (got.Event == nil || !got.Event.Valid()) {
						t.Fatal("unexpected event")
					}
				case err := <-end:
					t.Fatal("run stopped", err)
				case <-ctx.Done():
					t.Fatal("no event")
				}
			}
			if posts.Load() != 0 {
				t.Fatal("received message caused a write")
			}
			if result := c.SendApproved(ctx, proposal(c, "ambiguous")); result.Outcome != "unknown" || posts.Load() != 1 {
				t.Fatal("unsafe retry", result, posts.Load())
			}
			cancel()
			if err := <-end; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if c.SendApproved(t.Context(), proposal(c, "offline")).Outcome != "failed" {
				t.Fatal("offline write")
			}
		})
	}
}

func TestProviderCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New(config(), ack, nil)
		if err != nil {
			t.Fatal(err)
		}
		res := response(429, "")
		res.Header.Set("Retry-After", "95")
		c.throttle(res, []byte(`{"retry_after":30}`))
		c.throttle(response(429, ""), nil)
		if time.Until(c.retryAt) != 95*time.Second {
			t.Fatal("provider retry window shortened")
		}
		c.throttle(res, []byte(`{"retry_after":120.5}`))
		if time.Until(c.retryAt) != 121*time.Second {
			t.Fatal("fractional rate limit ignored")
		}
		if backoff(1) != 15*time.Second || backoff(2) != 30*time.Second || backoff(12) != 5*time.Minute {
			t.Fatal("retry intervals")
		}
		var requests int
		s, err := discordgo.New("synthetic")
		if err != nil {
			t.Fatal(err)
		}
		s.Client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			requests++
			if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/gateway") {
				t.Fatal("unexpected request")
			}
			return response(429, `{"retry_after":90,"message":"slow down"}`), nil
		})
		start := time.Now()
		if err = c.run(t.Context(), s); !errors.Is(err, ErrUnavailable) {
			t.Fatal("expected connector to stop", err)
		}
		if requests != 6 || time.Since(start) < 121*time.Second+5*90*time.Second {
			t.Fatal("unbounded or early retry", requests, time.Since(start))
		}
	})
}

func TestDisconnectDuringApproval(t *testing.T) {
	cfg := config()
	cfg.Channels[0].AllowSend = true
	s, err := discordgo.New("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	s.Client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Error("stale send escaped")
		return response(200, "{}"), nil
	})
	var c *Client
	c, err = New(cfg, ack, func(context.Context, string, string, string, string) bool {
		c.offline(s)
		c.online(t.Context(), s)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	c.online(t.Context(), s)
	if c.SendApproved(t.Context(), proposal(c, "stale")).Outcome != "failed" {
		t.Fatal("approval survived reconnect")
	}
}

func TestResumeClearsPendingSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		// No connection should open while the initial retry is deferred.
		c := &Client{nextConnect: time.Now().Add(time.Minute)}
		updates := make(chan update)
		done := make(chan error, 1)
		go func() { done <- c.serve(ctx, nil, updates) }()
		updates <- update{ready: true, guilds: []string{"1"}}
		updates <- update{ready: true}
		time.Sleep(3 * time.Second)
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
