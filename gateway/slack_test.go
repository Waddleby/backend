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
	if _, err := newSlackApp("Team", "123", "test", "xapp-example", "http://external.example/oauth/slack/callback"); err == nil {
		t.Fatal("insecure callback")
	}
	app := useSlack(t, c, redirect)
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
		grant := `{"ok":true,"team":{"id":"T1"},"app_id":"A1","authed_user":{"id":"U1","token_type":"user","scope":"` + strings.Join(app.client.Scopes, ",") + `","access_token":"xoxp-hidden"}}`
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
			if r.FormValue("channel") != "C1" || r.FormValue("limit") != "8" && r.FormValue("limit") != "1" {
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
	if err != nil || len(pol.Tools) != 6 || !pol.Automation || !c.slackActive(c.providers().slack[0]) {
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
	// Between two own replies only a message of someone else counts.
	team, granted, err := c.lookup(q.Account)
	if err != nil {
		t.Fatal(err)
	}
	for own, want := range map[string]string{"1234567890.123456": "1234567890.000001", "1234567890.999999": "1234567890.123456"} {
		if now, err := c.look(ctx, team, granted, q, []string{"1234567890.000001", own}); err != nil || now.Version != want {
			t.Fatal("wrong newest message", own, now, err)
		}
	}
	if _, err := verdict(t, c, "approve", ticket.ID); err != nil || writes.Load() != 1 {
		t.Fatal("approved write failed", err)
	}
	if _, err := verdict(t, c, "approve", ticket.ID); err == nil || writes.Load() != 1 {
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

func useSlack(t *testing.T, c *Service, redirect string) slackApp {
	t.Helper()
	app, err := newSlackApp("Team", "123", "test", "xapp-example", redirect)
	if err != nil {
		t.Fatal(err)
	}
	c.useProviders(&providerSet{slack: []slackApp{app}})
	return app
}

func TestSlackSocket(t *testing.T) {
	c, _ := testServer(t)
	f := &slackStore{}
	c.Store = f
	c.Providers["slack"] = true
	useSlack(t, c, "https://console.example/oauth/slack/callback")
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
	if !c.slackActive(c.providers().slack[0]) {
		t.Fatal("live update opt-in did not activate defaults")
	}
	save := func() {
		if err := settings.Save(c.policyDir(), "permissions-"+entry.ID, policy); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if !c.slackActive(c.providers().slack[0]) {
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
	for _, tc := range []struct {
		name, mode, message string
		reads               int
		want                []string
	}{
		{"thread reply", "allow", reply, 2, []string{"Thread " + parent, "Reacted to · U3 · Thursday works", "Parent · U4 · Which day?", "Reply · Agreed"}},
		{"blocked", "blocked", reply, 0, nil},
		{"approval needed", "ask", reply, 0, nil},
		{"different channel", "allow", strings.Replace(reply, "C5", "C9", 1), 1, nil},
		{"revoked during read", "allow", reply, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"reaction_added", "reaction_removed"} {
				c.slackRetry.Store(0)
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
					case "/api/conversations.replies":
						data = threadPage
						if q.Get("ts") != parent || q.Get("limit") != "4" {
							t.Fatal("wrong thread scope")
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
				if reads != tc.reads || len(f.got) != count+1 {
					t.Fatalf("reads %d, deliveries %d", reads, len(f.got)-count)
				}
				got := f.got[count]
				if !strings.Contains(got, kind+" by U2 :eyes: on message "+targetTS+" by U3") || !strings.HasSuffix(got, " C5") {
					t.Fatal("missing reaction metadata")
				}
				if strings.Contains(got, "unrelated") || strings.Count(got, "Thursday works") > 1 || tc.want == nil && strings.Contains(got, "Thread ") {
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
	count := len(f.got)
	policy.Tools[0].Mode = "blocked"
	save()
	deliver(frame)
	if c.slackActive(c.providers().slack[0]) || len(f.got) != count {
		t.Fatal("revoked permissions still active")
	}
}
