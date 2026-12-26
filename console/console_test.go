package console

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	web "github.com/Waddleby/app-web"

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
	c.access.sessions = map[string]time.Time{"fixture-session": time.Now().Add(time.Hour)}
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
func TestSettingsSkills(t *testing.T) {
	c, mux := testServer(t)
	send(t, mux, "wrong", nil, 401)
	send(t, mux, "fixture-session", &change{Identity: &chat.WorkChange{Action: "confirm_write"}}, 404)
	store := &skillFixture{}
	c.Store = store
	c.SkillsDir = t.TempDir()
	dir := filepath.Join(c.SkillsDir, "briefs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/v1/settings/skills", nil)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != 401 {
		t.Fatal("skills available without owner login")
	}
	req.Header.Set("Authorization", "Bearer fixture-session")
	for _, body := range []string{"---\nname: briefs\ndescription: Local routine\nroles: [pip, robin]\n---\nReview commitments.", "invalid"} {
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		res = httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		var data skillLibrary
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &data) != nil || data.LocalUnavailable != (body == "invalid") {
			t.Fatal("bad library response", res.Code)
		}
		found := 0
		for _, g := range data.Guides {
			if g.Name == "briefs" {
				found++
				if g.Local != (body != "invalid") || g.Local && g.Body != "Review commitments." {
					t.Fatal("wrong effective procedure")
				}
			}
		}
		if found != 1 {
			t.Fatal("missing or duplicated override")
		}
	}
	cmd := &chat.WorkChange{Action: "personal_skill", Status: "enable", Target: "skill", Rev: 3}
	send(t, mux, "fixture-session", &change{Command: cmd}, 422)
	cmd.Answer = "List commitments."
	send(t, mux, "fixture-session", &change{Command: cmd}, 204)
	if store.saved.Rev != 3 || store.saved.Answer != cmd.Answer || store.saved.Status != "enable" {
		t.Fatal("lost reviewed text or revision")
	}
	cmd.Status = "approve"
	cmd.Answer = ""
	send(t, mux, "fixture-session", &change{Command: cmd}, 422)
}

// The settings page sends these commands here instead of to the chat API.
func TestSettingsCommands(t *testing.T) {
	store := &skillFixture{}
	c := &Console{Store: store, Root: t.TempDir()}
	c.access.sessions = map[string]time.Time{"fixture-session": time.Now().Add(time.Hour)}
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

// The web client is a separate module. An update must bring every file its
// page asks for and must not expect a newer API than this server provides.
func TestWebClient(t *testing.T) {
	_, mux := testServer(t)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	page := get("/")
	if page.Code != 200 || page.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(page.Header().Get("Content-Security-Policy"), "default-src 'self';") {
		t.Fatal("unprotected page", page.Code, page.Header())
	}
	links := regexp.MustCompile(`(?:src|href)="(/[^"]*)"`).FindAllStringSubmatch(page.Body.String(), -1)
	scripts := 0
	for _, link := range links {
		file := get(link[1])
		if file.Code != 200 || file.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s returned %d", link[1], file.Code)
		}
		if strings.HasPrefix(link[1], "/assets/") {
			scripts++
			if !strings.Contains(file.Header().Get("Cache-Control"), "immutable") {
				t.Errorf("%s is not cached", link[1])
			}
		}
	}
	if scripts < 2 {
		t.Fatal("page has no script or style", links)
	}
	if policy := get("/artifact.html").Header().Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none';") {
		t.Fatal("artifact frame allows content", policy)
	}
	// Apple's script may only load inside the map frame.
	if policy := get("/map.html").Header().Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none';") || !strings.Contains(policy, "https://cdn.apple-mapkit.com") || strings.Contains(page.Header().Get("Content-Security-Policy"), "apple") {
		t.Fatal("wrong map frame policy", policy)
	}
	if body := get("/avatar/12ab34").Body.String(); !strings.Contains(body, "#12ab34") {
		t.Fatal("bird cannot be recolored")
	}
	for _, path := range []string{"/assets/", "/icons/", "/contract.json", "/web.go"} {
		if code := get(path).Code; code != 404 {
			t.Errorf("%s returned %d", path, code)
		}
	}

	var built struct{ Version string }
	var served struct{ Info struct{ Version string } }
	raw, err := fs.ReadFile(web.Files(), "contract.json")
	if err != nil || json.Unmarshal(raw, &built, json.MatchCaseInsensitiveNames(true)) != nil {
		t.Fatal("bundle does not name its contract", err)
	}
	if raw, err = os.ReadFile("../contracts/client/v1/openapi.json"); err != nil || json.Unmarshal(raw, &served, json.MatchCaseInsensitiveNames(true)) != nil {
		t.Fatal(err)
	}
	parse := func(version string) (v [2]int) {
		if _, err := fmt.Sscanf(version, "%d.%d.", &v[0], &v[1]); err != nil {
			t.Fatal(version, err)
		}
		return v
	}
	want, have := parse(built.Version), parse(served.Info.Version)
	if want[0] != have[0] || want[1] > have[1] {
		t.Fatalf("web client needs API %s, server provides %s", built.Version, served.Info.Version)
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

func (fixture) Hatched(context.Context) (bool, error)      { return true, nil }
func (fixture) SetupStage(context.Context) (string, error) { return "memory", nil }
func TestSetupStage(t *testing.T) {
	_, mux := testServer(t)
	for _, token := range []string{"", "fixture-session"} {
		r := httptest.NewRequest("GET", "https://console.example/v1/settings/setup", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if token == "" && w.Code != 401 || token != "" && (w.Code != 200 || w.Body.String() != `{"stage":"memory"}` || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatal("unexpected setup status", w.Code)
		}
	}
}
