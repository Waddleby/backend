package console

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

func (fixture) Linked(context.Context) (*chat.Linked, error)           { return &chat.Linked{}, nil }
func (fixture) WorkPattern(context.Context) (*chat.WorkPattern, error) { return nil, nil }

type fixture struct{ Store }

func (fixture) History(context.Context, chat.Window) (chat.Page, error) {
	return chat.Page{Workspace: &chat.Workspace{}, Memory: &chat.MemorySnapshot{Notes: []chat.Note{{Category: "about", Body: "private biography"}, {Category: "communication", ProfilePage: "assistant", Body: "brief"}}}}, nil
}
func testServer(t *testing.T) (*Console, *http.ServeMux) {
	t.Helper()
	c := &Console{Store: fixture{}, Root: t.TempDir()}
	if err := os.Mkdir(c.authDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadDevices(); err != nil {
		t.Fatal(err)
	}
	c.access.sessions = map[string]*session{"fixture-session": {used: time.Now(), ended: make(chan struct{})}}
	mux := http.NewServeMux()
	c.Mount(mux)
	return c, mux
}
func send(t *testing.T, mux http.Handler, token string, in *change, code int) {
	t.Helper()
	method := "GET"
	var body []byte
	if in != nil {
		if in.FormRev == "" {
			in.FormRev = settings.Definition(in.Service).Revision()
		}
		method = "POST"
		body, _ = json.Marshal(in)
	}
	r := httptest.NewRequest(method, "https://console.example/v1/settings", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s got %d, want %d", method, w.Code, code)
	}
}

type skillFixture struct {
	fixture
	saved chat.WorkChange
}

func (s *skillFixture) ChangeWork(_ context.Context, raw []byte) (chat.Page, error) {
	return chat.Page{}, json.Unmarshal(raw, &s.saved)
}

// The settings page sends these commands here instead of to the chat API.
func TestSettingsCommands(t *testing.T) {
	store := &skillFixture{}
	c := &Console{Store: store, Root: t.TempDir()}
	c.access.sessions = map[string]*session{"fixture-session": {used: time.Now(), ended: make(chan struct{})}}
	mux := http.NewServeMux()
	c.Mount(mux)
	const calendar = "google_0123456789abcdef.calendar"
	for _, tc := range []struct {
		command chat.WorkChange
		code    int
	}{
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "hours", Days: []string{"mon"}, Start: "09:00", End: "17:00"}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "anytime", Area: "garden"}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "account", Account: calendar, Area: "work"}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "auto_account", Account: calendar}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "today", Area: "vacation"}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "today", Area: "holiday"}}, 422},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "quiet", Start: "23:00", End: "07:00"}}, 204},
		{chat.WorkChange{Action: "set_attention", Rev: 1, Attention: &agenttools.AttentionEdit{Mode: "classify", Area: "work", Alert: "reply"}}, 422},
		{chat.WorkChange{Action: "set_attention", Rev: 1}, 422},
		{chat.WorkChange{Action: "login_codes", Rev: 1, Status: "notify"}, 204},
		{chat.WorkChange{Action: "login_codes", Rev: 1, Status: "forward"}, 422},
		{chat.WorkChange{Action: "edit_delivery", Target: "rule", Rev: 2, Status: "sunday"}, 204},
		{chat.WorkChange{Action: "edit_delivery", Target: "rule", Status: "sunday"}, 422},
		{chat.WorkChange{Action: "approve", Target: "request", Rev: 1}, 422},
	} {
		send(t, mux, "fixture-session", &change{Command: &tc.command}, tc.code)
	}
}

func TestPlanBrowserBinding(t *testing.T) {
	c, mux := testServer(t)
	callbacks := 0
	c.Plan = func(_ context.Context, operation string) string {
		switch operation {
		case "start http://127.0.0.1:8080/auth/callback":
			return "https://auth.openai.com/example?state=synthetic"
		case "finish state=synthetic&code=fixture":
			callbacks++
			return "connected"
		}
		return "unavailable"
	}
	issue := func(method, host, path string, authenticated bool, cookie *http.Cookie, want int) *http.Response {
		req := httptest.NewRequest(method, "http://"+host+path, nil)
		if authenticated {
			req.Header.Set("Authorization", "Bearer fixture-session")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)
		if recorder.Code != want {
			t.Fatalf("expected %d, got %d", want, recorder.Code)
		}
		return recorder.Result()
	}
	const host = "127.0.0.1:8080"
	const start = "/v1/settings/plan"
	const callback = "/auth/callback?state=synthetic&code=fixture"
	issue("GET", host, start, false, nil, 401)
	issue("POST", host, start, false, nil, 401)
	issue("POST", "other.example", start, true, nil, 421)
	token := issue("POST", host, start, true, nil, 200).Cookies()[0]
	if !token.HttpOnly || token.Path != planCallback || token.SameSite != http.SameSiteLaxMode {
		t.Fatal("unsafe browser binding")
	}
	issue("GET", host, callback, false, nil, 400)
	issue("GET", "127.0.0.1:8765", callback, false, token, 400)
	issue("GET", host, callback, false, token, 200)
	issue("GET", host, callback, false, token, 400)
	if callbacks != 1 {
		t.Fatal("callback was not one use")
	}
}

func (fixture) AskAgain(context.Context) error             { return nil }
func (fixture) Hatched(context.Context) (bool, error)      { return true, nil }
func (fixture) SetupStage(context.Context) (string, error) { return "memory", nil }
