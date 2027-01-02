package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// Decode only event fields the connector needs. Text is untrusted
// observation data and cannot create commands or approval requests.
type slackEnvelope struct {
	ID      string `json:"envelope_id"`
	Type    string `json:"type"`
	Payload struct {
		Type           string `json:"type"`
		ID             string `json:"event_id"`
		App            string `json:"api_app_id"`
		Team           string `json:"team_id"`
		Time           int64  `json:"event_time"`
		Authorizations []struct {
			Team string `json:"team_id"`
			User string `json:"user_id"`
			Bot  bool   `json:"is_bot"`
		} `json:"authorizations"`
		Event slackEvent `json:"event"`
	} `json:"payload"`
}

type slackEvent struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	User        string `json:"user"`
	Bot         string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	Thread      string `json:"thread_ts"`
	Parent      string `json:"parent_user_id"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	Reaction    string `json:"reaction"`
	ItemUser    string `json:"item_user"`
	Item        struct {
		Type    string `json:"type"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	} `json:"item"`
	Attachments slackCards `json:"attachments"`
}

type slackCards []struct {
	Shared   bool   `json:"is_share"`
	Author   string `json:"author_name"`
	Text     string `json:"text"`
	Fallback string `json:"fallback"`
}

// forwarded returns the messages someone passed on with this one. Slack marks
// only those as shared, unlike link previews and the cards of an app.
func (c slackCards) forwarded() string {
	var parts []string
	for _, a := range c {
		text := slackExcerpt(cmp.Or(a.Text, a.Fallback))
		if !a.Shared || text == "" {
			continue
		}
		from := "Forwarded message"
		if name := slackName(a.Author); name != "" {
			from += " from " + name
		}
		parts = append(parts, from+": "+text)
	}
	return strings.Join(parts, " | ")
}

// mentions ignores forwarded text. The original may have named the owner, but
// that alone does not address this message to them.
func (m slackEvent) mentions(owner string) bool {
	return strings.Contains(m.Text, "<@"+owner+">")
}

// Normalize message whitespace and bound each excerpt for the shared triage batch.
func slackExcerpt(text string) string {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\x00", " ")), " ")
	if len(text) > 2048 {
		text = strings.ToValidUTF8(text[:2045], "") + "…"
	}
	return text
}

func (m slackEvent) observation(owner string, threads bool) (string, string) {
	sender := m.User
	if m.Subtype == "bot_message" {
		sender = cmp.Or(m.User, m.Bot)
	}
	if m.User == owner || !slackID.MatchString(sender) {
		return "", ""
	}
	// Most bot traffic is noise. An alert that names the owner is not.
	if m.Bot != "" && (m.Type != "message" || !m.mentions(owner)) {
		return "", ""
	}
	switch m.Type {
	case "reaction_added", "reaction_removed":
		if m.Item.Type != "message" || !slackID.MatchString(m.Item.Channel) || !slackTS.MatchString(m.Item.TS) || len(m.Reaction) > 128 || m.Reaction == "" {
			return "", ""
		}
		text := m.Type + " by " + m.User + " :" + slackExcerpt(m.Reaction) + ": on message " + m.Item.TS
		if slackID.MatchString(m.ItemUser) {
			text += " by " + m.ItemUser
		}
		return m.Item.Channel, text
	case "message":
		if !slackID.MatchString(m.Channel) || !slackTS.MatchString(m.TS) {
			return "", ""
		}
		switch m.Subtype {
		case "", "file_share", "thread_broadcast", "me_message", "bot_message":
		default:
			return "", ""
		}
		var kinds []string
		if m.ChannelType == "im" || m.ChannelType == "mpim" {
			kinds = append(kinds, "direct message")
		}
		if m.mentions(owner) {
			kinds = append(kinds, "mention")
		}
		if m.Thread != "" && m.Thread != m.TS {
			if !threads || !slackTS.MatchString(m.Thread) {
				return "", ""
			}
			kinds = append(kinds, "reply to "+m.Thread)
		}
		if len(kinds) == 0 {
			return "", ""
		}
		text := slackExcerpt(m.Text)
		if quote := m.Attachments.forwarded(); quote != "" {
			if text != "" {
				text += " | "
			}
			text = slackExcerpt(text + quote)
		}
		if text == "" && m.Subtype == "file_share" {
			text = "(file shared)"
		}
		if text == "" {
			return "", ""
		}
		return m.Channel, strings.Join(kinds, ", ") + " from " + sender + " at " + m.TS + " · " + text
	}
	return "", ""
}

