package gateway

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type leadFixture struct {
	eventFixture
	leads []turn.RequestLead
}

func (f *leadFixture) NoteRequest(_ context.Context, account string, lead turn.RequestLead) error {
	f.leads = append(f.leads, lead)
	if account != "mcp:grant" {
		return errDenied
	}
	return nil
}

func jsonAnswer(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

// From the owner's live message to the later look at the same place. Only IDs
// are kept in between.
func TestSlackRequests(t *testing.T) {
	c, _ := testServer(t)
	f := &leadFixture{}
	c.Store = f
	c.Providers["slack"] = true
	if err := c.ConfigureSlack("123", "test", "xapp-example", "https://console.example/oauth/slack/callback"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.accountDir("slack"), 0700); err != nil {
		t.Fatal(err)
	}
	entry := settings.Entry{ID: "slack_0123456789abcdef", Name: "Crew", Events: true, Token: "xoxp-test", GrantID: "grant", Credentials: map[string]string{"team": "T1", "user": "U1OWNER", "app": "A1", "client": "123"}}
	if err := settings.Save(c.accountDir("slack"), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
		t.Fatal(err)
	}
	account, _, err := c.lookup(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	save := func(thread string) {
		t.Helper()
		p := policy{Binding: account.binding(), Rev: "1", Automation: true}
		for name, mode := range map[string]string{"slack_read_channel": "allow", "slack_read_thread": thread} {
			p.Tools = append(p.Tools, rule{Name: name, Read: true, Mode: mode})
		}
		if err := settings.Save(c.policyDir(), "permissions-"+entry.ID, p); err != nil {
			t.Fatal(err)
		}
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	pages := map[string]string{}
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Host != "slack.com" {
			t.Error("wrote to Slack", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/users.info":
			return jsonAnswer(`{"ok":true,"user":{"id":"` + q.Get("user") + `","real_name":"Mara Keller"}}`), nil
		case "/api/conversations.info":
			if q.Get("channel") == "C5" {
				return jsonAnswer(`{"ok":true,"channel":{"id":"C5","name":"kiln"}}`), nil
			}
			return jsonAnswer(`{"ok":true,"channel":{"id":"D1","user":"U2MARA"}}`), nil
		case "/api/auth.test":
			return jsonAnswer(`{"ok":true,"url":"https://crew.slack.com/","team_id":"T1"}`), nil
		case "/api/conversations.history", "/api/conversations.replies":
			return jsonAnswer(`{"ok":true,"messages":[` + pages[q.Get("channel")+strings.TrimPrefix(r.URL.Path, "/api/conversations.")] + `]}`), nil
		}
		return jsonAnswer(`{"ok":false}`), nil
	})
	say := func(channel, kind, user, text, extra string) {
		t.Helper()
		var ev slackEnvelope
		raw := fmt.Sprintf(`{"envelope_id":"env","type":"events_api","payload":{"type":"event_callback","event_id":"EvTEST","team_id":"T1","api_app_id":"A1","event_time":%d,"authorizations":[{"team_id":"T1","user_id":"U1OWNER"}],"event":{"type":"message","channel":%q,"channel_type":%q,"user":%q,"ts":"1234567890.000001","text":%q%s}}}`, time.Now().Unix(), channel, kind, user, text, extra)
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		if err := c.slackDelivery(t.Context(), ev, time.Now(), false); err != nil {
			t.Fatal(err)
		}
	}
	const ask = "Could you unlock the store tomorrow?"
	save("ask")
	say("D1", "im", "U1OWNER", ask, "")
	if len(f.leads) != 0 {
		t.Fatal("noted without permission to read threads")
	}
	save("allow")
	say("D1", "im", "U1OWNER", "Thanks, see you there.", "")
	say("C5", "channel", "U1OWNER", "Does anybody know the code?", "") // Nobody in particular.
	say("D1", "im", "U1OWNER", ask, `,"bot_id":"B1"`)
	if len(f.leads) != 0 {
		t.Fatal("noted something that needs no answer", f.leads)
	}
	say("D1", "im", "U1OWNER", ask, "")
	say("C5", "channel", "U1OWNER", "<@U2MARA> "+ask, "")
	say("C5", "channel", "U1OWNER", ask, `,"thread_ts":"1234567800.000001"`)
	if raw, _ := json.Marshal(f.leads); len(f.leads) != 3 || f.leads[2].Thread != "1234567800.000001" || strings.Contains(string(raw), "unlock") {
		t.Fatal("wrong leads", string(raw))
	}
	scan := func(lead turn.RequestLead) []turn.OpenRequest {
		t.Helper()
		args, _ := json.Marshal([]turn.RequestLead{lead})
		raw, err := c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: "1"}, turn.ToolQuery{Action: turn.SentPoll, Account: entry.ID, Tool: "slack_read_channel", Arguments: string(args)})
		if err != nil {
			t.Fatal(err)
		}
		var rows []turn.OpenRequest
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	mine := `{"ts":"1234567890.000001","user":"U1OWNER","text":"<@U2MARA> Could you unlock the store tomorrow? See <https://example.org/a?b=1|the plan>"%s}`
	message := func(extra string) string { return strings.Replace(mine, "%s", extra, 1) }
	direct, channel := turn.RequestLead{Channel: "D1", Message: "1234567890.000001"}, turn.RequestLead{Channel: "C5", Message: "1234567890.000001"}
	pages["D1history"], pages["C5replies"] = message(""), message("")
	if got := scan(direct); len(got) != 1 || got[0].To != "Mara Keller" || got[0].Subject != "Direct message" || got[0].Words != "Could you unlock the store tomorrow? See" && !strings.HasPrefix(got[0].Words, "Could you unlock the store tomorrow?") || strings.Contains(got[0].Words, "example.org") || !strings.HasPrefix(got[0].Link, "https://crew.slack.com/archives/D1/") {
		t.Fatal("open direct message", got)
	}
	if got := scan(channel); len(got) != 1 || got[0].To != "Mara Keller" || !strings.Contains(got[0].Subject, "kiln") && got[0].Subject != "Slack" {
		t.Fatal("open mention", got)
	}
	for name, page := range map[string]string{
		"answer":           message("") + `,{"ts":"1234567899.000001","user":"U2MARA","text":"Done"}`,
		"reaction":         message(`,"reactions":[{"users":["U2MARA"]}]`),
		"deleted question": `{"ts":"1234567899.000001","user":"U1OWNER","text":"Hello"}`,
	} {
		pages["D1history"] = page
		if got := scan(direct); len(got) != 0 {
			t.Error(name, got)
		}
	}
	pages["D1history"] = message(`,"reactions":[{"users":["U1OWNER"]}]`) + `,{"ts":"1234567899.000001","user":"U1OWNER","text":"Never mind, found the key"}`
	if got := scan(direct); len(got) != 1 || !strings.Contains(got[0].Words, "Never mind") {
		t.Fatal("the owner's afterthought is missing", got)
	}
	for _, scope := range []turn.Scope{{}, {Scheduled: true, Topic: "11111111-1111-4111-8111-111111111111", PollRevision: "1"}} {
		if _, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: turn.SentPoll, Account: entry.ID, Tool: "slack_read_channel", Arguments: "[]"}); err == nil {
			t.Fatal("a conversation reached the scan")
		}
	}
}

