package gateway

import (
	"encoding/json/v2"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/home/hometest"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

const reviewTopic = "11111111-1111-4111-8111-111111111111"

// managedHome is a home with every feature on. hook runs before each answer.
func managedHome(t *testing.T, answers map[string]string, hook func(kind string)) (*Service, http.Handler, string) {
	t.Helper()
	house := &hometest.House{T: t, Admin: true, States: map[string]string{"light.desk": `{"s":"off","lc":1790000000}`}, Allowed: []string{"light.desk"}, Answer: func(kind string, _ map[string]any) (string, string) {
		if hook != nil {
			hook(kind)
		}
		return answers[kind], ""
	}}
	c, mux, id := featureHome(t, house)
	postHome(t, mux, "/v1/settings/home", map[string]any{"action": "save", "id": id, "rev": "", "devices": map[string]string{"light.desk": "control"},
		"access": map[string]string{"areas": "manage", "repairs": "manage", "logs": "read", "updates": "manage"}}, 200)
	eventually(t, "a live session", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		client := c.homeClient(id)
		return client != nil && client.Connected()
	})
	return c, mux, id
}

func onlyReview(t *testing.T, c *Service) *review {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.reviews {
		if v.State == "pending" {
			return v
		}
	}
	t.Fatal("no approval")
	return nil
}

// Only the owner's approval shows raw text. What follows goes to the model.
func TestReceiptHidesPrivateDevices(t *testing.T) {
	c, _, id := managedHome(t, map[string]string{
		"config/entity_registry/list": `[{"entity_id":"camera.bed","platform":"demo","unique_id":"1"},{"entity_id":"light.desk","platform":"demo","unique_id":"2"}]`,
		"repairs/list_issues":         `{"issues":[{"domain":"demo","issue_id":"old","translation_key":"old","translation_placeholders":{"entity":"camera.bed","key":"token=hunter2"},"severity":"warning","ignored":false,"created":"2026-12-01T10:00:00+00:00"}]}`,
		"frontend/get_translations":   `{"resources":{"component.demo.issues.old.title":"{entity} refused {key}"}}`,
	}, nil)
	scope := turn.Scope{Topic: reviewTopic}
	out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeRepairs, Arguments: `{}`})
	var page struct {
		Repairs []struct {
			ID string `json:"repair"`
		} `json:"repairs"`
	}
	if err != nil || json.Unmarshal([]byte(out), &page) != nil || len(page.Repairs) != 1 {
		t.Fatal(out, err)
	}
	if out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeIgnoreRepair, Arguments: `{"repair":"` + page.Repairs[0].ID + `","ignored":"true"}`}); err != nil || !strings.Contains(out, "pending") {
		t.Fatal(out, err)
	}
	v := onlyReview(t, c)
	card, _ := json.Marshal(c.details(v))
	if !strings.Contains(string(card), "camera.bed refused token=hunter2") {
		t.Fatal("the owner needs the exact text", string(card))
	}
	kept, _ := json.Marshal(v.remembered())
	for name, text := range map[string]string{"line": v.line(), "receipt": v.receipt().Detail, "journal after the decision": string(kept)} {
		if strings.Contains(text, "camera.bed") || strings.Contains(text, "hunter2") || !strings.Contains(text, "refused") {
			t.Error(name, "is not redacted:", text)
		}
	}
}

// The input of a workflow step can expire while the gateway asks a provider.
func TestSourcesAreCheckedAgainAfterWaiting(t *testing.T) {
	source := func(c *Service, account string) (turn.Scope, string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		target, p, err := c.lookup(account)
		if err != nil {
			t.Fatal(err)
		}
		id, origin := integration.NewID(), integration.NewID()
		c.prune()
		c.reviews[id] = &review{ID: id, Workflow: true, State: "completed", topic: reviewTopic, origin: origin, rev: p.Rev, Expires: time.Now().Add(time.Minute), Query: turn.ToolQuery{Account: account}}
		return turn.Scope{Topic: reviewTopic, Origin: integration.NewID(), StepRevision: workflowVersion(target, p), WorkflowSources: map[string]string{id: origin}}, id
	}
	check := func(t *testing.T, c *Service, scope turn.Scope, q turn.ToolQuery) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Error("crashed", r)
			}
		}()
		if out, err := c.Invoke(t.Context(), scope, q); err == nil {
			t.Error("prepared a step without its input", out)
		}
	}
	t.Run("home", func(t *testing.T) {
		var mu sync.Mutex
		var expire func()
		c, _, id := managedHome(t, map[string]string{"config/entity_registry/list": `[]`}, func(kind string) {
			mu.Lock()
			defer mu.Unlock()
			if kind == "config/device_registry/list" && expire != nil {
				expire()
				expire = nil
			}
		})
		scope, input := source(c, id)
		mu.Lock()
		expire = func() { c.mu.Lock(); delete(c.reviews, input); c.mu.Unlock() }
		mu.Unlock()
		check(t, c, scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeCreateArea, Arguments: `{"name":"Attic"}`})
	})
	t.Run("gmail", func(t *testing.T) {
		c, _ := testServer(t)
		c.Google = &oauth2.Config{ClientID: "client"}
		if err := c.PrepareGoogle(); err != nil {
			t.Fatal(err)
		}
		box := settings.Entry{ID: "google_0123456789abcdef", Name: "Fictional", GrantID: "grant", Write: true, Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/gmail.readonly","https://www.googleapis.com/auth/gmail.compose","https://www.googleapis.com/auth/gmail.modify","https://www.googleapis.com/auth/gmail.send"]}`}
		if err := settings.Save(c.accountDir("gmail"), "config", settings.File{Entries: []settings.Entry{box}}); err != nil {
			t.Fatal(err)
		}
		c.oauth.items = map[string]*oauth2.Token{box.ID: {AccessToken: "fixture", RefreshToken: "offline"}}
		scope, input := source(c, box.ID+".gmail")
		asked := false
		prior := http.DefaultTransport
		t.Cleanup(func() { http.DefaultTransport = prior })
		http.DefaultTransport = googleTransport(func(*http.Request) (*http.Response, error) {
			asked = true
			c.mu.Lock()
			delete(c.reviews, input)
			c.mu.Unlock()
			return gmailResponse(200, `{"emailAddress":"lea@studio.example"}`), nil
		})
		check(t, c, scope, turn.ToolQuery{Action: "call_mcp_tool", Account: box.ID + ".gmail", Tool: "create_draft", Arguments: `{"to":"hotel@example.org","subject":"Room","body":"Hello"}`})
		if !asked {
			t.Fatal("never waited for the address")
		}
	})
}