type slackRoute struct {
	target
	threads bool
	// Whether background reads may resolve user and channel names.
	people, channels bool
	rev              string
}

var slackEventID = regexp.MustCompile(`^Ev[A-Za-z0-9]{1,40}$`)
var slackTS = regexp.MustCompile(`^[0-9]{10,12}\.[0-9]{1,9}$`)

func (c *Service) slackRoutes() ([]slackRoute, error) {
	all, err := c.targets()
	if err != nil {
		return nil, err
	}
	var routes []slackRoute
	for _, t := range all {
		if t.Service != "slack" || !t.Entry.Events || t.Entry.GrantID == "" {
			continue
		}
		p, err := c.policy(t)
		if err != nil {
			return nil, err
		}
		if _, ok := permitted(t, p, turn.ToolQuery{Tool: "slack_read_channel"}, true); ok {
			_, threads := permitted(t, p, turn.ToolQuery{Tool: "slack_read_thread"}, true)
			_, people := permitted(t, p, turn.ToolQuery{Tool: "slack_read_user_profile"}, true)
			_, channels := permitted(t, p, turn.ToolQuery{Tool: "slack_list_user_channels"}, true)
			routes = append(routes, slackRoute{target: t, threads: threads, people: people, channels: channels, rev: p.Rev})
		}
	}
	return routes, nil
}