func TestGitHubRequests(t *testing.T) {
	now := time.Now()
	week := now.Add(-7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	item := func(n int, author string, comments int) string {
		return fmt.Sprintf(`{"number":%d,"title":"Fix the map","html_url":"https://github.com/crew/site/pull/%[1]d","repository_url":"https://api.github.com/repos/crew/site","user":{"login":%q,"type":"User"},"comments":%d,"updated_at":%q}`, n, author, comments, week)
	}
	comment := func(user, body string, reactions int) string {
		return fmt.Sprintf(`{"user":{"login":%q},"body":%q,"html_url":"https://github.com/crew/site/issues/9#issuecomment-1","created_at":%q,"reactions":{"total_count":%d}}`, user, body, week, reactions)
	}
	answers := map[string]string{
		"/user": `{"login":"owner"}`,
		"/repos/crew/site/pulls/1/requested_reviewers": `{"users":[{"login":"noa","type":"User"},{"login":"review-bot","type":"Bot"}],"teams":[]}`,
		"/repos/crew/site/pulls/2/requested_reviewers": `{"users":[],"teams":[]}`,
		"/repos/crew/site/issues/3/comments":           "[" + comment("noa", "Looks odd", 0) + "," + comment("owner", "@noa could you share the log?", 0) + "]",
		"/repos/crew/site/issues/4/comments":           "[" + comment("owner", "Could you share the log?", 0) + "," + comment("noa", "Attached", 0) + "]",
		"/repos/crew/site/issues/5/comments":           "[" + comment("owner", "Can you check?", 1) + "]",
		"/repos/crew/site/issues/6/comments":           "[" + comment("owner", "Thanks, let me know if you have any questions.", 0) + "]",
		"/repos/crew/site/issues/7/comments":           "[" + comment("owner", "Should we drop this?", 0) + "]",
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("unexpected request", r.Method, r.URL.Host)
		}
		if r.URL.Path == "/search/issues" {
			if q := r.URL.Query().Get("q"); strings.Contains(q, "author:owner") {
				if !strings.Contains(q, "review:required") || !strings.Contains(q, "draft:false") {
					t.Error("wrong search", q)
				}
				return jsonAnswer(`{"items":[` + item(1, "owner", 0) + "," + item(2, "owner", 0) + `]}`), nil
			}
			return jsonAnswer(`{"items":[` + strings.Join([]string{item(1, "owner", 2), item(3, "sam", 2), item(4, "sam", 2), item(5, "sam", 1), item(6, "sam", 1), item(7, "owner", 1)}, ",") + `]}`), nil
		}
		body, ok := answers[r.URL.Path]
		if !ok {
			t.Error("unexpected read", r.URL.Path)
		}
		return jsonAnswer(body), nil
	})
	rows, err := githubRequests(t.Context(), "secret", now)
	if err != nil || len(rows) != 2 {
		t.Fatal("wrong selection", rows, err)
	}
	if r := rows[0]; !r.Review || r.To != "@noa" || r.Thread != "crew/site#1" || r.Words != "" {
		t.Error("review", r)
	}
	if r := rows[1]; r.Review || r.To != "@noa" || r.Thread != "crew/site#3" || !strings.Contains(r.Words, "share the log") {
		t.Error("question", r)
	}
}

