package gateway

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

func workAccount(t *testing.T, c *Service, service, tool string, edit func(*policy)) string {
	t.Helper()
	id := service + "_0123456789abcdef"
	c.Providers[service] = true
	if err := os.MkdirAll(c.accountDir(service), 0700); err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{{ID: id, Name: "Work", GrantID: "work", Token: "secret-key"}}}); err != nil {
		t.Fatal(err)
	}
	target, _, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	p := policy{Binding: target.binding(), Rev: "one", Automation: true, Poll: true, Tools: []rule{{Mode: "allow", Tool: mcpclient.Tool{Name: tool, Read: true}}}}
	if edit != nil {
		edit(&p)
	}
	if err := settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestGitHubEvents(t *testing.T) {
	c, _ := testServer(t)
	f := &changeFixture{}
	c.Store = f
	id := workAccount(t, c, "github", turn.PollTool("github"), nil)
	status, modified, wait := 200, "Fri, 25 Dec 2026 10:00:00 GMT", "60"
	var conditions []string
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.String() != githubNotifications || r.Header.Get("Authorization") != "Bearer secret-key" {
			t.Error("unexpected request", r.Method, r.URL)
		}
		conditions = append(conditions, r.Header.Get("If-Modified-Since"))
		return &http.Response{StatusCode: status, Header: http.Header{"Last-Modified": {modified}, "X-Poll-Interval": {wait}}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	})
	now := time.Now()
	check := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if err := c.checkGitHub(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	check(0)
	check(30 * time.Second)
	if len(conditions) != 1 || len(f.changed) != 0 || c.notifications[id].status() != "live" {
		t.Fatal("the first answer is only a starting point", conditions, f.changed)
	}
	status = 304
	check(time.Minute)
	if len(conditions) != 2 || conditions[1] != modified || len(f.changed) != 0 {
		t.Fatal("unconditional repeat", conditions, f.changed)
	}
	first := modified
	status, modified, f.down = 200, "Fri, 25 Dec 2026 11:00:00 GMT", true
	check(time.Minute)
	f.down = false
	check(time.Minute)
	if conditions[3] != first || !slices.Equal(f.changed, []string{id + " mcp:work"}) {
		t.Fatal("lost a change while the worker restarted", conditions, f.changed)
	}
	// GitHub can ask for a slower pace.
	status, wait = 304, "300"
	check(time.Minute)
	before := len(conditions)
	check(2 * time.Minute)
	if len(conditions) != before {
		t.Fatal("ignored the requested interval")
	}
	status = 403 // A fine-grained token cannot read notifications.
	check(5 * time.Minute)
	check(time.Minute)
	if len(conditions) != before+1 || c.notifications[id].status() != "unavailable" || len(f.changed) != 1 {
		t.Fatal("refused token", len(conditions)-before, f.changed)
	}
	workAccount(t, c, "github", turn.PollTool("github"), func(p *policy) { p.Poll = false })
	check(time.Hour)
	if len(conditions) != before+1 {
		t.Fatal("asked without consent")
	}
}

func TestLinearWebhook(t *testing.T) {
	c, _ := testServer(t)
	c.Google = &oauth2.Config{RedirectURL: "https://pip.example.com/oauth/google/callback"}
	const hook = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	on := func(p *policy) { p.Hook = hook }
	id := workAccount(t, c, "linear", turn.PollTool("linear"), nil)
	type call struct{ op, id, url, secret string }
	var calls []call
	answer, status := "", 200
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		var in struct {
			Query     string
			Variables struct {
				ID    string
				Input struct {
					ID, URL, Secret string
					ResourceTypes   []string
				}
			}
		}
		if r.URL.String() != linearAPI || r.Header.Get("Authorization") != "secret-key" || json.UnmarshalRead(r.Body, &in, json.MatchCaseInsensitiveNames(true)) != nil {
			t.Error("unexpected request", r.URL)
		}
		op := "webhookDelete"
		if strings.Contains(in.Query, "webhookCreate") {
			op = "webhookCreate"
			if !slices.Equal(in.Variables.Input.ResourceTypes, []string{"Issue", "Comment"}) {
				t.Error("wrong events", in.Variables.Input.ResourceTypes)
			}
		}
		calls = append(calls, call{op, in.Variables.ID + in.Variables.Input.ID, in.Variables.Input.URL, in.Variables.Input.Secret})
		body := answer
		if body == "" {
			body = `{"data":{"` + op + `":{"success":true}}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	now := time.Now()
	sync := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if err := c.syncLinear(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	key := func() string {
		t.Helper()
		_, p, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		return p.SigningKey
	}
	sync(0)
	if len(calls) != 0 {
		t.Fatal("created without the owner's switch")
	}
	// A lost answer repeats the same request instead of adding a webhook.
	workAccount(t, c, "linear", turn.PollTool("linear"), on)
	status = 502
	sync(0)
	sync(time.Minute)
	status = 200
	sync(5 * time.Minute)
	if len(calls) != 2 || calls[0] != calls[1] || calls[1].url != "https://pip.example.com/v1/hooks/"+id+"/"+hook || key() == "" || key() != calls[1].secret {
		t.Fatal("creation", calls, key())
	}
	sync(time.Hour)
	if len(calls) != 2 {
		t.Fatal("created again", calls)
	}
	// Turning the switch off removes exactly that webhook.
	workAccount(t, c, "linear", turn.PollTool("linear"), nil)
	sync(time.Minute)
	sync(time.Minute)
	if len(calls) != 3 || calls[2].op != "webhookDelete" || calls[2].id != calls[1].id {
		t.Fatal("removal", calls)
	}
	// Without admin rights the owner can still paste a secret from Linear.
	answer = `{"errors":[{"message":"Invalid scope: admin required"}],"data":null}`
	workAccount(t, c, "linear", turn.PollTool("linear"), on)
	sync(time.Minute)
	sync(time.Hour)
	if len(calls) != 4 || key() != "" {
		t.Fatal("refusal", calls, key())
	}
	workAccount(t, c, "linear", turn.PollTool("linear"), func(p *policy) { p.Hook, p.SigningKey = hook, "pasted-by-the-owner" })
	sync(25 * time.Hour)
	if len(calls) != 4 || key() != "pasted-by-the-owner" {
		t.Fatal("replaced the owner's secret", calls, key())
	}
}