// Consent for scheduled tasks covers what the owner saw then, nothing later.
func TestScheduledTasksNeedConsentForFeatures(t *testing.T) {
	c, mux, id := managedHome(t, map[string]string{"system_log/list": `[]`, "config/entity_registry/list": `[]`}, nil)
	allowed := func(tool string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		target, p, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		_, ok := permitted(target, p, turn.ToolQuery{Tool: tool}, true)
		return ok
	}
	c.mu.Lock()
	_, p, _ := c.lookup(id)
	c.mu.Unlock()
	modes := map[string]string{}
	for _, r := range p.Tools {
		modes[r.Name] = r.Mode
	}
	postHome(t, mux, "/v1/settings/gateway", gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Automation: true, Modes: modes}, 200)
	if !allowed(agenttools.HomeHistory) || allowed(agenttools.HomeLogs) || allowed(agenttools.HomeRepairs) || allowed(agenttools.HomeUpdates) {
		t.Fatal("an earlier consent covers features")
	}
	var page homePage
	save := func(edit map[string]any, status int) {
		t.Helper()
		if json.Unmarshal(postHome(t, mux, "/v1/settings/home", map[string]any{"action": "list", "id": id}, 200), &page) != nil {
			t.Fatal("invalid page")
		}
		body := map[string]any{"action": "save", "id": id, "rev": page.Rev, "devices": page.Devices}
		maps.Copy(body, edit)
		postHome(t, mux, "/v1/settings/home", body, status)
	}
	save(map[string]any{"access": map[string]string{"logs": "read"}, "unattended": []string{"repairs"}}, 422)
	save(map[string]any{"access": map[string]string{"logs": "read"}, "unattended": []string{"logs"}}, 200)
	if !allowed(agenttools.HomeLogs) {
		t.Fatal("ignored the consent")
	}
	// Another feature starts without it. An older client changes nothing.
	save(map[string]any{"access": map[string]string{"logs": "read", "repairs": "read"}}, 200)
	save(map[string]any{}, 200)
	if !allowed(agenttools.HomeLogs) || allowed(agenttools.HomeRepairs) {
		t.Fatal("the consent spread or got lost")
	}
	// Turning a feature off ends it for good.
	save(map[string]any{"access": map[string]string{}}, 200)
	save(map[string]any{"access": map[string]string{"logs": "read"}}, 200)
	if allowed(agenttools.HomeLogs) {
		t.Fatal("an old consent came back")
	}
}

// The devices file is written last. If that fails, nothing may be on.
func TestFailedSaveTurnsNothingOn(t *testing.T) {
	house := &hometest.House{T: t, Admin: true, States: map[string]string{"light.desk": `{"s":"off","lc":1790000000}`}, Allowed: []string{"light.desk"}}
	c, mux, id := featureHome(t, house)
	var page homePage
	if json.Unmarshal(postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Devices: map[string]string{"light.desk": "read"}}, 200), &page) != nil {
		t.Fatal("invalid page")
	}
	file := filepath.Join(c.policyDir(), "home-"+id)
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// The worker forgets the removed device right before the files are written.
	c.Store.(*homeStore).during = func() {
		if os.Remove(file) != nil || os.MkdirAll(filepath.Join(file, "in the way"), 0700) != nil {
			t.Error("cannot block the file")
		}
	}
	postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Rev: page.Rev, Devices: map[string]string{}, Access: map[string]string{"logs": "read"}}, 422)
	if os.RemoveAll(file) != nil || os.WriteFile(file, good, 0600) != nil {
		t.Fatal("cannot restore the file")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, p, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Tools {
		if r.Name == agenttools.HomeLogs {
			t.Fatal("logs are on although saving failed")
		}
	}
}

