package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

// requestReads are the reads behind a search for unanswered requests. The
// owner has to allow all of them without asking.
var requestReads = map[string][]string{
	"gmail":  {"search_threads", "get_message"},
	"slack":  {"slack_read_channel", "slack_read_thread"},
	"github": {"search_pull_requests", "issue_read"},
	"linear": {"ListIssues", "QueryIssueActivity"},
}

func (t target) requestsAllowed(p policy, tool string) bool {
	reads := requestReads[t.Service]
	if len(reads) == 0 || tool != reads[0] || !p.Poll && (t.Service != "slack" || !t.Entry.Events) {
		return false
	}
	for _, name := range reads {
		if rule, ok := permitted(t, p, turn.ToolQuery{Tool: name}, true); !ok || rule.Mode != "allow" {
			return false
		}
	}
	return true
}

func (c *Service) openRequests(ctx context.Context, t target, p policy, q turn.ToolQuery) ([]turn.OpenRequest, error) {
	now := time.Now()
	switch t.Service {
	case "slack":
		var leads []turn.RequestLead
		if json.Unmarshal([]byte(q.Arguments), &leads, json.RejectUnknownMembers(true)) != nil || len(leads) > 60 {
			return nil, errDenied
		}
		return c.slackRequests(ctx, slackRoute{target: t, threads: true, people: true, channels: true, rev: p.Rev}, leads)
	case "github":
		return githubRequests(ctx, t.Token, now)
	case "linear":
		return linearRequests(ctx, t.Token, now)
	}
	return nil, errDenied
}

// noteSlackRequest remembers where the owner asked someone something. The
// text is judged here and never stored.
func (c *Service) noteSlackRequest(ctx context.Context, t slackRoute, frame slackEnvelope) error {
	m := frame.Payload.Event
	if m.Type != "message" || m.Bot != "" || m.Subtype != "" && m.Subtype != "thread_broadcast" && m.Subtype != "file_share" || !slackID.MatchString(m.Channel) || !slackTS.MatchString(m.TS) || m.Thread != "" && !slackTS.MatchString(m.Thread) {
		return nil
	}
	direct := m.ChannelType == "im" || m.ChannelType == "mpim"
	threaded := m.Thread != "" && m.Thread != m.TS
	if !direct && !threaded && !slackMention.MatchString(m.Text) || requestIn(m.Text) == "" {
		return nil
	}
	if !slices.ContainsFunc(frame.Payload.Authorizations, func(a struct {
		Team string `json:"team_id"`
		User string `json:"user_id"`
		Bot  bool   `json:"is_bot"`
	}) bool {
		return !a.Bot && a.User == m.User && a.Team == frame.Payload.Team
	}) {
		return nil
	}
	c.mu.Lock()
	current, p, err := c.lookup(t.ID)
	c.mu.Unlock()
	if err != nil || current.binding() != t.binding() || !current.requestsAllowed(p, "slack_read_channel") {
		return nil
	}
	queue, ok := c.Store.(leadQueue)
	if !ok {
		return nil
	}
	lead := turn.RequestLead{Channel: m.Channel, Message: m.TS}
	if threaded {
		lead.Thread = m.Thread
	}
	return queue.NoteRequest(ctx, "mcp:"+t.Entry.GrantID, lead)
}

type leadQueue interface {
	NoteRequest(ctx context.Context, account string, lead turn.RequestLead) error
}

type slackReply struct {
	slackMessage
	Reactions []struct {
		Users []string `json:"users"`
	} `json:"reactions"`
}

func (c *Service) slackRequests(ctx context.Context, r slackRoute, leads []turn.RequestLead) ([]turn.OpenRequest, error) {
	owner := r.Entry.Credentials["user"]
	found := []turn.OpenRequest{}
	for _, lead := range leads {
		if !slackID.MatchString(lead.Channel) || !slackTS.MatchString(lead.Message) || lead.Thread != "" && !slackTS.MatchString(lead.Thread) {
			return nil, errDenied
		}
		// A direct message is usually answered below it, others in a thread.
		direct := strings.HasPrefix(lead.Channel, "D")
		var later []slackReply
		read := func(method string, args url.Values) bool {
			var page struct {
				OK       bool         `json:"ok"`
				Error    string       `json:"error"`
				Messages []slackReply `json:"messages"`
			}
			args.Set("channel", lead.Channel)
			args.Set("oldest", lead.Message)
			args.Set("inclusive", "true")
			args.Set("limit", "40")
			if !c.slackRead(ctx, r, method, args, &page) {
				return false
			}
			// A deleted message or a channel the owner left settles it.
			if page.OK {
				later = append(later, page.Messages...)
			}
			return true
		}
		ok := true
		if lead.Thread == "" && (direct || strings.HasPrefix(lead.Channel, "G")) {
			ok = read("conversations.history", url.Values{})
		}
		if ok {
			ok = read("conversations.replies", url.Values{"ts": {cmp.Or(lead.Thread, lead.Message)}})
		}
		if !ok {
			// Report nothing instead of an incomplete list, and try later.
			return nil, mcpclient.ErrUnavailable
		}
		if item, ok := c.slackRequest(ctx, r, owner, lead, later); ok {
			found = append(found, item)
		}
	}
	return found, nil
}

