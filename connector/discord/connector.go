// Package discord delivers live events for one explicitly approved personal
// account. It has no background history reader or automatic reply path.
package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"waddleby.local/waddleby/connector"
)

const Warning = "This connection is unofficial. Discord prohibits automating personal accounts and may suspend or terminate yours. Pip can read messages from the conversations you follow."
const send = "create_message"

var (
	ErrConsent     = errors.New("consent required: " + strings.TrimSuffix(Warning, "."))
	ErrConfig      = errors.New("invalid Discord account or channel selection")
	ErrSession     = errors.New("rejected Discord session or changed account")
	ErrScope       = errors.New("access to Discord conversations changed; review selected conversations")
	ErrUnavailable = errors.New("cannot connect to Discord")
	ErrRunning     = errors.New("already running the Discord connector")
	ErrDelivery    = errors.New("unacknowledged Discord event")
)

// Channel IDs are explicit. A guild subscription never includes other channels
// or new threads by implication. Leave GuildID empty for a DM or group DM.
type Channel struct {
	ID, GuildID string
	AllowSend   bool
}

type Config struct {
	UserID, Label       string
	Channels            []Channel
	AcknowledgeRisk     bool
	FollowNotifications bool
	LimitMonitoring     bool
	DisableMonitoring   bool
	// SendAnywhere accepts a proposal for every conversation the session can
	// open. Each send still needs the owner's one-use decision.
	SendAnywhere bool
}

// ConsumeApproval is provided only by the trusted owner approval service.
// It must atomically verify and consume a still-current, explicit owner
// decision for this request ID, account route, principal and exact digest.
// Never expose this callback to a model. A digest alone is not authorization.
type ConsumeApproval func(ctx context.Context, route, principal, requestID, digest string) bool

type Client struct {
	account         connector.Account
	user            string
	channels        map[string]Channel
	guilds          []string
	follow          bool
	limit, disabled bool
	anywhere        bool
	places          places
	notifications   *notifications
	exchange        connector.Exchange
	consume         ConsumeApproval

	mu                             sync.Mutex
	running                        bool
	active                         *discordgo.Session
	lifetime                       context.Context
	disconnect                     context.CancelFunc
	nextConnect, nextSend, retryAt time.Time
	used                           map[string]time.Time
}

func ValidSnowflake(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}
func digest(fields ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return hex.EncodeToString(sum[:])
}

func New(cfg Config, exchange connector.Exchange, consume ConsumeApproval) (*Client, error) {
	if !cfg.AcknowledgeRisk {
		return nil, ErrConsent
	}
	if exchange == nil || !ValidSnowflake(cfg.UserID) || len(cfg.Channels) > 100 || cfg.SendAnywhere && consume == nil {
		return nil, ErrConfig
	}
	c := &Client{limit: cfg.LimitMonitoring, disabled: cfg.DisableMonitoring, anywhere: cfg.SendAnywhere, follow: cfg.FollowNotifications || len(cfg.Channels) == 0, user: cfg.UserID, channels: make(map[string]Channel), exchange: exchange, consume: consume, used: make(map[string]time.Time)}
	c.account = connector.Account{ID: "discord_" + digest(cfg.UserID)[:16], User: "discord:" + cfg.UserID, Label: cfg.Label}
	for _, ch := range cfg.Channels {
		if !ValidSnowflake(ch.ID) || ch.GuildID != "" && !ValidSnowflake(ch.GuildID) || c.channels[ch.ID].ID != "" || ch.AllowSend && consume == nil {
			return nil, ErrConfig
		}
		c.channels[ch.ID] = ch
		if ch.GuildID != "" && !slices.Contains(c.guilds, ch.GuildID) {
			c.guilds = append(c.guilds, ch.GuildID)
		}
		if ch.AllowSend {
			c.account.Operations = []string{send}
		}
		c.account.Resources = append(c.account.Resources, c.resource(ch))
	}
	if c.anywhere {
		c.account.Operations = []string{send}
	}
	if !c.account.Valid() {
		return nil, ErrConfig
	}
	return c, nil
}

func (c *Client) resource(ch Channel) connector.Resource {
	state := "Discord DM " + ch.ID
	if ch.GuildID != "" {
		state = "Discord server " + ch.GuildID + " channel " + ch.ID
	}
	return connector.Resource{ID: "discord:" + ch.ID, State: state, Version: digest(c.user, ch.GuildID, ch.ID, strconv.FormatBool(ch.AllowSend)), Writable: ch.AllowSend}
}

