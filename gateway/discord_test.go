package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type testDiscord struct {
	account connector.Account
	sent    int
}

func (s *testDiscord) Account() connector.Account { return s.account }
func (s *testDiscord) Connected() bool            { return true }
func (s *testDiscord) Destination(id string) (connector.Resource, bool) {
	for _, r := range s.account.Resources {
		if r.ID == "discord:"+id && r.Writable {
			r.Name = "Direct message with Sam (@sam)"
			return r, true
		}
	}
	return connector.Resource{}, false
}
func (s *testDiscord) Find(string) ([]discord.Match, bool) {
	return []discord.Match{{ID: "42", Name: "Direct message with Sam (@sam)"}}, false
}
func (s *testDiscord) SendApproved(_ context.Context, w connector.Write) connector.Receipt {
	if w.Destination == "discord:42" && w.Body == "Test message" && w.Digest == w.Fingerprint(s.account.ID, s.account.User) {
		s.sent++
	}
	return connector.Receipt{Outcome: "completed"}
}

func TestDiscordProfileLifecycle(t *testing.T) {
	c, mux := testServer(t)
	const session = "fixture-session"
	const service = "discord"
	ctx := t.Context()
	dir := filepath.Join(c.Root, service)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	form := settings.Definition(service)
	if !form.Valid() || form.Authorization != "login" || form.Warning == "" {
		t.Fatal("missing connector declaration")
	}
	if form.Icon != service || form.Description == "" {
		t.Fatal("missing Discord branding")
	}
	mark := httptest.NewRecorder()
	mux.ServeHTTP(mark, httptest.NewRequest("GET", "/icons/"+form.Icon+".svg", nil))
	if mark.Code != 200 || mark.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(mark.Body.String(), "<svg") {
		t.Fatal("declared Discord icon is unavailable")
	}
	risk := form.Fields[0]
	if risk.Key != "acknowledge" || risk.Type != "toggle" || risk.DefaultOn || !risk.Required || risk.Advanced {
		t.Fatal("the warning must be followed by an unchecked, required acknowledgement")
	}
	in := &change{Service: service, Entry: settings.Values{"name": "Personal", "channels": []string{"https://discord.com/channels/@me/42", "22/23"}, "sendTo": []string{"42"}, "events": true, "publish": true, "acknowledge": true}}
	send(t, mux, session, in, 404)
	c.Providers[service] = true
	send(t, mux, "unpaired", in, 401)
	for key, bad := range map[string]any{"acknowledge": false, "channels": []string{"42", "@me/42"}, "sendTo": []string{"99"}, "token": "not-a-credential", "credentials": "irrelevant", "grantId": "test"} {
		old, ok := in.Entry[key]
		in.Entry[key] = bad
		send(t, mux, session, in, 422)
		if ok {
			in.Entry[key] = old
		} else {
			delete(in.Entry, key)
		}
	}
	send(t, mux, session, in, 204)
	send(t, mux, session, in, 409)
	file, err := settings.Read[settings.File](dir, "config")
	if err != nil || len(file.Entries) != 1 || file.Entries[0].Token != "" || file.Entries[0].GrantID != "" {
		t.Fatal("unexpected credential", err)
	}
	if _, prefilled := settings.Public(form, file.Entries[0])["acknowledge"]; prefilled {
		t.Fatal("reopening the profile reused the prior acknowledgement")
	}
	id := file.Entries[0].ID
	raw, _ := io.ReadAll(send(t, mux, session, nil, 200).Body)
	if !strings.Contains(string(raw), "@me/42") || strings.Contains(string(raw), "not-a-credential") {
		t.Fatal("settings round trip")
	}
	apps, err := c.LinkedApps()
	if err != nil || len(apps.Items) != 0 || len(apps.Setups) != 1 || len(apps.Setups[0].Profiles) != 1 || apps.Setups[0].Profiles[0].Connected {
		t.Fatal("profile is not a connection")
	}
	raw, _ = json.Marshal(apps)
	if strings.Contains(string(raw), "@me/42") || strings.Contains(string(raw), "22/23") {
		t.Fatal("channel IDs leaked to native catalog")
	}
	scope := turn.Scope{Topic: "main"}
	list := turn.ToolQuery{Action: "list_mcp_tools"}
	if text, err := c.Invoke(ctx, scope, list); err != nil || strings.Contains(text, id) {
		t.Fatal("dormant profile exported")
	}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: discord.SendTool, Arguments: `{"channelId":"42","text":"Test message"}`}
	if _, err := c.Invoke(ctx, scope, q); !errors.Is(err, errDenied) {
		t.Fatal("inactive write")
	}
	if _, _, err := c.bindDiscord(ctx, id, "stale", "100"); !errors.Is(err, settings.ErrConflict) {
		t.Fatal("stale binding")
	}
	link, client, err := c.bindDiscord(ctx, id, file.Rev, "100")
	if err != nil {
		t.Fatal(err)
	}
	fake := &testDiscord{account: client.Account()}
	link.client = fake
	if _, err := c.Invoke(ctx, turn.Scope{Topic: "main", Scheduled: true}, q); !errors.Is(err, errDenied) {
		t.Fatal("scheduled message")
	}
	out := q
	out.Arguments = `{"channelId":"23","text":"Test message"}`
	if _, err := c.Invoke(ctx, scope, out); !errors.Is(err, errDenied) {
		t.Fatal("out-of-scope request")
	}
	if _, err := c.Invoke(ctx, scope, turn.ToolQuery{Action: "call_mcp_tool", Tool: discord.ListTool, Account: id, Arguments: "{}"}); err != nil {
		t.Fatal(err)
	}
	find := turn.ToolQuery{Action: "call_mcp_tool", Tool: discord.FindTool, Account: id, Arguments: `{"query":"sam"}`}
	if text, err := c.Invoke(ctx, scope, find); err != nil || text != `{"channels":[{"channelId":"42","name":"Direct message with Sam (@sam)"}],"more":false}` {
		t.Fatal("channel lookup", text, err)
	}
	if _, err := c.Invoke(ctx, turn.Scope{Topic: "main", Scheduled: true}, find); !errors.Is(err, errDenied) {
		t.Fatal("scheduled channel lookup")
	}
	find.Arguments = `{"query":" "}`
	if _, err := c.Invoke(ctx, scope, find); !errors.Is(err, errDenied) {
		t.Fatal("listed every channel")
	}
	ask := func() string {
		result, err := c.Invoke(ctx, scope, q)
		var r struct {
			ID string `json:"reviewId"`
		}
		if err != nil || json.Unmarshal([]byte(result), &r) != nil || r.ID == "" {
			t.Fatal("missing review", err)
		}
		return r.ID
	}
	first := ask()
	if card := c.reviews[first].Card; len(card.Fields) != 3 || card.Fields[0].Value != "Direct message with Sam (@sam)" || card.Fields[1].Value != "Test message" || card.Fields[2].Value != "42" {
		t.Fatal("the review does not say where the message goes", card.Fields)
	}
	if fake.sent != 0 {
		t.Fatal("automatic send")
	}
	if state, err := verdict(t, c, "approve", first); err != nil || state != "done" || fake.sent != 1 {
		t.Fatal("wrong approval outcome", err)
	}
	if _, err := verdict(t, c, "approve", first); err == nil || fake.sent != 1 {
		t.Fatal("replayed approval")
	}
	second := ask()
	// A restart or a reconnect starts another session of the same user.
	c.detachDiscord(id)
	if link, _, err = c.bindDiscord(ctx, id, file.Rev, "100"); err != nil {
		t.Fatal(err)
	}
	link.client = fake
	if _, _, _, ok := c.reviewAccess(c.reviews[second]); !ok {
		t.Fatal("a reconnect ended an open approval")
	}
	in.Entry["id"] = id
	in.Entry["events"] = false
	in.Rev = file.Rev
	send(t, mux, session, in, 204)
	if link.ctx.Err() == nil {
		t.Fatal("session survived profile edit")
	}
	if _, err := verdict(t, c, "approve", second); err == nil || fake.sent != 1 {
		t.Fatal("stale approval")
	}
	file, _ = settings.Read[settings.File](dir, "config")
	send(t, mux, session, &change{Service: service, Rev: file.Rev, Entry: settings.Values{"id": id}, Remove: true}, 204)
	apps, err = c.LinkedApps()
	if err != nil || len(apps.Setups[0].Profiles) != 0 {
		t.Fatal("removal failed")
	}
}

// Signing out removes the account token from the disk.
func TestDiscordSignOut(t *testing.T) {
	c, _ := testServer(t)
	c.Providers["discord"] = true
	if err := os.Mkdir(c.accountDir("discord"), 0700); err != nil {
		t.Fatal(err)
	}
	const id = "discord_0123456789abcdef"
	if err := settings.Save(c.accountDir("discord"), "config", settings.File{Entries: []settings.Entry{{ID: id, Name: "Personal"}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.saveDiscordSessions(map[string]discordSession{id: {UserID: "100", Token: "fixture-token"}}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c.signOutDiscord(w, id)
	if left := c.readDiscordSessions(); w.Code != 204 || len(left) != 0 {
		t.Fatal("kept the session", w.Code, len(left))
	}
}
