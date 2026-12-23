package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type webhookFixture struct {
	fixture
	during func(bool)
	count  int
	id     string
}

func (f *webhookFixture) Webhook(_ context.Context, a connector.Account, delivery, kind, entity string, _ connector.Origin, _ time.Time) error {
	if f.during != nil {
		f.during(true)
	}
	f.count++
	f.id = a.ID
	return nil
}

func (f *webhookFixture) WithdrawReports(context.Context, string) error {
	if f.during != nil {
		f.during(false)
	}
	return nil
}

func TestWebhookConsent(t *testing.T) {
	for _, service := range []string{"github", "linear", "notion"} {
		t.Run(service, func(t *testing.T) {
			c, mux := testServer(t)
			f := &webhookFixture{}
			c.Store = f
			c.Providers[service] = true
			dir := c.accountDir(service)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			id := service + "_0123456789abcdef"
			e := settings.Entry{ID: id, Name: "Test", Token: "test", GrantID: "grant"}
			if err := settings.Save(dir, "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
				t.Fatal(err)
			}
			target, _, err := c.lookup(id)
			if err != nil {
				t.Fatal(err)
			}
			tool := turn.PollTool(service)
			if service == "notion" {
				tool = "notion-fetch"
			}
			p := policy{Binding: target.binding(), Rev: "A", Tools: []rule{{Mode: "allow", Name: tool, Read: true}}}
			if err := settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
				t.Fatal(err)
			}
			key := "secret_synthetic_fixture_only"
			enable := true
			edit := gatewayEdit{ID: id, Rev: "A", Action: "save", Automation: true, Poll: service != "notion", Modes: map[string]string{tool: "allow"}, Webhook: &enable, Secret: key}
			if service == "notion" {
				edit.Secret = ""
			}
			if err := c.changePolicy(t.Context(), edit); err != nil {
				t.Fatal(err)
			}
			_, p, _ = c.lookup(id)
			edit.Rev = p.Rev
			path := "/v1/hooks/" + id + "/" + p.Hook
			header, prefix := "X-Hub-Signature-256", "sha256="
			body := `{"repository":{"id":123}}`
			switch service {
			case "linear":
				header, prefix = "Linear-Signature", ""
				body = fmt.Sprintf(`{"type":"Issue","webhookTimestamp":%d}`, time.Now().UnixMilli())
			case "notion":
				header = "X-Notion-Signature"
				body = fmt.Sprintf(`{"id":"00000000-0000-4000-8000-000000000012","type":"page.content_updated","entity":{"id":"00000000-0000-4000-8000-000000000009","type":"page"},"timestamp":%q}`, time.Now().UTC().Format(time.RFC3339))
			}
			post := func(payload, secret string, want int) {
				t.Helper()
				req := httptest.NewRequest("POST", path, strings.NewReader(payload))
				if secret != "" {
					mac := hmac.New(sha256.New, []byte(secret))
					mac.Write([]byte(payload))
					req.Header.Set(header, prefix+fmt.Sprintf("%x", mac.Sum(nil)))
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("got %d want %d", w.Code, want)
				}
			}
			if service == "notion" {
				post(`{"verification_token":"`+key+`"}`, "", 200)
				post(body, key, 403)
				edit.Secret = key
				if err := c.changePolicy(t.Context(), edit); err != nil {
					t.Fatal(err)
				}
				_, p, _ = c.lookup(id)
				edit.Rev = p.Rev
			}
			post(body, "", 403)
			post(body, "bad", 403)
			if service == "linear" {
				post(`{"type":"Issue","webhookTimestamp":1}`, key, 403)
			}
			// A worker can request an approval snapshot while ingestion or
			// withdrawal is still in flight. The old grant must be unavailable
			// throughout withdrawal, before the updated policy reaches disk.
			f.during = func(visible bool) {
				done := make(chan bool, 1)
				go func() {
					c.ApprovalSummaries()
					done <- c.current(target, edit.Rev)
				}()
				select {
				case got := <-done:
					if got != visible {
						t.Errorf("grant available=%v during worker call, want %v", got, visible)
					}
				case <-time.After(2 * time.Second):
					t.Error("worker call blocked approval snapshot")
				}
			}
			post(body, key, 200)
			edit.Webhook = nil
			edit.Secret = ""
			edit.Modes[tool] = "blocked"
			edit.Poll = false
			if err := c.changePolicy(t.Context(), edit); err != nil {
				t.Fatal(err)
			}
			post(body, key, 404)
			if f.count != 1 || f.id != id {
				t.Fatal("wrong account or delivery count")
			}
		})
	}
}
