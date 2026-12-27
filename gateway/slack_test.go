package gateway

import (
	"context"

	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func TestSlackLink(t *testing.T) {
	c, mux := testServer(t)
	c.Providers["slack"] = true
	if err := os.Mkdir(c.accountDir("slack"), 0700); err != nil {
		t.Fatal(err)
	}
	form := settings.Definition("slack")
	if !form.Valid() {
		t.Fatal("invalid Slack settings")
	}
	in := change{Service: "slack", FormRev: form.Revision(), Entry: settings.Values{"name": "Team", "events": true}}
	send(t, mux, "fixture-session", &in, 404)
	const redirect = "https://console.example/oauth/slack/callback"
	if c.ConfigureSlack("123", "test", "xapp-example", "http://external.example/oauth/slack/callback") == nil {
		t.Fatal("insecure callback")
	}
	if err := c.ConfigureSlack("123", "test", "xapp-example", redirect); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(in)
	req := httptest.NewRequest("POST", "https://console.example/v1/settings", strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer fixture-session")
	req.Header.Set("Origin", "https://console.example")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	var links map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &links) != nil {
		t.Fatal("begin", w.Code)
	}
	link, err := url.Parse(links["url"])
	if err != nil || link.Host != "slack.com" || link.Path != "/oauth/v2/authorize" || link.Query().Get("redirect_uri") != redirect || link.Query().Get("state") == "" || !strings.Contains(link.Query().Get("user_scope"), "im:history") {
		t.Fatal("bad OAuth link")
	}
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == "https://slack.com/api/auth.test" {
			if r.FormValue("token") != "xoxp-hidden" || r.Header.Get("Cookie") != "" {
				t.Fatal("unexpected Beeper client authentication")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"user":"Taylor","user_id":"U1","team":"Example","team_id":"T1"}`))}, nil
		}
		id, key, ok := r.BasicAuth()
		if !ok || id != "123" || key != "test" || r.URL.String() != "https://slack.com/api/oauth.v2.access" || r.FormValue("code") != "fixture" {
			t.Fatal("incorrect exchange")
		}
		grant := `{"ok":true,"team":{"id":"T1"},"app_id":"A1","authed_user":{"id":"U1","token_type":"user","scope":"` + strings.Join(c.slack.client.Scopes, ",") + `","access_token":"xoxp-hidden"}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(grant))}, nil
	})
	callback := func(cookie bool, want int) {
		r := httptest.NewRequest("GET", redirect+"?code=fixture&state="+link.Query().Get("state"), nil)
		if cookie {
			r.AddCookie(w.Result().Cookies()[0])
		}
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, r)
		if out.Code != want || want == 303 && out.Header().Get("Location") != "/?linked=linked" {
			t.Fatal("callback", out.Code, out.Header().Get("Location"))
		}
	}
	callback(false, 400)
	callback(true, 303)
	callback(true, 400)
	all, err := c.targets()
	if err != nil || len(all) != 1 || all[0].Token != "xoxp-hidden" || all[0].Service != "slack" {
		t.Fatal("target")
	}
	entry := all[0].Entry
	if !entry.Events || entry.Credentials["user"] != "U1" || entry.Credentials["app"] != "A1" || entry.Credentials["team"] != "T1" {
		t.Fatal("grant binding")
	}
	res := send(t, mux, "fixture-session", nil, 200)
	b, _ := io.ReadAll(res.Body)
	if strings.Contains(string(b), "xoxp-") || strings.Contains(string(b), "xapp-") || strings.Contains(string(b), `"credentials"`) {
		t.Fatal("exposed Slack credentials")
	}
	// Exercise the real Beeper library against fake Web API responses.
	var writes atomic.Int32
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "slack.com" || r.Method != "POST" || r.FormValue("token") != "xoxp-hidden" {
			t.Error("wrong Slack credential or endpoint")
			return nil, io.EOF
		}
		var result string
		switch r.URL.Path {
		case "/api/conversations.history", "/api/conversations.replies":
			if r.FormValue("channel") != "C1" || r.FormValue("limit") != "8" {
				t.Error("unbounded read")
			}
			result = `{"ok":true,"messages":[{"ts":"1234567890.123456","user":"U3","text":"fixture","files":[{"url_private":"private"}],"attachments":[{"is_msg_unfurl":true,"author_name":"Mia","text":"passed on"}]}]}`
		case "/api/users.info":
			result = `{"ok":true,"user":{"id":"U3","real_name":"fixture","profile":{"email":"private"}}}`
		case "/api/users.conversations":
			result = `{"ok":true,"channels":[{"id":"C1","name":"fixture","purpose":{"value":"private"}}]}`
		case "/api/reactions.get":
			result = `{"ok":true,"type":"message","channel":"C1","message":{"text":"private","reactions":[{"name":"fixture","count":1,"users":["U3"]}]}}`
		case "/api/chat.postMessage":
			if r.FormValue("text") != "example" || r.FormValue("channel") != "C1" || r.FormValue("thread_ts") != "1234567890.123456" {
				t.Error("unsafe write")
			}
			writes.Add(1)
			result = `{"ok":true,"channel":"C1","ts":"1234567890.888888"}`
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			return nil, io.EOF
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(result))}, nil
	})
	ctx := t.Context()
	_, pol, err := c.lookup(entry.ID)
	if err != nil || len(pol.Tools) != 6 || !pol.Automation || !c.slackActive() {
		t.Fatal("missing default tools", err)
	}
	if err := c.changePolicy(ctx, gatewayEdit{Action: "discover", ID: entry.ID, Rev: pol.Rev}); err == nil {
		t.Fatal("Slack discovery enabled")
	}
	edit := gatewayEdit{Action: "save", ID: entry.ID, Rev: pol.Rev, Automation: true, Modes: map[string]string{}}
	for _, tool := range pol.Tools {
		edit.Modes[tool.Name] = "allow"
	}
	for tool, args := range map[string]string{
		"slack_list_user_channels": `{}`,
		"slack_read_channel":       `{"channel_id":"C1"}`,
		"slack_read_thread":        `{"channel_id":"C1","message_ts":"1234567890.123456"}`,
		"slack_get_reactions":      `{"channel_id":"C1","message_ts":"1234567890.123456"}`,
		"slack_read_user_profile":  `{"user_id":"U3"}`,
	} {
		q := turn.ToolQuery{Action: "call_mcp_tool", Account: entry.ID, Tool: tool, Arguments: args}
		out, err := c.Invoke(ctx, turn.Scope{Topic: "chat", Scheduled: true}, q)
		if err != nil || !strings.Contains(out, "fixture") || strings.Contains(out, `:"private"`) {
			t.Fatalf("unexpected response %s %s %v", tool, out, err)
		}
		if strings.HasPrefix(tool, "slack_read_") && tool != "slack_read_user_profile" && !strings.Contains(out, "Mia: passed on") {
			t.Fatal("forwarded text is missing", out)
		}
	}
	if c.changePolicy(ctx, edit) == nil {
		t.Fatal("write allowed automatically")
	}
	edit.Modes["slack_send_message"] = "ask"
	if err := c.changePolicy(ctx, edit); err != nil {
		t.Fatal(err)
	}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: entry.ID, Tool: "slack_send_message", Arguments: `{"channel_id":"C1","text":"example","thread_ts":"1234567890.123456"}`}
	invalid := q
	invalid.Arguments = `{"channel_id":"C1","text":"example","url":"https://example.com"}`
	if _, err := c.Invoke(ctx, turn.Scope{Topic: "chat"}, invalid); err == nil {
		t.Fatal("extra parameter allowed")
	}
	if _, err := c.Invoke(ctx, turn.Scope{Topic: "chat", Scheduled: true}, q); err == nil {
		t.Fatal("automation allowed to write")
	}
	result, err := c.Invoke(ctx, turn.Scope{Topic: "chat"}, q)
	var ticket struct {
		ID string `json:"reviewId"`
	}
	if err != nil || json.Unmarshal([]byte(result), &ticket) != nil || ticket.ID == "" || writes.Load() != 0 {
		t.Fatal("approval missing")
	}
	approve := gatewayEdit{Action: "approve", ID: ticket.ID}
	if _, err := c.decide(ctx, approve); err != nil || writes.Load() != 1 {
		t.Fatal("approved write failed", err)
	}
	if _, err := c.decide(ctx, approve); err == nil || writes.Load() != 1 {
		t.Fatal("approval reused")
	}

}

