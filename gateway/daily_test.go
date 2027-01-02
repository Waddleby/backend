package gateway

import (
	"encoding/base64"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// The train account reads mail only as far as the mail account allows it.
func TestSBBMailboxPermissions(t *testing.T) {
	c, mux := testServer(t)
	c.useProviders(&providerSet{google: []GoogleApp{{ClientID: "client"}}})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	box := settings.Entry{ID: "google_0123456789abcdef", Name: "Fictional", GrantID: "grant", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.readonly"]}`}
	if err := settings.Save(c.accountDir("gmail"), "config", settings.File{Entries: []settings.Entry{box}}); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{box.ID: {AccessToken: "fixture", RefreshToken: "offline"}}
	mailID := box.ID + ".gmail"
	send(t, mux, "fixture-session", &change{Service: "sbb", Entry: settings.Values{"name": "Commute", "gmail": mailID}}, 204)
	profiles, err := settings.Read[settings.File](c.accountDir("sbb"), "config")
	if err != nil || len(profiles.Entries) != 1 {
		t.Fatal(err)
	}
	rail := profiles.Entries[0].ID
	set := func(id, tool, mode string) {
		t.Helper()
		_, p, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		modes := map[string]string{}
		for _, r := range p.Tools {
			modes[r.Name] = r.Mode
		}
		modes[tool] = mode
		if err = c.changePolicy(t.Context(), gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Modes: modes, Automation: true, Poll: id == rail}); err != nil {
			t.Fatal(err)
		}
	}
	set(rail, "check_journeys", "allow")
	set(rail, "list_tickets", "allow")
	calls := 0
	prior := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prior })
	http.DefaultTransport = googleTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "gmail.googleapis.com" || req.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("unexpected destination")
		}
		calls++
		var body string
		switch req.URL.Path {
		case "/gmail/v1/users/me/messages":
			if req.URL.Query().Get("maxResults") != "10" || !strings.Contains(req.URL.Query().Get("q"), "from:sbb.ch") {
				t.Fatal("broad query")
			}
			body = `{"messages":[{"id":"one"},{"id":"two"}]}`
		case "/gmail/v1/users/me/messages/one", "/gmail/v1/users/me/messages/two":
			email := "receipt@sbb.ch"
			name := "Bern"
			if strings.HasSuffix(req.URL.Path, "two") {
				email = "receipt@sbb.ch.invalid"
				name = "Luzern"
			}
			data := base64.RawURLEncoding.EncodeToString([]byte("Fictional Person\nStreckenbillett\n" + name + "\nThun\n2. Klasse\nCHF 10.00\nGültig: 11.01.2027 00:00"))
			body = `{"id":"` + path.Base(req.URL.Path) + `","labelIds":["INBOX"],"payload":{"mimeType":"text/plain","headers":[{"name":"From","value":"` + email + `"}],"body":{"data":"` + data + `"}}}`
		default:
			t.Fatal("unexpected read")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	check := func(want bool, n int) {
		t.Helper()
		_, p, _ := c.lookup(rail)
		data, e := c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: p.Rev}, turn.ToolQuery{Action: "call_mcp_tool", Account: rail, Tool: "check_journeys", Arguments: "{}"})
		if e != nil || strings.Contains(data, "Bern") != want || strings.Contains(data, "Luzern") || strings.Contains(data, "Person") || calls != n {
			t.Fatal("unexpected mailbox result", calls, e, data)
		}
	}
	check(false, 0)
	// Mail that needs a question first stays unread in a conversation too.
	if _, err := c.Invoke(t.Context(), turn.Scope{Topic: chat.NewApprovalID()}, turn.ToolQuery{Action: "call_mcp_tool", Account: rail, Tool: "list_tickets", Arguments: "{}"}); err == nil || calls != 0 {
		t.Fatal("read mail without asking", calls, err)
	}
	set(mailID, "get_message", "allow")
	check(true, 3)
	set(mailID, "get_message", "blocked")
	check(false, 3)
}
