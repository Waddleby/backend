package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/home/hometest"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// featureHome links one fictional home and returns its route.
func featureHome(t *testing.T, house *hometest.House) (*Service, http.Handler, string) {
	t.Helper()
	server := httptest.NewServer(house)
	t.Cleanup(server.Close)
	c, mux := testServer(t)
	c.Store = &homeStore{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = c.RunHome(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	send(t, mux, "fixture-session", &change{Service: home.ID, Entry: settings.Values{"name": "Home", "url": server.URL, "allowHTTP": true, "token": hometest.Token}}, 204)
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	if err != nil || len(targets) != 1 {
		t.Fatal("missing account", err)
	}
	return c, mux, targets[0].ID
}

func postHome(t *testing.T, mux http.Handler, path string, in any, status int) []byte {
	t.Helper()
	body, _ := json.Marshal(in)
	req := httptest.NewRequest("POST", "https://console.example"+path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://console.example")
	req.Header.Set("Authorization", "Bearer fixture-session")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatal(path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

func homeAnswer(renamed *atomic.Bool) func(string, map[string]any) (string, string) {
	return func(kind string, _ map[string]any) (string, string) {
		switch kind {
		case "config/area_registry/list":
			if renamed.Load() {
				return `[{"area_id":"study","name":"Office"}]`, ""
			}
			return `[{"area_id":"study","name":"Study"}]`, ""
		case "config/area_registry/update":
			renamed.Store(true)
			return `null`, ""
		case "config/entity_registry/list":
			return `[{"entity_id":"light.desk","original_name":"Lamp","device_id":"d1","platform":"demo","unique_id":"1"},{"entity_id":"camera.bed","platform":"demo","unique_id":"2"}]`, ""
		case "system_log/list":
			return `[{"name":"demo","message":["camera.bed refused password=hunter2"],"level":"ERROR","source":["demo.py",1],"timestamp":1790000000,"first_occurred":1790000000,"exception":"","count":1}]`, ""
		}
		return "", ""
	}
}

func TestHomeFeaturesStayOffUntilTheOwnerTurnsThemOn(t *testing.T) {
	var renamed atomic.Bool
	house := &hometest.House{T: t, Admin: true, Answer: homeAnswer(&renamed), States: map[string]string{"light.desk": `{"s":"off","lc":1790000000}`}, Allowed: []string{"light.desk"}}
	c, mux, id := featureHome(t, house)
	save := func(in homeRequest, status int) (page homePage) {
		t.Helper()
		in.Action, in.ID = "save", id
		body := postHome(t, mux, "/v1/settings/home", in, status)
		if status == 200 && json.Unmarshal(body, &page) != nil {
			t.Fatal("invalid page")
		}
		return page
	}
	scope := turn.Scope{Topic: "11111111-1111-4111-8111-111111111111"}
	invoke := func(scope turn.Scope, action, tool, args string) (string, error) {
		return c.Invoke(t.Context(), scope, turn.ToolQuery{Action: action, Account: id, Tool: tool, Arguments: args})
	}
	names := func() (list []string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, p, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range p.Tools {
			list = append(list, r.Name)
		}
		return list
	}
	// Saving ends the session. The next one starts on its own.
	running := func(with string) {
		t.Helper()
		eventually(t, "a session with "+with, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.homeClient(id) != nil })
	}
	devicesOnly := []string{agenttools.HomeHistory, agenttools.HomeControl}

	// An existing account shares devices and knows nothing about features.
	page := save(homeRequest{Devices: map[string]string{"light.desk": "control"}}, 200)
	if len(page.Access) != 0 || !slices.Equal(names(), devicesOnly) {
		t.Fatal("something is on by default", page.Access, names())
	}
	for _, tool := range agenttools.HomeTools {
		if tool.Feature == "" {
			continue
		}
		for _, action := range []string{"inspect_mcp_tool", "call_mcp_tool"} {
			if _, err := invoke(scope, action, tool.Name, `{}`); !errors.Is(err, errDenied) {
				t.Error(tool.Name, action, "works while off", err)
			}
		}
	}
	for _, bad := range []map[string]string{{"logs": "manage"}, {"templates": "read"}, {"areas": "control"}} {
		save(homeRequest{Rev: page.Rev, Devices: map[string]string{}, Access: bad}, 422)
	}

	// The owner customized permissions before features existed.
	c.mu.Lock()
	_, p, _ := c.lookup(id)
	c.mu.Unlock()
	postHome(t, mux, "/v1/settings/gateway", gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Automation: true, Modes: map[string]string{agenttools.HomeHistory: "blocked", agenttools.HomeControl: "ask"}}, 200)

	page = save(homeRequest{Rev: page.Rev, Devices: map[string]string{"light.desk": "control"}, Access: map[string]string{"areas": "read", "logs": "read"}}, 200)
	if got := names(); !slices.Equal(got, append(slices.Clone(devicesOnly), agenttools.HomeLogs, agenttools.HomeAreas)) {
		t.Fatal("wrong tools", got)
	}
	running("logs")
	// After a rollback the version before this one still reads the devices.
	if old, err := settings.Read[struct {
		Rev     string            `json:"rev"`
		URL     string            `json:"url"`
		Devices map[string]string `json:"devices"`
	}](c.policyDir(), "home-"+id); err != nil || old.Devices["light.desk"] != "control" {
		t.Fatal("an older version cannot read the selection", old, err)
	}
	out, err := invoke(scope, "call_mcp_tool", agenttools.HomeLogs, `{}`)
	if err != nil || !strings.Contains(out, "refused") || strings.Contains(out, "hunter2") || strings.Contains(out, "camera.bed") {
		t.Fatal(out, err)
	}
	if _, err := invoke(scope, "call_mcp_tool", agenttools.HomeHistory, `{"device":"light.desk","from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z"}`); !errors.Is(err, errDenied) {
		t.Fatal("a feature loosened another permission", err)
	}
	const rename = `{"area":"study","name":"Office"}`
	if _, err := invoke(scope, "call_mcp_tool", agenttools.HomeRenameArea, rename); !errors.Is(err, errDenied) {
		t.Fatal("reading areas allows changes", err)
	}

	// An older client saves devices without knowing about features.
	page = save(homeRequest{Rev: page.Rev, Devices: map[string]string{"light.desk": "read"}}, 200)
	if page.Access["logs"] != "read" {
		t.Fatal("an older client turned features off", page.Access)
	}

	page = save(homeRequest{Rev: page.Rev, Devices: map[string]string{"light.desk": "read"}, Access: map[string]string{"areas": "manage"}}, 200)
	if _, err := invoke(scope, "call_mcp_tool", agenttools.HomeLogs, `{}`); !errors.Is(err, errDenied) {
		t.Fatal("logs stayed on", err)
	}
	running("managing areas")
	aside, scheduled := scope, turn.Scope{Topic: scope.Topic, Scheduled: true}
	aside.ReadOnly = true
	for _, s := range []turn.Scope{aside, scheduled} {
		if _, err := invoke(s, "call_mcp_tool", agenttools.HomeRenameArea, rename); !errors.Is(err, errDenied) {
			t.Fatal("proposed a change without the owner present", err)
		}
	}
	propose := func() *review {
		t.Helper()
		if out, err := invoke(scope, "call_mcp_tool", agenttools.HomeRenameArea, rename); err != nil || !strings.Contains(out, "pending") {
			t.Fatal(out, err)
		}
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
	// Bad arguments never reach the owner.
	if out, err := invoke(scope, "call_mcp_tool", agenttools.HomeRenameArea, `{"area":"nowhere","name":"X"}`); err != nil || !strings.Contains(out, "denied") {
		t.Fatal(out, err)
	}
	v := propose()
	if v.Card.Title != "Rename area" || v.line() != "Study" || v.etag == "" || !strings.Contains(v.Card.Effect, "Home Assistant") {
		t.Fatal(v.Card)
	}
	if renamed.Load() {
		t.Fatal("ran before approval")
	}
	// Turning the feature off ends what waits.
	page = save(homeRequest{Rev: page.Rev, Devices: map[string]string{"light.desk": "read"}, Access: map[string]string{}}, 200)
	if got := names(); len(page.Access) != 0 || !slices.Equal(got, devicesOnly) {
		t.Fatal("still on", page.Access, got)
	}
	if _, err := verdict(t, c, "approve", v.ID); err == nil || renamed.Load() {
		t.Fatal("ran after the owner turned it off")
	}
	// Features work without a single shared device.
	save(homeRequest{Rev: page.Rev, Devices: map[string]string{}, Access: map[string]string{"areas": "manage"}}, 200)
	running("no devices")
	v = propose()
	if state, err := verdict(t, c, "approve", v.ID); err != nil || state != "done" || !renamed.Load() {
		t.Fatal(state, err)
	}
	// Another address is another home and starts with everything off.
	defer func() {
		f, err := settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
		if err != nil {
			t.Fatal(err)
		}
		send(t, mux, "fixture-session", &change{Service: home.ID, Rev: f.Rev, Entry: settings.Values{"id": id, "name": "Home", "url": "http://other.example", "allowHTTP": true, "token": hometest.Token}}, 204)
		if got := names(); !slices.Equal(got, devicesOnly) {
			t.Fatal("carried features to another home", got)
		}
		// Removing the account leaves nothing behind.
		f, err = settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
		if err != nil {
			t.Fatal(err)
		}
		send(t, mux, "fixture-session", &change{Service: home.ID, Rev: f.Rev, Remove: true, Entry: settings.Values{"id": id}}, 204)
		if left, err := settings.Read[homeAccess](c.policyDir(), "home-access-"+id); err != nil || left.Rev != "" || len(left.Access) != 0 {
			t.Fatal("kept the choice of a removed account", left, err)
		}
	}()
	// Someone renamed it back and forth. The old approval no longer fits.
	renamed.Store(false)
	v = propose()
	renamed.Store(true)
	if state, err := verdict(t, c, "approve", v.ID); err != nil || state != "changed" || house.Count("config/area_registry/update") != 1 {
		t.Fatal(state, err)
	}
}

// An account without shared devices has no session that would notice.
func TestHomeFeaturesReportARefusedToken(t *testing.T) {
	house := &hometest.House{T: t, Admin: true}
	c, mux, id := featureHome(t, house)
	f, err := settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
	if err != nil {
		t.Fatal(err)
	}
	send(t, mux, "fixture-session", &change{Service: home.ID, Rev: f.Rev, Entry: settings.Values{"id": id, "name": "Home", "url": f.Entries[0].URL, "allowHTTP": true, "token": "revoked"}}, 204)
	postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Devices: map[string]string{}, Access: map[string]string{"logs": "read", "areas": "manage"}}, 200)
	eventually(t, "a client", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.homeClient(id) != nil })
	for tool, args := range map[string]string{agenttools.HomeLogs: `{}`, agenttools.HomeCreateArea: `{"name":"Attic"}`} {
		for range 2 {
			if _, err := c.Invoke(t.Context(), turn.Scope{Topic: reviewTopic}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: tool, Arguments: args}); !errors.Is(err, mcpclient.ErrSignIn) {
				t.Fatal(tool, err)
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.homeStatus[id] != "sign_in" || house.Sessions.Load() != 1 {
		t.Fatal("hides or repeats the failed login", c.homeStatus, house.Sessions.Load())
	}
}

func TestHomeFeaturesWithoutAdministratorRights(t *testing.T) {
	var renamed atomic.Bool
	house := &hometest.House{T: t, Answer: homeAnswer(&renamed), States: map[string]string{"light.desk": `{"s":"off","lc":1790000000}`}, Allowed: []string{"light.desk"}}
	c, mux, id := featureHome(t, house)
	var page homePage
	if json.Unmarshal(postHome(t, mux, "/v1/settings/home", homeRequest{Action: "list", ID: id}, 200), &page) != nil || page.Admin == nil || *page.Admin {
		t.Fatal("settings cannot explain what is missing", page)
	}
	postHome(t, mux, "/v1/settings/home", homeRequest{Action: "save", ID: id, Devices: map[string]string{"light.desk": "control"}, Access: map[string]string{"logs": "read", "areas": "manage"}}, 200)
	eventually(t, "a live session", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		client := c.homeClient(id)
		return client != nil && client.Connected()
	})
	scope := turn.Scope{Topic: "11111111-1111-4111-8111-111111111111"}
	for tool, args := range map[string]string{agenttools.HomeLogs: `{}`, agenttools.HomeRenameArea: `{"area":"study","name":"Office"}`} {
		out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: tool, Arguments: args})
		if err != nil || !strings.Contains(out, "unavailable") || !strings.Contains(out, "administrator") {
			t.Fatal(tool, "gives no clear reason", out, err)
		}
	}
	// The rest of the connector does not notice.
	out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeControl, Arguments: `{"device":"light.desk","action":"turn_on"}`})
	if err != nil || !strings.Contains(out, "pending") || house.Count("system_log/list") != 0 {
		t.Fatal(out, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reviews) != 1 || c.homeStatus[id] != "" {
		t.Fatal("a missing right broke the account", len(c.reviews), c.homeStatus)
	}
}