type slackStore struct {
	fixture
	got     []string
	origins []connector.Origin
}

func (s *slackStore) Webhook(_ context.Context, a connector.Account, id, kind, channel string, origin connector.Origin, _ time.Time) error {
	s.got = append(s.got, a.ID+" "+id+" "+kind+" "+channel)
	s.origins = append(s.origins, origin.Clean())
	return nil
}
func TestSlackSocket(t *testing.T) {
	c, _ := testServer(t)
	f := &slackStore{}
	c.Store = f
	c.Providers["slack"] = true
	if err := c.ConfigureSlack("123", "test", "xapp-example", "https://console.example/oauth/slack/callback"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.accountDir("slack"), 0700); err != nil {
		t.Fatal(err)
	}
	entry := settings.Entry{ID: "slack_0123456789abcdef", Name: "Test", Events: true, Token: "xoxp-test", GrantID: "grant", Credentials: map[string]string{"team": "T1", "user": "U1", "app": "A1", "client": "123"}}
	if err := settings.Save(c.accountDir("slack"), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	target, _, err := c.lookup(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	read := mcpclient.Tool{Name: "slack_read_channel", Read: true}
	write := mcpclient.Tool{Name: "slack_send_message", Read: true}
	policy := policy{Binding: target.binding(), Rev: "1", Automation: true, Tools: []rule{{Tool: read, Mode: "allow"}, {Tool: write, Mode: "allow"}}}
	if _, ok := permitted(target, policy, turn.ToolQuery{Tool: write.Name}, false); ok {
		t.Fatal("write escaped approval")
	}
	if !c.slackActive() {
		t.Fatal("live update opt-in did not activate defaults")
	}
	save := func() {
		if err := settings.Save(c.policyDir(), "permissions-"+entry.ID, policy); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if !c.slackActive() {
		t.Fatal("missing consent")
	}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "slack.com" {
			return original.RoundTrip(r)
		}
		data := `{"ok":false}`
		if r.URL.Path == "/api/auth.test" {
			data = `{"ok":true,"url":"https://studio.slack.com/","team_id":"T1"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	frame := fmt.Sprintf(`{"envelope_id":"env","type":"events_api","payload":{"type":"event_callback","event_id":"EvTEST","team_id":"T1","api_app_id":"A1","event_time":%d,"authorizations":[{"team_id":"T1","user_id":"U1","is_bot":false}],"event":{"type":"message","channel":"D1","channel_type":"im","user":"U2","ts":"1234567890.123456","text":"private payload"}}}`, time.Now().Unix())
	deliver := func(raw string) {
		var ev slackEnvelope
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		if err := c.slackDelivery(t.Context(), ev, time.Now(), true); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"U2", "U1"}, {"T1", "T2"}, {"U1", "U3"}, {"A1", "A2"}, {"false", "true"}, {`"im"`, `"channel"`}, {`"user":"U2"`, `"user":"U2","bot_id":"B1"`}} {
		deliver(strings.Replace(frame, pair[0], pair[1], 1))
	}
	if len(f.got) != 0 {
		t.Fatal("misrouted event")
	}
	deliver(frame)
	if len(f.got) != 1 || f.got[0] != entry.ID+" EvTEST direct message from U2 at 1234567890.123456 · private payload D1" {
		t.Fatal("unexpected delivery")
	}
	deliver(strings.NewReplacer(`"im"`, `"channel"`, "private payload", "Hi <@U1>").Replace(frame))
	if len(f.got) != 2 {
		t.Fatal("mention missing")
	}
	thread := strings.NewReplacer(`"im"`, `"channel"`, `"text":`, `"thread_ts":"1234567890.111111","text":`).Replace(frame)
	deliver(thread)
	if len(f.got) != 2 {
		t.Fatal("thread read bypassed permission")
	}
	policy.Tools = append(policy.Tools, rule{Mode: "allow", Read: true, Name: "slack_read_thread"})
	save()
	deliver(thread)
	if len(f.got) != 3 || !strings.Contains(f.got[2], "reply to 1234567890.111111") || !strings.Contains(f.got[2], "private payload") {
		t.Fatal("thread missing")
	}
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	const parent = "1234567890.000000"
	const targetTS = "1234567890.000001"
	const reply = `{"ok":true,"channel":"C5","message":{"ts":"1234567890.000001","user":"U3","thread_ts":"1234567890.000000","text":"Thursday works"}}`
	const threadPage = `{"ok":true,"messages":[{"ts":"1234567890.000000","user":"U4","text":"Which day?"},{"ts":"1234567890.000001","thread_ts":"1234567890.000000","text":"Thursday works"},{"ts":"1234567890.000002","thread_ts":"1234567890.000000","text":"Agreed"},{"ts":"1234567890.000003","thread_ts":"1234567890.987654","text":"unrelated"}]}`
	reaction := func(kind string) string {
		return strings.Replace(frame, `"type":"message"`, `"type":"`+kind+`","reaction":"eyes","item_user":"U3","item":{"type":"message","channel":"C5","ts":"1234567890.000001"}`, 1)
	}
	checkConcurrentSlackRead(t, c, frame, reaction("reaction_added"))
	for _, tc := range []struct {
		name, mode, message string
		reads               int
		want                []string
	}{
		{"standalone", "allow", `{"ok":true,"channel":"C5","message":{"ts":"1234567890.000001","text":"standalone"}}`, 1, nil},
		{"thread reply", "allow", reply, 2, []string{"Thread " + parent, "Reacted to · U3 · Thursday works", "Parent · U4 · Which day?", "Reply · Agreed"}},
		{"parent", "allow", `{"ok":true,"channel":"C5","message":{"ts":"1234567890.000001","reply_count":1,"text":"Root"}}`, 2, []string{"Thread " + targetTS, "Reacted to · Root", "Reply · Agreed"}},
		{"blocked", "blocked", reply, 0, nil},
		{"approval needed", "ask", reply, 0, nil},
		{"different channel", "allow", strings.Replace(reply, "C5", "C9", 1), 1, nil},
		{"different message", "allow", strings.Replace(reply, targetTS, "1234567890.222222", 1), 1, nil},
		{"missing parent", "allow", reply, 2, []string{"Thread " + parent, "Thursday works"}},
		{"revoked during read", "allow", reply, 2, nil},
		{"rate limited", "allow", reply, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"reaction_added", "reaction_removed"} {
				c.slack.retryAt.Store(0)
				policy.Tools[2].Mode = tc.mode
				save()
				reads := 0
				http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
					reads++
					q := r.URL.Query()
					if r.Method != "GET" || r.URL.Host != "slack.com" || r.Header.Get("Authorization") != "Bearer xoxp-test" || q.Get("channel") != "C5" {
						t.Fatal("wrong read identity")
					}
					data := tc.message
					switch r.URL.Path {
					case "/api/reactions.get":
						if q.Get("timestamp") != targetTS {
							t.Fatal("wrong message")
						}
						if tc.name == "rate limited" {
							return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody}, nil
						}
					case "/api/conversations.replies":
						data = threadPage
						root := parent
						if tc.name == "parent" {
							root = targetTS
							data = strings.ReplaceAll(threadPage, parent, root)
						}
						if q.Get("ts") != root || q.Get("limit") != "4" {
							t.Fatal("wrong thread scope")
						}
						if tc.name == "missing parent" {
							data = `{"ok":false,"error":"thread_not_found"}`
						}
						if tc.name == "revoked during read" {
							policy.Tools[2].Mode = "blocked"
							save()
						}
					default:
						t.Fatal("unexpected Slack request")
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
				})
				count := len(f.got)
				deliver(reaction(kind))
				if tc.name == "rate limited" {
					deliver(reaction(kind))
					count++
				}
				if reads != tc.reads || len(f.got) != count+1 {
					t.Fatalf("reads %d, deliveries %d", reads, len(f.got)-count)
				}
				got := f.got[count]
				if !strings.Contains(got, kind+" by U2 :eyes: on message "+targetTS+" by U3") || !strings.HasSuffix(got, " C5") {
					t.Fatal("missing reaction metadata")
				}
				if strings.Contains(got, "unrelated") || strings.Count(got, "Thursday works") > 1 || tc.want == nil && strings.Contains(got, "Thread ") || strings.Contains(got, "standalone") {
					t.Fatal("extraneous context", got)
				}
				for _, want := range tc.want {
					if !strings.Contains(got, want) {
						t.Fatal("missing", want, got)
					}
				}
			}
		})
	}
	t.Run("audience", func(t *testing.T) {
		policy.Tools[2].Mode = "allow"
		policy.Tools = append(policy.Tools, rule{Mode: "allow", Read: true, Name: "slack_read_user_profile"}, rule{Mode: "allow", Read: true, Name: "slack_list_user_channels"})
		save()
		c.slack.retryAt.Store(0)
		checkSlackAudience(t, f, frame, deliver)
	})
	t.Run("earlier messages", func(t *testing.T) { checkSlackEarlier(t, f, frame, deliver) })
	count := len(f.got)
	policy.Tools[0].Mode = "blocked"
	save()
	deliver(frame)
	if c.slackActive() || len(f.got) != count {
		t.Fatal("revoked permissions still active")
	}
}

// Two colleagues in a channel must not look like a request to the owner.
func checkSlackAudience(t *testing.T, f *slackStore, frame string, deliver func(string)) {
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		q, data := r.URL.Query(), `{"ok":false}`
		switch r.URL.Path {
		case "/api/users.info":
			data = `{"ok":true,"user":{"id":"` + q.Get("user") + `","real_name":"` + map[string]string{"U7": "Mia Keller", "U8": "Jonas [x](https://bad.example)"}[q.Get("user")] + `"}}`
		case "/api/conversations.info":
			data = `{"ok":true,"channel":{"id":"` + q.Get("channel") + `","name":"venue"}}`
		case "/api/conversations.replies":
			switch root := q.Get("ts"); root {
			case "1234567800.000001":
				data = `{"ok":true,"messages":[{"ts":"` + root + `","user":"U8","subscribed":false}]}`
			case "1234567800.000002":
				data = `{"ok":true,"messages":[{"ts":"` + root + `","user":"U8","subscribed":true}]}`
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	message := func(channel, kind, extra, text string) string {
		return strings.NewReplacer(`"D1"`, `"`+channel+`"`, `"im"`, `"`+kind+`"`, `"user":"U2"`, `"user":"U7"`+extra, "private payload", text).Replace(frame)
	}
	const link = "https://studio.slack.com/archives/"
	for _, tc := range []struct{ name, raw, audience, text, link string }{
		{"direct", message("D7", "im", "", "Lunch?"), "direct", " · Mia Keller: Lunch?", link + "D7/p1234567890123456"},
		{"mention", message("C7", "channel", "", "<@U1> can <@U8> join <#C9|venue>?"), "direct", "Mia Keller in #venue: @you can @Jonas x(https://bad.example) join #venue?", link + "C7/p1234567890123456"},
		{"between others", message("C7", "channel", `,"thread_ts":"1234567800.000001"`, "<@U8> did you book it?"), "others", "Mia Keller in #venue: @Jonas", link + "C7/p1234567890123456?thread_ts=1234567800.000001&cid=C7"},
		{"followed", message("C7", "channel", `,"thread_ts":"1234567800.000002"`, "Booked"), "thread", ": Booked", link},
		{"own thread", message("C7", "channel", `,"thread_ts":"1234567800.000001","parent_user_id":"U1"`, "Booked"), "direct", ": Booked", link},
		{"unknown", message("C7", "channel", `,"thread_ts":"1234567800.000003"`, "Booked"), "", ": Booked", link},
		{"forwarded", message("C7", "channel", `,"attachments":[{"is_share":true,"author_name":"Status bot","text":"<@U1> <@U8> the booking page is down"}]`, "<@U1> can you look?"), "direct", "Mia Keller in #venue: @you can you look? | Forwarded message from Status bot: @you @Jonas x(https://bad.example) the booking page is down", link},
		{"only forwarded", message("D7", "im", `,"attachments":[{"is_share":true,"fallback":"The hall is booked"}]`, ""), "direct", "Mia Keller: Forwarded message: The hall is booked", link},
		{"alert", message("C7", "channel", `,"bot_id":"B1","thread_ts":"1234567800.000001"`, "<@U1> the booking page is down"), "direct", "Mia Keller in #venue: @you the booking page is down", link},
		{"team", message("C7", "channel", `,"thread_ts":"1234567800.000001"`, "<!subteam^S1|@crew> booked"), "", "@crew booked", link},
	} {
		deliver(tc.raw)
		got, origin := f.got[len(f.got)-1], f.origins[len(f.origins)-1]
		if origin.Audience != tc.audience || !strings.Contains(got, tc.text) || !strings.Contains(got, "from U7 at 1234567890.123456 · ") || !strings.HasPrefix(origin.Link, tc.link) {
			t.Errorf("%s: %q %+v", tc.name, got, origin)
		}
	}
	count := len(f.got)
	for name, raw := range map[string]string{
		"bot chatter":         message("C7", "channel", `,"bot_id":"B1"`, "<@U8> the booking page is down"),
		"bot message":         message("D7", "im", `,"bot_id":"B1"`, "Weekly digest"),
		"named in a forward":  message("C7", "channel", `,"attachments":[{"is_share":true,"text":"<@U1> look"}]`, "Interesting"),
		"named by a bot card": message("C7", "channel", `,"bot_id":"B1","attachments":[{"text":"<@U1> look"}]`, "Build 7"),
	} {
		if deliver(raw); len(f.got) != count {
			t.Fatal("stored", name)
		}
	}
	// An older integration has no user, only its own ID.
	deliver(strings.Replace(message("C7", "channel", `,"subtype":"bot_message","bot_id":"B1","attachments":[{"text":"card"}]`, "<@U1> paused"), `"user":"U7",`, "", 1))
	if len(f.got) != count+1 || !strings.Contains(f.got[count], "mention from B1 at 1234567890.123456 · @you paused C7") {
		t.Fatal("missed an integration", f.got[count:])
	}
	// Writing in a thread makes later replies relevant.
	count = len(f.got)
	deliver(strings.Replace(message("C7", "channel", `,"thread_ts":"1234567800.000001"`, "I can help"), `"user":"U7"`, `"user":"U1"`, 1))
	if len(f.got) != count {
		t.Fatal("stored the owner's own message")
	}
	deliver(message("C7", "channel", `,"thread_ts":"1234567800.000001"`, "Thanks"))
	if f.origins[len(f.origins)-1].Audience != "thread" {
		t.Error("missed the owner's reply", f.origins[len(f.origins)-1])
	}
	for target, want := range map[string]string{"U1": "direct", "U8": "others"} {
		deliver(strings.Replace(frame, `"type":"message"`, `"type":"reaction_added","reaction":"eyes","item_user":"`+target+`","item":{"type":"message","channel":"C7","ts":"1234567890.000001"}`, 1))
		if o := f.origins[len(f.origins)-1]; o.Audience != want || o.Link != link+"C7/p1234567890000001" {
			t.Error("reaction", target, o)
		}
	}
}

// A short request is only clear with what was said before it.
func checkSlackEarlier(t *testing.T, f *slackStore, frame string, deliver func(string)) {
	const root = "1234560000.000001"
	var thread, history string
	var reads []string
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		q, data := r.URL.Query(), `{"ok":false}`
		switch r.URL.Path {
		case "/api/users.info":
			data = `{"ok":true,"user":{"id":"` + q.Get("user") + `","real_name":"` + map[string]string{"U7": "Mia Keller", "U6": "Jonas Frei", "U9": "Status bot"}[q.Get("user")] + `"}}`
		case "/api/conversations.replies", "/api/conversations.history":
			if q.Get("latest") == "" {
				break // Who follows the thread. Slack does not say here.
			}
			reads = append(reads, strings.TrimPrefix(r.URL.Path, "/api/conversations."))
			if q.Get("channel") != "C6" || q.Get("latest") != "1234567890.123456" || q.Get("inclusive") != "" {
				t.Error("read beyond the event", q)
			}
			data = thread
			if strings.HasSuffix(r.URL.Path, "history") {
				data = history
			} else if q.Get("limit") == "1" {
				data = `{"ok":true,"has_more":true,"messages":[{"ts":"` + root + `","thread_ts":"` + root + `","user":"U9","text":"Alert: payments"}]}`
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	reply := func(ts, user, text string) string {
		return `{"ts":"` + ts + `","thread_ts":"` + root + `","user":"` + user + `","text":"` + text + `"}`
	}
	send := func(extra, text string) string {
		reads = nil
		deliver(strings.NewReplacer(`"D1"`, `"C6"`, `"im"`, `"channel"`, `"user":"U2"`, `"user":"U7"`+extra, "private payload", text).Replace(frame))
		var said []string
		for _, s := range f.origins[len(f.origins)-1].Earlier {
			said = append(said, s.From+" ("+s.Ago+"): "+s.Text)
		}
		return strings.Join(said, "\n")
	}
	inThread := `,"thread_ts":"` + root + `"`
	last := strings.Join([]string{reply("1234564290.000001", "U6", "one"), reply("1234564290.000002", "U9", "All payments fail"), reply("1234567290.000001", "U1", "Looking"),
		reply("1234567590.000001", "U6", "<@U1> thanks &amp; <@U7>"), `{"ts":"1234567830.000001","thread_ts":"` + root + `","username":"Pager","subtype":"bot_message","attachments":[{"fallback":"Still down"}]}`}, ",")
	const want = "Status bot (2 h): Alert: payments\nStatus bot (1 h): All payments fail\nyou (10 min): Looking\nJonas Frei (5 min): @you thanks & @Mia Keller\nPager (1 min): Still down"

	thread = `{"ok":true,"messages":[` + reply(root, "U9", "Alert: payments") + "," + last + `]}`
	if got := send(inThread, "<@U1> can you help?"); got != want {
		t.Errorf("thread: %s", got)
	}
	if text := f.got[len(f.got)-1]; strings.Contains(text, "payments") {
		t.Error("mixed the context into the event", text)
	}
	// Slack may leave out the start of the thread.
	thread = `{"ok":true,"messages":[` + last + `]}`
	if got := send(inThread, "<@U1> can you help?"); got != want {
		t.Errorf("start missing: %s", got)
	}
	// A page that is not the end of the thread would show the wrong messages.
	thread = `{"ok":true,"has_more":true,"messages":[` + last + `]}`
	if got := send(inThread, "<@U1> can you help?"); got != "Status bot (2 h): Alert: payments" {
		t.Errorf("busy thread: %s", got)
	}
	history = `{"ok":true,"has_more":true,"messages":[{"ts":"1234567590.000001","user":"U6","text":"All payments fail"},{"ts":"1234567290.000001","user":"U6","subtype":"channel_join","text":"joined"},{"ts":"1234564290.000001","user":"U9","text":"Alert"}]}`
	if got := send("", "<@U1> can you help?"); got != "Status bot (1 h): Alert\nJonas Frei (5 min): All payments fail" || strings.Join(reads, " ") != "history" {
		t.Errorf("channel: %s %v", got, reads)
	}
	// No answer from Slack still leaves the message.
	history = `{"ok":false,"error":"ratelimited"}`
	count := len(f.got)
	if got := send("", "<@U1> can you help?"); got != "" || len(f.got) != count+1 {
		t.Errorf("failed read: %q", got)
	}
	// Nobody addressed the owner, so nothing more is read.
	if send(inThread, "<!subteam^S1|@crew> booked"); len(reads) != 0 {
		t.Error("read a conversation without need", reads)
	}
}

func TestSlackExcerpt(t *testing.T) {
	got := slackExcerpt("one\x00two\n" + strings.Repeat("🌙", 900))
	if len(got) > 2048 || !strings.HasPrefix(got, "one two ") || !strings.HasSuffix(got, "🌙…") || strings.ContainsRune(got, '�') {
		t.Fatal("invalid excerpt")
	}
}

// A blocked Slack API read must not delay a different envelope's acknowledgement.
func checkConcurrentSlackRead(t *testing.T, c *Service, frame, reaction string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/reactions.get" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":false}`))}, nil
		}
		close(started)
		select {
		case <-release:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":false}`))}, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	done := make(chan error, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		done <- c.consumeSlack(ctx, conn)
	}))
	defer s.Close()
	peer, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.URL, "http"), &websocket.DialOptions{HTTPClient: &http.Client{Transport: prev}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.CloseNow() }()
	if err = peer.Write(ctx, websocket.MessageText, []byte(strings.Replace(reaction, `"env"`, `"pending"`, 1))); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("reaction lookup did not start")
	}
	if err = peer.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
		t.Fatal(err)
	}
	_, ack, err := peer.Read(ctx)
	if err != nil || string(ack) != `{"envelope_id":"env"}` {
		t.Fatal("missing ack", err)
	}
	close(release)
	_, ack, err = peer.Read(ctx)
	if err != nil || string(ack) != `{"envelope_id":"pending"}` {
		t.Fatal("missing reaction ack", err)
	}
	if err = peer.Write(ctx, websocket.MessageText, []byte(`{"type":"disconnect"}`)); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSlackBrowserOnly(t *testing.T) {
	c, mux := testServer(t)
	c.Providers["slack"] = true
	if err := os.Mkdir(c.accountDir("slack"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.ConfigureSlack("123", "synthetic-secret", "", "https://console.example/oauth/slack/callback"); err != nil {
		t.Fatal(err)
	}
	res := send(t, mux, "fixture-session", nil, 200)
	data, _ := io.ReadAll(res.Body)
	var settingsPanel panel
	if json.Unmarshal(data, &settingsPanel) != nil || strings.Contains(string(data), "synthetic-secret") {
		t.Fatal("invalid public settings")
	}
	g := settingsPanel.Groups["slack"]
	if len(g.Form.Fields) != 1 || g.Form.Fields[0].Key != "name" || g.Form.Authorization != "oauth" {
		t.Fatal("expected a label and browser OAuth only")
	}
	apps, err := c.LinkedApps()
	if err != nil || len(apps.Setups) != 1 || apps.Setups[0].Authorization != "oauth" || apps.Setups[0].Service != "slack" {
		t.Fatal("missing paired login", err)
	}
	in := change{Service: "slack", FormRev: g.FormRev, Entry: settings.Values{"name": "Work"}}
	data, _ = json.Marshal(in)
	req := httptest.NewRequest("POST", "https://console.example/v1/settings", strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer fixture-session")
	req.Header.Set("Origin", "https://console.example")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), "synthetic-secret") {
		t.Fatal("unsafe link")
	}
	var link map[string]string
	if json.Unmarshal(w.Body.Bytes(), &link) != nil {
		t.Fatal("no link")
	}
	u, err := url.Parse(link["url"])
	if err != nil || u.Host != "slack.com" || u.Query().Get("client_id") != "123" || u.Query().Get("state") == "" {
		t.Fatal("wrong direct URL")
	}
	f := c.pending[u.Query().Get("state")]
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	verifiedUser := "OTHER"
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		var payload string
		switch r.URL.String() {
		case "https://slack.com/api/oauth.v2.access":
			payload = `{"ok":true,"team":{"id":"T1"},"app_id":"A1","authed_user":{"id":"U1","token_type":"user","scope":"` + strings.Join(c.slack.client.Scopes, ",") + `","access_token":"xoxp-test"}}`
		case "https://slack.com/api/auth.test":
			payload = `{"ok":true,"team_id":"T1","user_id":"` + verifiedUser + `"}`
		default:
			t.Fatal("unexpected network destination")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	if err := c.finishSlack(t.Context(), f, "synthetic"); err == nil {
		t.Fatal("accepted mismatched user")
	}
	if targets, _ := c.targets(); len(targets) != 0 {
		t.Fatal("stored unverified token")
	}
	verifiedUser = "U1"
	if err := c.finishSlack(t.Context(), f, "synthetic"); err != nil {
		t.Fatal(err)
	}
	if targets, _ := c.targets(); len(targets) != 1 || targets[0].Entry.Events || c.slackActive() {
		t.Fatal("failed user-only login")
	}
}