func (c *Service) slackRequest(ctx context.Context, r slackRoute, owner string, lead turn.RequestLead, later []slackReply) (turn.OpenRequest, bool) {
	var none turn.OpenRequest
	i := slices.IndexFunc(later, func(m slackReply) bool { return m.TS == lead.Message && m.User == owner })
	if i < 0 {
		return none, false
	}
	asked := later[i]
	// A reaction from someone else is an answer too.
	for _, reaction := range asked.Reactions {
		if slices.ContainsFunc(reaction.Users, func(u string) bool { return u != owner }) {
			return none, false
		}
	}
	after := ""
	for _, m := range later {
		if m.TS <= lead.Message {
			continue
		}
		if m.User != owner {
			return none, false
		}
		if after == "" {
			after = clip(slackPlain(m.Text), 160)
		}
	}
	words := requestIn(slackPlain(asked.Text))
	if words == "" {
		return none, false
	}
	if after != "" {
		// “Never mind” right afterwards changes everything.
		words = clip(words, 300) + " [later, also the owner: " + after + "]"
	}
	to, place := "", ""
	if m := slackMention.FindStringSubmatch(asked.Text); m != nil && m[1] != owner {
		to = c.slackPerson(ctx, r, m[1])
	}
	if strings.HasPrefix(lead.Channel, "D") {
		place = "Direct message"
		var info struct {
			OK      bool `json:"ok"`
			Channel struct {
				User string `json:"user"`
			} `json:"channel"`
		}
		if to == "" && c.slackRead(ctx, r, "conversations.info", url.Values{"channel": {lead.Channel}}, &info) && slackID.MatchString(info.Channel.User) {
			// A note to self and an app expect no follow-up.
			if info.Channel.User == owner || info.Channel.User == "USLACKBOT" {
				return none, false
			}
			to = c.slackPerson(ctx, r, info.Channel.User)
		}
	} else if name := c.slackChannel(ctx, r, lead.Channel); name != "" {
		place = "#" + strings.TrimPrefix(name, "#")
	}
	at, ok := slackTime(lead.Message)
	if !ok {
		return none, false
	}
	return turn.OpenRequest{Thread: lead.Channel + ":" + cmp.Or(lead.Thread, lead.Message), Message: lead.Channel + ":" + lead.Message, To: clip(cmp.Or(to, "someone in Slack"), 160), Subject: clip(cmp.Or(place, "Slack"), 160), Words: words,
		Link: c.slackLink(ctx, r, lead.Channel, lead.Message, lead.Thread), Sent: at}, true
}

func slackTime(ts string) (time.Time, bool) {
	sec, _, _ := strings.Cut(ts, ".")
	var n int64
	if _, err := fmt.Sscan(sec, &n); err != nil {
		return time.Time{}, false
	}
	return time.Unix(n, 0).UTC(), true
}

var slackMarkup = regexp.MustCompile(`<([^>|]*)(?:\|([^>]*))?>`)

// slackPlain turns Slack's markup into words and drops links.
func slackPlain(text string) string {
	text = slackMarkup.ReplaceAllStringFunc(text, func(s string) string {
		m := slackMarkup.FindStringSubmatch(s)
		if m[2] != "" && !strings.HasPrefix(m[1], "http") {
			return m[2]
		}
		return ""
	})
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
}

const githubAPI = "https://api.github.com"

func githubRead(ctx context.Context, token, path string, params url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", githubAPI+path+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "waddleby")
	res, err := noRedirect.Do(req)
	if err != nil {
		return mcpclient.TransportError(err)
	}
	defer func() { _ = res.Body.Close() }()
	if delay, ok := mcpclient.RetryAfter(res, time.Now()); ok {
		return delay
	}
	if res.StatusCode != 200 {
		return mcpclient.ErrUnavailable
	}
	if json.UnmarshalRead(io.LimitReader(res.Body, 4<<20), out) != nil {
		return mcpclient.ErrUnavailable
	}
	return nil
}

type githubUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}
type githubItem struct {
	Number     int        `json:"number"`
	Title      string     `json:"title"`
	URL        string     `json:"html_url"`
	Repository string     `json:"repository_url"`
	User       githubUser `json:"user"`
	Comments   int        `json:"comments"`
	Updated    time.Time  `json:"updated_at"`
}

var githubLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
var githubRepo = regexp.MustCompile(`^https://api\.github\.com/repos/([A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100})$`)
var githubMention = regexp.MustCompile(`(?:^|[^\w/])@([A-Za-z0-9][A-Za-z0-9-]{0,38})`)

func (i githubItem) ref() (repo, ref string, ok bool) {
	m := githubRepo.FindStringSubmatch(i.Repository)
	if m == nil || i.Number < 1 || !strings.HasPrefix(i.URL, "https://github.com/"+m[1]+"/") {
		return "", "", false
	}
	return m[1], fmt.Sprintf("%s#%d", m[1], i.Number), true
}

// githubRequests finds pull requests that wait for someone's review and
// discussions where the owner asked last.
func githubRequests(ctx context.Context, token string, now time.Time) ([]turn.OpenRequest, error) {
	var me githubUser
	if err := githubRead(ctx, token, "/user", nil, &me); err != nil {
		return nil, err
	}
	if !githubLogin.MatchString(me.Login) {
		return nil, errDenied
	}
	search := func(q string, n int) ([]githubItem, error) {
		var page struct {
			Items []githubItem `json:"items"`
		}
		err := githubRead(ctx, token, "/search/issues", url.Values{"q": {q}, "per_page": {fmt.Sprint(n)}, "sort": {"updated"}, "order": {"desc"}}, &page)
		return page.Items, err
	}
	day := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.DateOnly) }
	const two = 48 * time.Hour
	found := []turn.OpenRequest{}
	waiting, err := search("is:pr is:open draft:false review:required author:"+me.Login+" updated:<"+day(two)+" updated:>"+day(30*24*time.Hour), 15)
	if err != nil {
		return nil, err
	}
	for _, item := range waiting {
		repo, ref, ok := item.ref()
		if !ok {
			continue
		}
		var asked struct {
			Users []githubUser `json:"users"`
			Teams []struct {
				Name string `json:"name"`
			} `json:"teams"`
		}
		if err := githubRead(ctx, token, fmt.Sprintf("/repos/%s/pulls/%d/requested_reviewers", repo, item.Number), nil, &asked); err != nil {
			return nil, err
		}
		var names []string
		for _, u := range asked.Users {
			if u.Type != "Bot" && u.Login != me.Login {
				names = append(names, "@"+u.Login)
			}
		}
		for _, t := range asked.Teams {
			names = append(names, t.Name)
		}
		// Nobody was asked, so there is nobody to remind.
		if len(names) == 0 {
			continue
		}
		found = append(found, turn.OpenRequest{Thread: ref, Message: ref + "@" + item.Updated.UTC().Format(time.RFC3339), To: clip(gmailText(strings.Join(names[:min(len(names), 3)], ", ")), 160), Subject: clip(gmailText(ref+" · "+item.Title), 160), Link: item.URL, Sent: item.Updated.UTC(), Review: true})
	}
	open, err := search("is:open commenter:"+me.Login+" updated:<"+day(two)+" updated:>"+day(sentWindow), 12)
	if err != nil {
		return nil, err
	}
	for _, item := range open {
		repo, ref, ok := item.ref()
		if !ok || item.Comments < 1 || slices.ContainsFunc(found, func(r turn.OpenRequest) bool { return r.Thread == ref }) {
			continue
		}
		var comments []struct {
			User      githubUser `json:"user"`
			Body      string     `json:"body"`
			URL       string     `json:"html_url"`
			Created   time.Time  `json:"created_at"`
			Reactions struct {
				Total int `json:"total_count"`
			} `json:"reactions"`
		}
		if err := githubRead(ctx, token, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, item.Number), url.Values{"per_page": {"50"}, "page": {fmt.Sprint((item.Comments + 49) / 50)}}, &comments); err != nil {
			return nil, err
		}
		if len(comments) == 0 {
			continue
		}
		last := comments[len(comments)-1]
		words := requestIn(last.Body)
		if last.User.Login != me.Login || last.Reactions.Total > 0 || words == "" || last.Created.After(now.Add(-two)) || !strings.HasPrefix(last.URL, "https://github.com/"+repo+"/") {
			continue
		}
		to := ""
		if m := githubMention.FindStringSubmatch(last.Body); m != nil && !strings.EqualFold(m[1], me.Login) {
			to = "@" + m[1]
		} else if item.User.Login != me.Login && item.User.Type != "Bot" && githubLogin.MatchString(item.User.Login) {
			to = "@" + item.User.Login
		} else {
			continue // A question to nobody in particular.
		}
		found = append(found, turn.OpenRequest{Thread: ref, Message: last.URL, To: to, Subject: clip(gmailText(ref+" · "+item.Title), 160), Words: words, Link: last.URL, Sent: last.Created.UTC()})
	}
	return found, nil
}

