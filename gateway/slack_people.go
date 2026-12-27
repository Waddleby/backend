package gateway

import (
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

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/mcpclient"
)

// slackDetail is what an event leaves out. Every field is optional, so a slow
// or refused lookup only makes the observation less readable.
type slackDetail struct {
	extra, channel string
	names          map[string]string
	origin         connector.Origin
}

// slackFacts remembers names, workspace addresses and followed threads for one
// process. A failed lookup is remembered briefly to avoid repeating it.
type slackFacts struct {
	mu    sync.Mutex
	known map[string]slackFact
}
type slackFact struct {
	value   string
	expires time.Time
}

func (f *slackFacts) set(key, value string, ttl time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.known == nil || len(f.known) >= 4096 {
		f.known = map[string]slackFact{}
	}
	f.known[key] = slackFact{value, time.Now().Add(ttl)}
}

func (f *slackFacts) get(key string, ttl time.Duration, read func() string) string {
	f.mu.Lock()
	fact, ok := f.known[key]
	f.mu.Unlock()
	if ok && time.Now().Before(fact.expires) {
		return fact.value
	}
	value := read()
	if value == "" {
		ttl = time.Minute
	}
	f.set(key, value, ttl)
	return value
}

func (r slackRoute) fact(kind, id string) string {
	return strings.Join([]string{r.ID, r.Entry.GrantID, kind, id}, "|")
}