func (c *Service) slackDelivery(ctx context.Context, frame slackEnvelope, now time.Time, enrich bool) error {
	p := frame.Payload
	msg := p.Event
	at := time.Unix(p.Time, 0)
	if frame.Type != "events_api" || p.Type != "event_callback" || !slackEventID.MatchString(p.ID) || at.Before(now.Add(-24*time.Hour)) || at.After(now.Add(5*time.Minute)) {
		return nil
	}
	// Match both the app installation and the user grant. A workspace can
	// send the same event for several authorizations, including bot grants.
	c.mu.Lock()
	routes, err := c.slackRoutes()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	for _, t := range routes {
		grant := t.Entry.Credentials
		user := grant["user"]
		if p.App != grant["app"] || p.Team != grant["team"] || user == "" {
			continue
		}
		if msg.User == user {
			// Slack follows a thread for its author. Later replies concern the owner.
			if msg.Type == "message" && msg.Thread != "" {
				c.slackFacts.set(t.fact("thread", msg.Channel+msg.Thread), connector.AudienceThread, time.Hour)
			}
			if err := c.noteSlackRequest(ctx, t, frame); err != nil {
				return err
			}
			continue
		}
		for _, auth := range p.Authorizations {
			if auth.Bot || auth.User != user || auth.Team != p.Team {
				continue
			}
			channel, _ := msg.observation(user, t.threads)
			if channel == "" {
				break
			}
			detail := slackDetail{origin: connector.Origin{Audience: msg.audience(user)}}
			if enrich {
				lookup, stop := context.WithDeadline(ctx, now.Add(1700*time.Millisecond))
				detail = c.slackDetails(lookup, t, msg)
				if t.threads && (msg.Type == "reaction_added" || msg.Type == "reaction_removed") {
					detail.extra = c.reactionContext(lookup, t, msg)
				}
				stop()
			}
			if err := c.storeSlackObservation(ctx, t, frame, detail, at); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// Recheck consent under the same lock as account changes. Never attach a
// read from an old grant, even if another user links the same account slot.
func (c *Service) storeSlackObservation(ctx context.Context, t slackRoute, frame slackEnvelope, detail slackDetail, at time.Time) error {
	c.grants.RLock()
	defer c.grants.RUnlock()
	c.mu.Lock()
	current, p, err := c.lookup(t.ID)
	c.mu.Unlock()
	if err != nil || current.binding() != t.binding() {
		return nil
	}
	if _, ok := permitted(current, p, turn.ToolQuery{Tool: "slack_read_channel"}, true); !ok {
		return nil
	}
	_, threads := permitted(current, p, turn.ToolQuery{Tool: "slack_read_thread"}, true)
	channel, description := frame.Payload.Event.observation(current.Entry.Credentials["user"], threads)
	if channel == "" {
		return nil
	}
	if p.Rev != t.rev {
		detail = slackDetail{}
	}
	description = detail.describe(frame.Payload.Event, current.Entry.Credentials["user"], description)
	if detail.extra != "" && threads {
		description += " · " + detail.extra
	}
	a := connector.Account{ID: t.ID, Label: t.Name, User: "mcp:" + t.Entry.GrantID}
	return c.Store.Webhook(ctx, a, frame.Payload.ID, description, channel, detail.origin, at)
}

// slackActive reports whether an account of this app wants events.
func (c *Service) slackActive(app slackApp) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	routes, err := c.slackRoutes()
	return err == nil && slices.ContainsFunc(routes, func(r slackRoute) bool { return r.Entry.Credentials["client"] == app.client.ClientID })
}

// One outbound socket per app. The app token is used only to
// obtain a short-lived WSS URL, never to read or write as a user.
func (c *Service) slackSocket(ctx context.Context, app slackApp) error {
	req, err := http.NewRequestWithContext(ctx, "POST", "https://slack.com/api/apps.connections.open", nil)
	if err != nil {
		return errDenied
	}
	req.Header.Set("Authorization", "Bearer "+app.appToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := noRedirect.Do(req)
	if err != nil {
		return errDenied
	}
	var opened struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}
	err = json.UnmarshalRead(io.LimitReader(res.Body, 65536), &opened)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != 200 || !opened.OK {
		return errDenied
	}
	u, err := url.Parse(opened.URL)
	if err != nil || u.Scheme != "wss" || u.User != nil || !strings.HasSuffix(u.Hostname(), ".slack.com") || u.Port() != "" && u.Port() != "443" {
		return errDenied
	}
	dial, stop := context.WithTimeout(ctx, 12*time.Second)
	conn, _, err := websocket.Dial(dial, opened.URL, &websocket.DialOptions{HTTPClient: &http.Client{CheckRedirect: noRedirect.CheckRedirect}})
	stop()
	if err != nil {
		return errDenied
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	return c.consumeSlack(ctx, conn)
}
func (c *Service) consumeSlack(ctx context.Context, conn *websocket.Conn) error {
	// Keep the reader responsive during Slack API calls. At saturation
	// preserve the event without extra reads rather than queuing late acks.
	slots := make(chan struct{}, 4)
	var reads sync.WaitGroup
	defer reads.Wait()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var frame slackEnvelope
		if typ != websocket.MessageText || json.Unmarshal(data, &frame) != nil {
			return errDenied
		}
		if frame.Type == "disconnect" {
			return nil
		}
		if frame.ID == "" {
			continue
		}
		now := time.Now()
		select {
		case slots <- struct{}{}:
			reads.Go(func() {
				defer func() { <-slots }()
				if err := c.ackSlack(ctx, conn, frame, now, true); err != nil {
					_ = conn.CloseNow()
				}
			})
			continue
		default:
		}
		if err := c.ackSlack(ctx, conn, frame, now, false); err != nil {
			return err
		}
	}
}

func (c *Service) ackSlack(ctx context.Context, conn *websocket.Conn, frame slackEnvelope, now time.Time, enrich bool) error {
	// Acknowledge only after the receipt and observation commit together.
	deadline, cancel := context.WithDeadline(ctx, now.Add(2500*time.Millisecond))
	defer cancel()
	if err := c.slackDelivery(deadline, frame, now, enrich); err != nil {
		return err
	}
	ack, _ := json.Marshal(map[string]string{"envelope_id": frame.ID})
	return conn.Write(deadline, websocket.MessageText, ack)
}

func (c *Service) ServeSlack(ctx context.Context) error {
	return c.withProviders(ctx, func(ctx context.Context) {
		var apps sync.WaitGroup
		for _, app := range c.providers().slack {
			if app.appToken != "" {
				apps.Go(func() { c.serveSlackApp(ctx, app) })
			}
		}
		apps.Wait()
	})
}

func (c *Service) serveSlackApp(ctx context.Context, app slackApp) {
	backoff := time.Second
	for ctx.Err() == nil {
		delay := 5 * time.Second
		if c.slackActive(app) {
			started := time.Now()
			session, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- c.slackSocket(session, app) }()
			var err error
			for running := true; running; {
				select {
				case err = <-done:
					if session.Err() != nil {
						err = nil
					}
					running = false
				case <-time.After(10 * time.Second):
					if !c.slackActive(app) {
						stop()
					}
				}
			}
			stop()
			if ctx.Err() != nil {
				return
			}
			if err == nil || time.Since(started) > time.Minute {
				backoff = time.Second
			}
			delay = backoff
			if err != nil {
				c.Metrics.Warn("slack", err)
				backoff = min(time.Minute, backoff*2)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
