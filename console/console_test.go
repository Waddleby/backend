package console

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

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