// Destination resolves a channel the owner's settings allow for proposals.
// Without a list, the session itself has to know the channel, so a made-up ID
// never reaches a review. The name is for the owner to read.
func (c *Client) Destination(id string) (connector.Resource, bool) {
	guild, name, known := c.places.find(id)
	ch := c.channels[id]
	if c.anywhere {
		if !known {
			return connector.Resource{}, false
		}
		ch = Channel{ID: id, GuildID: guild, AllowSend: true}
	}
	if !ch.AllowSend {
		return connector.Resource{}, false
	}
	r := c.resource(ch)
	r.Name = name
	return r, true
}

// Find looks up conversations by name where the owner's settings allow a
// proposal. It reads the session's own list and sends nothing to Discord.
func (c *Client) Find(query string) (list []Match, more bool) {
	for _, m := range c.places.search(query) {
		if _, ok := c.Destination(m.ID); !ok {
			continue
		}
		if len(list) == 10 {
			return list, true
		}
		list = append(list, m)
	}
	return list, false
}

// Account returns the channel inventory for rendering a review. No credential
// or session object is ever included in an event, a review or a receipt.
func (c *Client) Account() connector.Account {
	a := c.account
	a.Resources = slices.Clone(a.Resources)
	a.Operations = slices.Clone(a.Operations)
	return a
}

// SendApproved is the sole write path. It is intentionally separate from Run.
// The host must persist the receipt. Never retry an uncertain result.
func (c *Client) SendApproved(ctx context.Context, w connector.Write) connector.Receipt {
	result := connector.Receipt{ID: w.ID, Outcome: "failed"}
	channel := strings.TrimPrefix(w.Destination, "discord:")
	r, ok := c.Destination(channel)
	if !ok || r.ID != w.Destination || r.Version != w.Version || w.Operation != send || w.Title != "" || !validBody(w.Body) {
		return result
	}
	now := time.Now()
	if !w.Authorized(c.account.ID, c.account.User, now) || ctx.Err() != nil {
		return result
	}
	c.mu.Lock()
	s, life := c.active, c.lifetime
	for id, end := range c.used {
		if !end.After(now) {
			delete(c.used, id)
		}
	}
	if s == nil || life.Err() != nil || now.Before(c.nextSend) || now.Before(c.retryAt) || !c.used[w.ID].IsZero() {
		c.mu.Unlock()
		return result
	}
	// Reserve before invoking the approval service, including on concurrent calls.
	c.used[w.ID] = w.Deadline
	c.mu.Unlock()
	ctx, stop := context.WithDeadline(ctx, w.Deadline)
	defer stop()
	detach := context.AfterFunc(life, stop)
	defer detach()
	if !c.consume(ctx, c.account.ID, c.account.User, w.ID, w.Digest) {
		return result
	}
	c.mu.Lock()
	now = time.Now()
	if c.active != s || c.lifetime != life || life.Err() != nil || ctx.Err() != nil || now.Before(c.nextSend) || now.Before(c.retryAt) || !w.Authorized(c.account.ID, c.account.User, now) {
		c.mu.Unlock()
		return result
	}
	c.nextSend = now.Add(30 * time.Second)
	c.mu.Unlock()
	message, err := s.ChannelMessageSendComplex(channel, &discordgo.MessageSend{
		Content: w.Body, AllowedMentions: &discordgo.MessageAllowedMentions{Parse: []discordgo.AllowedMentionType{}},
	}, discordgo.WithContext(ctx))
	if err == nil && message != nil && ValidSnowflake(message.ID) && message.ChannelID == channel && message.Author != nil && message.Author.ID == c.user {
		result.Outcome = "completed"
	} else if !refused(err) {
		result.Outcome = "unknown"
	}
	return result
}

// A review must display the same characters and order as the actual send.
func validBody(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= 2000 &&
		!strings.ContainsAny(text, "\x00\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")
}

func refused(err error) bool {
	if errors.Is(err, discordgo.ErrUnauthorized) {
		return true
	}
	if isRateLimit(err) {
		return true
	}
	r, ok := errors.AsType[*discordgo.RESTError](err)
	return ok && r.Response != nil && r.Response.StatusCode >= 400 && r.Response.StatusCode < 500 && r.Response.StatusCode != 408
}

// Connected reports whether the gateway has verified the bound account.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active != nil && c.lifetime.Err() == nil
}