func TestLinearRequests(t *testing.T) {
	now := time.Now()
	at := func(days int) string {
		return now.Add(-time.Duration(days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	node := func(id, ref, body, state, others, extra string) string {
		return fmt.Sprintf(`{"id":%q,"body":%q,"url":"https://linear.app/crew/issue/%s#c","createdAt":%q,"resolvedAt":null,"reactions":[%s],"issue":{"identifier":%q,"title":"Map","state":{"type":%q},"assignee":{"id":"mara","displayName":"Mara"},"creator":{"id":"me","displayName":"Me"},"comments":{"nodes":[{"createdAt":%q,"user":{"id":"me"}}%s]}}}`, id, body, ref, at(5), extra, ref, state, at(5), others)
	}
	const ask = "Could you add the missing stops?"
	nodes := []string{
		node("1", "CRW-1", ask, "started", "", ""),
		node("1b", "CRW-1", "Can you also check this older one?", "started", "", ""),
		node("2", "CRW-2", ask, "started", `,{"createdAt":"`+at(4)+`","user":{"id":"mara"}}`, ""),
		node("3", "CRW-3", ask, "completed", "", ""),
		node("4", "CRW-4", ask, "started", "", `{"user":{"id":"mara"}}`),
		node("5", "CRW-5", "Moved to next week.", "started", "", ""),
		node("6", "CRW-6", ask, "started", `,{"createdAt":"`+at(6)+`","user":{"id":"mara"}},{"createdAt":"`+at(3)+`","user":null}`, ""),
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		if r.URL.String() != linearAPI || r.Header.Get("Authorization") != "secret" || strings.Contains(string(data), "mutation") {
			t.Error("unexpected request", r.URL)
		}
		return jsonAnswer(`{"data":{"viewer":{"id":"me"},"comments":{"nodes":[` + strings.Join(nodes, ",") + `]}}}`), nil
	})
	rows, err := linearRequests(t.Context(), "secret", now)
	if err != nil || len(rows) != 2 || rows[0].Thread != "CRW-1" || rows[0].Message != "1" || rows[0].To != "Mara" || rows[1].Thread != "CRW-6" {
		t.Fatal("wrong selection", rows, err)
	}
}