func TestUpdateButtonSaysWhatItStarts(t *testing.T) {
	house := &hometest.House{T: t, States: map[string]string{
		"button.flash": `{"s":"2026-12-01T10:00:00+00:00","a":{"device_class":"update"},"lc":1790000000}`,
		"button.bell":  `{"s":"2026-12-01T10:00:00+00:00","lc":1790000000}`,
	}, Allowed: []string{"button.flash", "button.bell"}, Answer: func(kind string, _ map[string]any) (string, string) {
		if kind == "get_services" {
			return `{"button":{"press":{"target":{"entity":{}},"fields":{}}}}`, ""
		}
		return "", ""
	}}
	c, mux, id := featureHome(t, house)
	postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Devices: map[string]string{"button.flash": "control", "button.bell": "control"}}, 200)
	eventually(t, "a live session", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		client := c.homeClient(id)
		return client != nil && client.Connected()
	})
	for device, warns := range map[string]bool{"button.flash": true, "button.bell": false} {
		if out, err := c.Invoke(t.Context(), turn.Scope{Topic: reviewTopic}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeControl, Arguments: `{"device":"` + device + `","action":"press"}`}); err != nil || !strings.Contains(out, "pending") {
			t.Fatal(out, err)
		}
		v := onlyReview(t, c)
		if strings.Contains(v.Card.Effect, "may start an update") != warns || v.Card.Destructive != warns {
			t.Error(device, v.Card.Effect, v.Card.Destructive)
		}
		c.mu.Lock()
		delete(c.reviews, v.ID)
		c.mu.Unlock()
	}
}

func TestAcceptedInstallationIsNotDone(t *testing.T) {
	account := target{Service: home.ID}
	outcome := func(tool, result string) string {
		v := &review{State: "completed", Settled: time.Now(), Query: turn.ToolQuery{Tool: tool}}
		v.finish(account, `{"state":"done","result":"`+result+`"}`)
		return v.outcome(time.UTC)
	}
	if got := outcome(agenttools.HomeInstallUpdate, "accepted"); strings.HasPrefix(got, "Done") || !strings.Contains(got, "old version") {
		t.Error(got)
	}
	if got := outcome(agenttools.HomeInstallUpdate, "unreported"); strings.HasPrefix(got, "Done") || strings.Contains(got, "old version") || !strings.Contains(got, "no version") {
		t.Error(got)
	}
	if got := outcome(agenttools.HomeInstallUpdate, "started"); !strings.HasPrefix(got, "Started") {
		t.Error(got)
	}
	for _, tool := range []string{agenttools.HomeControl, agenttools.HomeInstallUpdate} {
		if got := outcome(tool, "verified"); !strings.HasPrefix(got, "Done") {
			t.Error(tool, got)
		}
	}
	if got := outcome(agenttools.HomeControl, "accepted"); !strings.HasPrefix(got, "Done") {
		t.Error("other actions have no better word", got)
	}
}

// The owner can replace the token while a request with the old one still runs.
func TestLateRefusalLeavesTheNewTokenAlone(t *testing.T) {
	for tool, args := range map[string]string{agenttools.HomeLogs: `{}`, agenttools.HomeCreateArea: `{"name":"Attic"}`} {
		var c *Service
		var id string
		house := &hometest.House{T: t, Admin: true}
		house.Answer = func(kind string, msg map[string]any) (string, string) {
			if kind == "auth" && msg["access_token"] == "revoked" {
				fresh, err := home.New(home.Config{URL: "https://ha.example.org", Token: hometest.Token, Access: map[string]string{"logs": "read"}})
				if err != nil {
					t.Error(err)
				}
				c.mu.Lock()
				old := c.homeLink
				c.homeLink = &homeLink{id: id, key: old.key, client: fresh, cancel: old.cancel, done: old.done}
				c.mu.Unlock()
			}
			return "", ""
		}
		var mux http.Handler
		c, mux, id = featureHome(t, house)
		f, err := settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
		if err != nil {
			t.Fatal(err)
		}
		send(t, mux.(*http.ServeMux), "fixture-session", &change{Service: home.ID, Rev: f.Rev, Entry: settings.Values{"id": id, "name": "Home", "url": f.Entries[0].URL, "allowHTTP": true, "token": "revoked"}}, 204)
		postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Devices: map[string]string{}, Access: map[string]string{"logs": "read", "areas": "manage"}}, 200)
		eventually(t, "a client", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.homeClient(id) != nil })
		if out, err := c.Invoke(t.Context(), turn.Scope{Topic: reviewTopic}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: tool, Arguments: args}); err == nil {
			t.Error(tool, "answered with a refused token", out)
		}
		c.mu.Lock()
		if c.homeStatus[id] != "" {
			t.Error(tool, "marks the new token as refused")
		}
		c.mu.Unlock()
	}
}
