package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/home/hometest"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// The worker sees only what homeStore receives.
type homeStore struct {
	fixture
	mu        sync.Mutex
	devices   []string
	snapshots int
	withdrawn []string
	// during runs while the worker forgets a device, before the smaller
	// selection is saved.
	during func()
	stale  bool
}

func (s *homeStore) Exchange(_ context.Context, call connector.Call) (connector.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if call.Event == nil {
		s.snapshots++
		s.devices = nil
		for _, r := range call.Account.Resources {
			s.devices = append(s.devices, r.ID)
		}
		s.stale = s.stale || len(s.withdrawn) > 0 && slices.Contains(s.devices, "light.desk")
	}
	return connector.Result{OK: true}, nil
}
func (s *homeStore) WithdrawReports(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withdrawn = append(s.withdrawn, id)
	if s.during != nil {
		s.during()
	}
	return nil
}
func (s *homeStore) seen() ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.devices), s.snapshots
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

func TestHomeAssistantStaysInsideTheOwnersChoice(t *testing.T) {
	const at = `"lc":1790000000`
	house := &hometest.House{T: t, States: map[string]string{
		"light.desk": `{"s":"off","a":{"friendly_name":"Desk lamp"},` + at + `}`,
		"lock.front": `{"s":"locked",` + at + `}`,
		"camera.bed": `{"s":"idle",` + at + `}`,
	}, Allowed: []string{"light.desk", "lock.front"}, History: `{"lock.front":[{"s":"locked","lu":1790000000}]}`}
	house.Call = func(ctx context.Context, c *websocket.Conn, id int, _ map[string]any) {
		data, _ := json.Marshal(id)
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"id":`+string(data)+`,"type":"result","success":true,"result":{"context":{"id":"ours"}}}`))
		_ = c.CloseNow()
	}
	server := httptest.NewServer(house)
	defer server.Close()

	c, mux := testServer(t)
	store := &homeStore{}
	c.Store = store
	send(t, mux, "fixture-session", &change{Service: home.ID, Entry: settings.Values{"name": "Home", "url": server.URL, "allowHTTP": true, "token": hometest.Token}}, 204)
	id := existingHome(t, c)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = c.RunHome(ctx) }()
	defer func() { cancel(); <-done }()
	// A second home would mix up watches and history.
	f, err := settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
	if err != nil {
		t.Fatal(err)
	}
	send(t, mux, "fixture-session", &change{Service: home.ID, Rev: f.Rev, Entry: settings.Values{"name": "Cabin", "url": "https://cabin.example", "token": "other"}}, 422)

	route := func(session string, in homeRequest, status int) homePage {
		t.Helper()
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "https://console.example/v1/settings/home", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://console.example")
		if session != "" {
			req.Header.Set("Authorization", "Bearer "+session)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatal(in.Action, w.Code)
		}
		var page homePage
		if status == 200 && json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal("invalid page")
		}
		return page
	}
	route("", homeRequest{Action: "list", ID: id}, 401)
	page := route("fixture-session", homeRequest{Action: "list", ID: id}, 200)
	if len(page.Choices) != 2 || len(page.Devices) != 0 {
		t.Fatal("wrong first page", page)
	}
	if _, n := store.seen(); n != 0 {
		t.Fatal("shared devices before the owner picked any")
	}

	chat := turn.Scope{Topic: "11111111-1111-4111-8111-111111111111"}
	call := func(tool, args string) (string, error) {
		return c.Invoke(t.Context(), chat, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: tool, Arguments: args})
	}
	const on = `{"device":"light.desk","action":"turn_on","data":"{\"brightness_pct\":40}"}`
	refused := func(what, tool, args string) {
		t.Helper()
		out, err := call(tool, args)
		if err != nil || !strings.Contains(out, `"error"`) || strings.Contains(out, "pending") {
			t.Fatal("did not refuse "+what, out, err)
		}
	}
	refused("a device nobody shared", agenttools.HomeControl, on)

	for _, bad := range []map[string]string{{"light.*": "read"}, {"*": "read"}, {"light.desk": "write"}} {
		route("fixture-session", homeRequest{Action: "save", ID: id, Rev: page.Rev, Devices: bad}, 422)
	}
	saved := route("fixture-session", homeRequest{Action: "save", ID: id, Rev: page.Rev, Devices: map[string]string{"light.desk": "control", "lock.front": "read"}}, 200)
	route("fixture-session", homeRequest{Action: "save", ID: id, Rev: page.Rev, Devices: nil}, 409)
	eventually(t, "the picked devices", func() bool {
		devices, _ := store.seen()
		return slices.Equal(devices, []string{"light.desk", "lock.front"})
	})

	// Reading history needs no question. A private device stays unknown.
	if out, err := call(agenttools.HomeHistory, `{"device":"lock.front","from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z"}`); err != nil || !strings.Contains(out, "locked") {
		t.Fatal(out, err)
	}
	refused("a private device's history", agenttools.HomeHistory, `{"device":"camera.bed","from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z"}`)
	for name, args := range map[string]string{
		"a read-only device": `{"device":"lock.front","action":"unlock"}`,
		"a private device":   `{"device":"camera.bed","action":"turn_on"}`,
		"a hidden target":    `{"device":"light.desk","action":"turn_on","data":"{\"entity_id\":\"lock.front\"}"}`,
	} {
		refused(name, agenttools.HomeControl, args)
	}

	// A side question reads the same history and can never propose an action.
	aside := chat
	aside.ReadOnly = true
	if out, err := c.Invoke(t.Context(), aside, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeHistory, Arguments: `{"device":"lock.front","from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z"}`}); err != nil || !strings.Contains(out, "locked") {
		t.Fatal("a side question lost its reads", out, err)
	}
	if _, err := c.Invoke(t.Context(), aside, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeControl, Arguments: on}); !errors.Is(err, errDenied) {
		t.Fatal("a side question proposed an action", err)
	}
	c.mu.Lock()
	open := len(c.reviews)
	c.mu.Unlock()
	if open != 0 {
		t.Fatal("a side question left an approval behind")
	}

	propose := func() *review {
		t.Helper()
		if out, err := call(agenttools.HomeControl, on); err != nil || !strings.Contains(out, "pending") {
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
	v := propose()
	if house.Count("call_service") != 0 {
		t.Fatal("ran before approval")
	}
	fields := map[string]string{}
	for _, f := range v.Card.Fields {
		fields[f.Label] = f.Value
	}
	if v.Card.Title != "Turn on" || fields["Device"] != "Study Desk lamp" || fields["State now"] != "off" || fields["Brightness pct"] != "40" {
		t.Fatal("the owner cannot see what would happen", v.Card)
	}
	if state, err := verdict(t, c, "approve", v.ID); err != nil || state != "unknown" && state != "done" || house.Count("call_service") != 1 {
		t.Fatal(state, err, house.Count("call_service"))
	}
	if _, err := verdict(t, c, "approve", v.ID); err == nil || house.Count("call_service") != 1 {
		t.Fatal("ran twice")
	}
	// A scheduled run has nobody to ask.
	if _, err := c.Invoke(t.Context(), turn.Scope{Scheduled: true, Topic: chat.Topic}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.HomeControl, Arguments: on}); err == nil {
		t.Fatal("a scheduled run proposed an action")
	}

	// Removing a device ends its open approval and what the worker knows.
	v = propose()
	store.mu.Lock()
	store.during = func() {
		c.mu.Lock()
		c.wakeHome()
		c.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	store.mu.Unlock()
	saved = route("fixture-session", homeRequest{Action: "save", ID: id, Rev: saved.Rev, Devices: map[string]string{"lock.front": "read"}}, 200)
	if state, err := verdict(t, c, "approve", v.ID); err == nil || house.Count("call_service") != 1 {
		t.Fatal("ran for a removed device", state)
	}
	eventually(t, "the smaller selection", func() bool { devices, _ := store.seen(); return slices.Equal(devices, []string{"lock.front"}) })
	store.mu.Lock()
	if !slices.Contains(store.withdrawn, id+"."+turn.HomeShared) || store.stale {
		t.Fatal("kept the removed device", store.withdrawn, store.stale)
	}
	store.during = nil
	store.mu.Unlock()

	// Another address is another house. Nothing carries over.
	f, err = settings.Read[settings.File](filepath.Join(c.Root, home.ID), "config")
	if err != nil {
		t.Fatal(err)
	}
	house.Allowed = nil
	other := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	send(t, mux, "fixture-session", &change{Service: home.ID, Rev: f.Rev, Entry: settings.Values{"id": id, "name": "Home", "url": other, "allowHTTP": true, "token": hometest.Token}}, 204)
	if page := route("fixture-session", homeRequest{Action: "list", ID: id}, 200); len(page.Choices) != 2 || len(page.Devices) != 0 {
		t.Fatal("carried a selection to another house", page)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.homeLink != nil {
		t.Fatal("follows a house without a selection")
	}
}

// Consent never grows on its own, neither by an upgrade nor by a failed save,
// an older gateway or a wish from when only a few devices were shared.
func TestWholeHomeNeedsTheOwner(t *testing.T) {
	const at = `"lc":1790000000`
	house := &hometest.House{T: t, Whole: true, Allowed: []string{"light.desk", "lock.front"}, States: map[string]string{
		"light.desk": `{"s":"off",` + at + `}`, "lock.front": `{"s":"locked",` + at + `}`,
	}, History: `{"light.desk":[{"s":"off","lu":1790000000}]}`, Answer: func(kind string, _ map[string]any) (string, string) {
		if kind == "config/entity_registry/list" {
			return `[{"entity_id":"light.desk","id":"r1"},{"entity_id":"lock.front","id":"r2","device_id":"d1"}]`, ""
		}
		return "", ""
	}}
	c, mux, id := featureHome(t, house)
	save := func(in homeRequest, status int) (page homePage) {
		t.Helper()
		in.Action, in.ID = "save", id
		if data := postHome(t, mux, "/v1/settings/home", in, status); status == 200 && json.Unmarshal(data, &page) != nil {
			t.Fatal("invalid page")
		}
		return page
	}
	selection := func() homeSelection {
		t.Helper()
		c.mu.Lock()
		defer c.mu.Unlock()
		e, err := c.homeEntry(id)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.homeSelection(e)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	shares := func(want ...string) {
		t.Helper()
		eventually(t, strings.Join(want, ","), func() bool { got, _ := c.Store.(*homeStore).seen(); slices.Sort(got); return slices.Equal(got, want) })
	}
	if s := selection(); s.All || len(s.Devices) != 0 {
		t.Fatal("an upgrade shared the home", s)
	}
	picked := save(homeRequest{Devices: map[string]string{"light.desk": "control"}}, 200)
	shares("light.desk")
	automate := func(on bool) {
		t.Helper()
		c.mu.Lock()
		_, p, err := c.lookup(id)
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		postHome(t, mux, "/v1/settings/gateway", gatewayEdit{Action: "save", ID: id, Rev: p.Rev, Automation: on, Modes: map[string]string{agenttools.HomeHistory: "allow", agenttools.HomeControl: "ask"}}, 200)
	}
	automate(true)
	invoke := func(scope turn.Scope, tool, args string) (string, error) {
		scope.Topic = reviewTopic
		return c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: tool, Arguments: args})
	}
	const past = `{"device":"light.desk","from":"2026-12-01T00:00:00Z","to":"2026-12-02T00:00:00Z"}`
	if _, err := invoke(turn.Scope{Scheduled: true}, agenttools.HomeHistory, past); err != nil {
		t.Fatal(err)
	}

	locked := []home.Limit{{Kind: home.KindDevice, ID: "d1", Access: home.AccessNone}}
	whole := save(homeRequest{Rev: picked.Rev, Mode: "all", Devices: picked.Devices, Except: locked}, 200)
	shares("light.desk")
	eventually(t, "a session", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		client := c.homeClient(id) // nil until the new choice has its own
		return client != nil && client.Connected()
	})
	if _, err := invoke(turn.Scope{Scheduled: true}, agenttools.HomeHistory, past); !errors.Is(err, errDenied) {
		t.Fatal("an earlier consent covers the whole home", err)
	}
	if _, err := invoke(turn.Scope{}, agenttools.HomeHistory, past); err != nil {
		t.Fatal(err)
	}
	if out, err := invoke(turn.Scope{}, agenttools.HomeControl, `{"device":"light.desk","action":"turn_on"}`); err != nil || !strings.Contains(out, "pending") || house.Count("call_service") != 0 {
		t.Fatal("ran without approval", out, err)
	}
	if out, _ := invoke(turn.Scope{}, agenttools.HomeControl, `{"device":"lock.front","action":"unlock"}`); !strings.Contains(out, "denied") {
		t.Fatal("offers a device that is left out", out)
	}

	// An older gateway only reads the list of devices, which is empty.
	c.mu.Lock()
	old, err := settings.Read[struct {
		Rev     string            `json:"rev"`
		URL     string            `json:"url"`
		Devices map[string]string `json:"devices"`
	}](c.policyDir(), "home-"+id)
	c.mu.Unlock()
	if err != nil || old.Rev != whole.Rev || len(old.Devices) != 0 {
		t.Fatal("an older gateway fails or shares devices", old, err)
	}
	// A save that stops halfway leaves a scope that belongs to nothing.
	c.mu.Lock()
	err = settings.Save(c.policyDir(), "home-scope-"+id, homeScope{Rev: "other", All: true})
	c.mu.Unlock()
	if s := selection(); err != nil || s.All || len(s.Devices) != 0 {
		t.Fatal("half a save shares devices", s, err)
	}
	c.mu.Lock()
	err = settings.Save(c.policyDir(), "home-scope-"+id, homeScope{Rev: whole.Rev, All: true})
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// An older app does not know the mode. It means exactly what it lists.
	save(homeRequest{Rev: whole.Rev, Devices: map[string]string{"lock.front": "read"}}, 200)
	if s := selection(); s.All || len(s.Devices) != 1 {
		t.Fatal("an older app shares more than it shows", s)
	}
	shares("lock.front")
}

func TestHomeWorkerBoundary(t *testing.T) {
	account := connector.Account{ID: home.ID, User: "https://ha.example / owner"}
	handler := StateHandler(boundaryStore{})
	for name, edit := range map[string]func(*connector.Call){
		"another account": func(c *connector.Call) { c.Account.ID = "google" },
		"a writable state": func(c *connector.Call) {
			c.Account.Resources = []connector.Resource{{ID: "light.a", State: "on", Version: "1", Writable: true}}
		},
	} {
		call := connector.Call{Account: account}
		edit(&call)
		data, _ := json.Marshal(call)
		if _, err := handler(t.Context(), "home", data); err == nil {
			t.Error("accepted", name)
		}
	}
	// A session that shares all devices starts with a resume.
	for _, resume := range []bool{false, true} {
		data, _ := json.Marshal(connector.Call{Account: account, Resume: resume})
		if _, err := handler(t.Context(), "home", data); err != nil {
			t.Fatal(resume, err)
		}
	}
}

type boundaryStore struct{ Persistence }

func (boundaryStore) Exchange(context.Context, connector.Call) (connector.Result, error) {
	return connector.Result{OK: true}, nil
}