const linearComments = `query($from:DateTimeOrDuration!,$to:DateTimeOrDuration!){viewer{id}
comments(first:40,orderBy:createdAt,filter:{user:{isMe:{eq:true}},createdAt:{gt:$from,lt:$to}}){nodes{id body url createdAt resolvedAt
reactions{user{id}}
issue{identifier title state{type} assignee{id displayName} creator{id displayName} comments(first:20,orderBy:createdAt){nodes{createdAt user{id}}}}}}}`

type linearPerson struct {
	ID   string `json:"id"`
	Name string `json:"displayName"`
}

func linearRequests(ctx context.Context, token string, now time.Time) ([]turn.OpenRequest, error) {
	data, err := json.Marshal(map[string]any{"query": linearComments, "variables": map[string]string{"from": now.Add(-sentWindow).UTC().Format(time.RFC3339), "to": now.Add(-48 * time.Hour).UTC().Format(time.RFC3339)}})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", linearAPI, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	res, err := noRedirect.Do(req)
	if err != nil {
		return nil, mcpclient.TransportError(err)
	}
	defer func() { _ = res.Body.Close() }()
	if delay, ok := mcpclient.RetryAfter(res, now); ok {
		return nil, delay
	}
	var out struct {
		Data *struct {
			Viewer   linearPerson `json:"viewer"`
			Comments struct {
				Nodes []struct {
					ID        string     `json:"id"`
					Body      string     `json:"body"`
					URL       string     `json:"url"`
					Created   time.Time  `json:"createdAt"`
					Resolved  *time.Time `json:"resolvedAt"`
					Reactions []struct {
						User *linearPerson `json:"user"`
					} `json:"reactions"`
					Issue *struct {
						Ref   string `json:"identifier"`
						Title string `json:"title"`
						State struct {
							Type string `json:"type"`
						} `json:"state"`
						Assignee *linearPerson `json:"assignee"`
						Creator  *linearPerson `json:"creator"`
						Comments struct {
							Nodes []struct {
								Created time.Time     `json:"createdAt"`
								User    *linearPerson `json:"user"`
							} `json:"nodes"`
						} `json:"comments"`
					} `json:"issue"`
				} `json:"nodes"`
			} `json:"comments"`
		} `json:"data"`
	}
	if res.StatusCode != 200 || json.UnmarshalRead(io.LimitReader(res.Body, 4<<20), &out) != nil || out.Data == nil || out.Data.Viewer.ID == "" {
		return nil, mcpclient.ErrUnavailable
	}
	me := out.Data.Viewer.ID
	found := []turn.OpenRequest{}
	seen := map[string]bool{}
	for _, m := range out.Data.Comments.Nodes {
		// Newest first. Only the owner's last word on an issue counts.
		if m.Issue == nil || m.Issue.Ref == "" || seen[m.Issue.Ref] {
			continue
		}
		seen[m.Issue.Ref] = true
		words := requestIn(m.Body)
		if words == "" || m.Resolved != nil || m.Issue.State.Type == "completed" || m.Issue.State.Type == "canceled" || !strings.HasPrefix(m.URL, "https://linear.app/") {
			continue
		}
		answered := false
		for _, r := range m.Reactions {
			answered = answered || r.User != nil && r.User.ID != me
		}
		for _, other := range m.Issue.Comments.Nodes {
			answered = answered || other.User != nil && other.Created.After(m.Created)
		}
		if answered {
			continue
		}
		to := ""
		for _, person := range []*linearPerson{m.Issue.Assignee, m.Issue.Creator} {
			if to == "" && person != nil && person.ID != me {
				to = gmailText(person.Name)
			}
		}
		if to == "" {
			continue
		}
		found = append(found, turn.OpenRequest{Thread: m.Issue.Ref, Message: m.ID, To: clip(to, 160), Subject: clip(gmailText(m.Issue.Ref+" · "+m.Issue.Title), 160), Words: words, Link: m.URL, Sent: m.Created.UTC()})
	}
	return found, nil
}