// slackRead performs one fixed lookup for a matched Socket Mode delivery. No
// model-supplied URL, method, channel or query is accepted.
func (c *Service) slackRead(ctx context.Context, route slackRoute, method string, args url.Values, dst any) bool {
	if ctx.Err() != nil || time.Now().UnixMilli() < c.slack.retryAt.Load() || !c.current(route.target, route.rev) {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://slack.com/api/"+method+"?"+args.Encode(), nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+route.Token)
	response, err := noRedirect.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if delay, ok := mcpclient.RetryAfter(response, time.Now()); ok {
		c.slack.retryAt.Store(delay.Until.UnixMilli())
	}
	return response.StatusCode == http.StatusOK && json.UnmarshalRead(io.LimitReader(response.Body, 512<<10), dst) == nil
}

func slackName(s string) string {
	s = gmailText(strings.NewReplacer("·", " ", "<", "", ">", "", "[", "", "]", "").Replace(s))
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return s
}

func (c *Service) slackPerson(ctx context.Context, r slackRoute, id string) string {
	if !r.people || !slackID.MatchString(id) {
		return ""
	}
	return c.slack.facts.get(r.fact("person", id), 24*time.Hour, func() string {
		var reply struct {
			OK   bool `json:"ok"`
			User struct {
				ID      string `json:"id"`
				Name    string `json:"real_name"`
				Profile struct {
					Display string `json:"display_name"`
				} `json:"profile"`
			} `json:"user"`
		}
		if !c.slackRead(ctx, r, "users.info", url.Values{"user": {id}}, &reply) || !reply.OK || reply.User.ID != id {
			return ""
		}
		if name := slackName(reply.User.Name); name != "" {
			return name
		}
		return slackName(reply.User.Profile.Display)
	})
}

func (c *Service) slackChannel(ctx context.Context, r slackRoute, id string) string {
	if !r.channels || strings.HasPrefix(id, "D") {
		return ""
	}
	return c.slack.facts.get(r.fact("channel", id), 24*time.Hour, func() string {
		var reply struct {
			OK      bool `json:"ok"`
			Channel struct {
				ID    string `json:"id"`
				Name  string `json:"name"`
				Group bool   `json:"is_mpim"`
			} `json:"channel"`
		}
		if !c.slackRead(ctx, r, "conversations.info", url.Values{"channel": {id}}, &reply) || !reply.OK || reply.Channel.ID != id || reply.Channel.Group {
			return ""
		}
		return slackName(reply.Channel.Name)
	})
}

// slackLink builds the same address as Copy link in Slack. The workspace host
// comes from auth.test for this grant.
func (c *Service) slackLink(ctx context.Context, r slackRoute, channel, ts, thread string) string {
	host := c.slack.facts.get(r.fact("workspace", ""), 24*time.Hour, func() string {
		var reply struct {
			OK   bool   `json:"ok"`
			URL  string `json:"url"`
			Team string `json:"team_id"`
		}
		if !c.slackRead(ctx, r, "auth.test", url.Values{}, &reply) || !reply.OK || reply.Team != r.Entry.Credentials["team"] {
			return ""
		}
		u, err := url.Parse(reply.URL)
		if err != nil || u.Scheme != "https" {
			return ""
		}
		return u.Host
	})
	if host == "" {
		return ""
	}
	link := "https://" + host + "/archives/" + channel + "/p" + strings.ReplaceAll(ts, ".", "")
	if thread != "" && thread != ts {
		link += "?thread_ts=" + thread + "&cid=" + channel
	}
	return link
}

// followsThread asks whether Slack itself would notify the owner about a reply.
// An unknown answer stays empty and leaves the judgment to the assistant.
func (c *Service) followsThread(ctx context.Context, r slackRoute, channel, thread string) string {
	return c.slack.facts.get(r.fact("thread", channel+thread), 10*time.Minute, func() string {
		var page struct {
			OK       bool `json:"ok"`
			Messages []struct {
				TS         string   `json:"ts"`
				User       string   `json:"user"`
				Subscribed *bool    `json:"subscribed"`
				Repliers   []string `json:"reply_users"`
			} `json:"messages"`
		}
		if !r.threads || !c.slackRead(ctx, r, "conversations.replies", url.Values{"channel": {channel}, "ts": {thread}, "limit": {"1"}}, &page) || !page.OK || len(page.Messages) == 0 || page.Messages[0].TS != thread {
			return ""
		}
		root, owner := page.Messages[0], r.Entry.Credentials["user"]
		switch {
		case root.User == owner || slices.Contains(root.Repliers, owner) || root.Subscribed != nil && *root.Subscribed:
			return connector.AudienceThread
		case root.Subscribed != nil:
			return connector.AudienceOthers
		}
		return ""
	})
}

var slackMention = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^>]*)?>`)
var slackReference = regexp.MustCompile(`<(?:#[A-Z0-9]+\|([^>]+)|!subteam\^[A-Z0-9]+\|([^>]+)|!(here|channel|everyone)[^>]*|(?:https?|mailto):[^>|]+\|([^>]+)|((?:https?|mailto):[^>|]+))>`)

// audience uses only the event. Nobody but the owner decides what a group
// mention covers, so a team mention stays open.
func (m slackEvent) audience(owner string) string {
	switch {
	case strings.HasPrefix(m.Type, "reaction_"):
		if m.ItemUser == "" {
			return ""
		}
		if m.ItemUser == owner {
			return connector.AudienceDirect
		}
		return connector.AudienceOthers
	case m.ChannelType == "im", m.mentions(owner), m.Parent == owner:
		return connector.AudienceDirect
	case m.ChannelType == "mpim":
		return connector.AudienceThread
	}
	return ""
}

func (c *Service) slackDetails(ctx context.Context, r slackRoute, m slackEvent) slackDetail {
	owner := r.Entry.Credentials["user"]
	d := slackDetail{names: map[string]string{}}
	channel, ts, thread := m.Channel, m.TS, m.Thread
	if strings.HasPrefix(m.Type, "reaction_") {
		channel, ts, thread = m.Item.Channel, m.Item.TS, ""
	}
	people := append([]string{m.User}, slackMentioned(m.Text+" "+m.Attachments.forwarded())...)
	var reads sync.WaitGroup
	reads.Go(func() { c.slackNames(ctx, r, d.names, people) })
	reads.Go(func() { d.channel = c.slackChannel(ctx, r, channel) })
	reads.Go(func() { d.origin.Link = c.slackLink(ctx, r, channel, ts, thread) })
	audience := m.audience(owner)
	d.origin.Audience = audience
	if audience == "" && m.Type == "message" && thread != "" && thread != ts && !strings.Contains(m.Text, "<!subteam^") {
		reads.Go(func() { d.origin.Audience = c.followsThread(ctx, r, channel, thread) })
	}
	// Most messages that reach the owner are known from the event alone.
	var before []slackMessage
	if audience == connector.AudienceDirect || audience == connector.AudienceThread {
		reads.Go(func() { before = c.earlier(ctx, r, m) })
	}
	reads.Wait()
	if audience == "" && d.origin.Audience == connector.AudienceThread {
		before = c.earlier(ctx, r, m)
	}
	people = nil
	for _, s := range before {
		people = append(append(people, s.User), slackMentioned(s.said())...)
	}
	c.slackNames(ctx, r, d.names, people)
	d.origin.Earlier = d.said(before, m, owner)
	return d
}

func slackMentioned(text string) []string {
	var people []string
	for _, found := range slackMention.FindAllStringSubmatch(text, -1) {
		people = append(people, found[1])
	}
	return people
}

// slackNames adds up to six missing names.
func (c *Service) slackNames(ctx context.Context, r slackRoute, known map[string]string, people []string) {
	var ids []string
	for _, id := range people {
		if id != r.Entry.Credentials["user"] && known[id] == "" && !slices.Contains(ids, id) && len(ids) < 6 {
			ids = append(ids, id)
		}
	}
	names := make([]string, len(ids))
	var reads sync.WaitGroup
	for i, id := range ids {
		reads.Go(func() { names[i] = c.slackPerson(ctx, r, id) })
	}
	reads.Wait()
	for i, id := range ids {
		if names[i] != "" {
			known[id] = names[i]
		}
	}
}

// describe keeps the exact IDs in the header, which later reads and links need,
// and makes the rest readable. Names are untrusted text like the message.
func (d slackDetail) describe(m slackEvent, owner, text string) string {
	who := d.names[m.User]
	if who != "" && d.channel != "" {
		who += " in #" + d.channel
	}
	if m.Type != "message" {
		if who != "" {
			text += " · " + who
		}
		return text
	}
	head, body, _ := strings.Cut(text, " · ")
	body = d.readable(body, owner)
	if who != "" {
		body = who + ": " + body
	}
	return head + " · " + slackExcerpt(body)
}

// readable replaces Slack's markup with names and words.
func (d slackDetail) readable(body, owner string) string {
	body = slackMention.ReplaceAllStringFunc(body, func(s string) string {
		id := slackMention.FindStringSubmatch(s)[1]
		if id == owner {
			return "@you"
		}
		if name := d.names[id]; name != "" {
			return "@" + name
		}
		return "@someone"
	})
	body = slackReference.ReplaceAllStringFunc(body, func(s string) string {
		part := slackReference.FindStringSubmatch(s)
		switch {
		case part[1] != "":
			return "#" + part[1]
		case part[2] != "":
			return part[2]
		case part[3] != "":
			return "@" + part[3]
		case part[4] != "":
			return part[4]
		}
		return part[5]
	})
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(body)
}
