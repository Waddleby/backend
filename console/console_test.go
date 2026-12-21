package console

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
)

func (fixture) AccountSuggestions(context.Context) (map[string]chat.AccountHints, error) {
	return nil, nil
}
func (fixture) WorkPattern(context.Context) (*chat.WorkPattern, error) { return nil, nil }

func (fixture) WithdrawReports(context.Context, string) error                    { return nil }
func (fixture) PollStatuses(context.Context) (map[string]chat.PollStatus, error) { return nil, nil }

type fixture struct{ Store }

func (fixture) History(context.Context, chat.Window) (chat.Page, error) {
	return chat.Page{Workspace: &chat.Workspace{}, Memory: &chat.MemorySnapshot{Notes: []chat.Note{{Category: "about", Body: "private biography"}, {Category: "communication", ProfilePage: "assistant", Body: "brief"}}}}, nil
}
func testServer(t *testing.T) (*Console, *http.ServeMux) {
	t.Helper()
	c := &Console{Providers: map[string]bool{"homeassistant": true}, Store: fixture{}, Root: t.TempDir()}
	for _, name := range []string{"access", "google", "mcp", "homeassistant", "voice"} {
		dir := filepath.Join(c.Root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if name == "google" || name == "homeassistant" {
			if err := settings.Save(dir, "live", settings.Live{Form: settings.Definition(name)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := c.LoadDevices(); err != nil {
		t.Fatal(err)
	}
	c.access.sessions = map[string]time.Time{"fixture-session": time.Now().Add(time.Hour)}
	mux := http.NewServeMux()
	c.Mount(mux)
	return c, mux
}
func send(t *testing.T, mux http.Handler, token string, in *change, code int) *http.Response {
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
	return w.Result()
}
func TestSetupScope(t *testing.T) {
	c, mux := testServer(t)
	send(t, mux, "wrong", nil, 401)
	send(t, mux, "fixture-session", &change{Service: "google"}, 404)
	send(t, mux, "fixture-session", &change{Service: "../unmounted"}, 404)
	send(t, mux, "fixture-session", &change{Identity: &chat.WorkChange{Action: "confirm_write"}}, 404)
	in := &change{Service: "homeassistant", Entry: settings.Values{"name": "House", "url": "https://home.example", "token": "example-secret"}}
	send(t, mux, "fixture-session", in, 204)
	send(t, mux, "fixture-session", in, 409)
	res := send(t, mux, "fixture-session", nil, 200)
	data, _ := io.ReadAll(res.Body)
	var p panel
	if json.Unmarshal(data, &p) != nil || strings.Contains(string(data), "example-secret") || strings.Contains(string(data), "private biography") || len(p.Groups) != 2 || len(p.Notes) != 1 {
		t.Fatal("unexpected settings exposure")
	}
	g := p.Groups[in.Service]
	if len(g.Form.Fields) == 0 {
		t.Fatal("missing fields")
	}
	for _, field := range g.Form.Fields {
		if field.Key == "projects" || field.Key == "area" {
			t.Fatal("unexpected routing question")
		}
	}
	route := g.Entries[0]["id"].(string)
	prior, _, err := c.lookup(route)
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(c.policyDir(), "permissions-"+route, policy{Binding: prior.binding(), Rev: "before", Automation: true}); err != nil {
		t.Fatal(err)
	}
	in.Rev = g.Rev
	in.Entry = g.Entries[0]
	in.Entry["url"] = "https://other.example"
	send(t, mux, "fixture-session", in, 422)
	in.Entry = g.Entries[0]
	in.Entry["url"] = "https://home.example"
	in.Entry["area"] = "personal"
	send(t, mux, "fixture-session", in, 422)
	delete(in.Entry, "area")
	send(t, mux, "fixture-session", in, 204)
	f, err := settings.Read[settings.File](filepath.Join(c.Root, in.Service), "config")
	if err != nil || f.Entries[0].Token != "example-secret" {
		t.Fatal("lost credential")
	}
	in.Rev = f.Rev
	in.Entry["token"] = "replacement"
	send(t, mux, "fixture-session", in, 204)
	_, renewed, err := c.lookup(route)
	if err != nil || renewed.Automation || renewed.Rev != "" {
		t.Fatal("reconnected account inherited permissions")
	}
	for _, service := range []string{"voice", "decisions"} {
		send(t, mux, "fixture-session", &change{Service: service, Entry: settings.Values{"token": "synthetic-credential"}}, 404)
	}
}

func TestGoogleBrowserBinding(t *testing.T) {
	c, mux := testServer(t)
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code_verifier") == "" || r.FormValue("code") != "test-code" {
			t.Error("missing proof key")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"synthetic","refresh_token":"unseen-refresh","token_type":"Bearer"}`)
	}))
	defer token.Close()
	client, err := googleClient("test", "client-secret", "https://console.example"+callbackPath)
	if err != nil {
		t.Fatal(err)
	}
	client.Endpoint.TokenURL = token.URL
	c.Google = client
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	var setup panel
	if err := json.UnmarshalRead(send(t, mux, "fixture-session", nil, 200).Body, &setup); err != nil {
		t.Fatal(err)
	}
	for _, service := range googleProducts {
		icon := setup.Groups[service].Form.Icon
		if icon != service {
			t.Errorf("%s setup card has icon %q", service, icon)
			continue
		}
		mark := httptest.NewRecorder()
		mux.ServeHTTP(mark, httptest.NewRequest("GET", "/icons/"+icon+".svg", nil))
		if mark.Code != http.StatusOK || !strings.HasPrefix(mark.Header().Get("Content-Type"), "image/svg+xml") || !strings.Contains(mark.Body.String(), "<svg") {
			t.Errorf("no SVG for %s", service)
		}
	}
	res := send(t, mux, "fixture-session", &change{Service: "gmail", Entry: settings.Values{"name": "Work", "write": true}}, 200)
	var link struct {
		URL string `json:"url"`
	}
	if json.UnmarshalRead(res.Body, &link) != nil {
		t.Fatal("no sign-in link")
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Query().Get("code_challenge") == "" || !strings.Contains(u.Query().Get("scope"), "gmail.modify") || strings.Contains(link.URL, "client-secret") {
		t.Fatal("wrong credentials or scopes")
	}
	callback := func(browser bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://console.example"+callbackPath+"?state="+u.Query().Get("state")+"&code=test-code", nil)
		if browser {
			r.AddCookie(res.Cookies()[0])
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if callback(false).Code != 400 || callback(true).Header().Get("Location") != "/?linked=linked" || callback(true).Code != 400 {
		t.Fatal("callback was not browser bound and single use")
	}
	b, _ := io.ReadAll(send(t, mux, "fixture-session", nil, 200).Body)
	if strings.Contains(string(b), "unseen-refresh") || strings.Contains(string(b), "client-secret") || !strings.Contains(string(b), "Work") {
		t.Fatal("incorrect grant visibility")
	}
}

func TestConnectorDefinedForm(t *testing.T) {
	c, mux := testServer(t)
	dir := filepath.Join(c.Root, "ledger")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	form := connector.Form{Version: 1, Name: "Test Ledger", Kind: "connector", Authorization: "direct", Description: "Synthetic accounts", Fields: []connector.Field{
		connector.AccountLabel(),
		{Key: "key", Type: "secret", Label: "Service key", Required: true},
		{Key: "frequency", Type: "number", Label: "Interval"},
		{Key: "mode", Type: "select", Label: "Scope", Required: true, Options: []connector.Option{{Label: "Orders", Value: "orders"}}},
	}}
	publish := func() {
		if err := settings.Save(dir, "live", settings.Live{Form: form}); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	in := &change{Service: "ledger", FormRev: form.Revision(), Entry: settings.Values{"name": "Office", "key": "synthetic-key", "frequency": 6, "mode": "orders"}}
	in.Entry["unknown"] = false
	send(t, mux, "fixture-session", in, 422)
	delete(in.Entry, "unknown")
	in.Entry["mode"] = "invalid"
	send(t, mux, "fixture-session", in, 422)
	in.Entry["mode"] = "orders"
	send(t, mux, "fixture-session", in, 204)
	body, _ := io.ReadAll(send(t, mux, "fixture-session", nil, 200).Body)
	var p panel
	if json.Unmarshal(body, &p) != nil || strings.Contains(string(body), "synthetic-key") {
		t.Fatal("exposed connector secret")
	}
	g := p.Groups["ledger"]
	if len(g.Entries) != 1 || g.Entries[0]["frequency"] != float64(6) || g.FormRev != form.Revision() {
		t.Fatal("missing typed input")
	}
	in.Entry = g.Entries[0]
	in.Rev = g.Rev
	in.Entry["name"] = "Remote"
	send(t, mux, "fixture-session", in, 204)
	stored, err := settings.Read[settings.File](dir, "config")
	if err != nil || stored.Entries[0].Credentials["key"] != "synthetic-key" {
		t.Fatal("lost write-only value")
	}
	in.Rev = stored.Rev
	form.Fields[1].Type = "text"
	publish()
	send(t, mux, "fixture-session", in, 409)
	body, _ = io.ReadAll(send(t, mux, "fixture-session", nil, 200).Body)
	if strings.Contains(string(body), "synthetic-key") {
		t.Fatal("schema update exposed previous credentials")
	}
	form.Fields[1].Type = "html"
	publish()
	send(t, mux, "fixture-session", in, 404)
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

func TestGoogleLocalSignInOrigin(t *testing.T) {
	const redirect = "http://127.0.0.1:8765" + callbackPath
	client, err := googleClient("test", "test", redirect)
	if err != nil {
		t.Fatal(err)
	}
	c := &Console{Google: client}
	for _, origin := range []string{"http://127.0.0.1:8080", "http://127.0.0.1:8765", "http://localhost:8080", "https://other.example"} {
		req := httptest.NewRequest(http.MethodPost, origin+"/v1/settings", nil)
		rec := httptest.NewRecorder()
		c.begin(rec, req, change{Service: "calendar"})
		if req.URL.Hostname() != "127.0.0.1" {
			if rec.Code != http.StatusMisdirectedRequest || rec.Header().Get("Set-Cookie") != "" {
				t.Fatal("unexpected Google sign-in from a different host")
			}
			continue
		}
		var link struct {
			URL string `json:"url"`
		}
		if rec.Code != http.StatusOK || json.UnmarshalRead(rec.Body, &link) != nil {
			t.Fatal("could not start local sign-in")
		}
		u, err := url.Parse(link.URL)
		if err != nil || u.Query().Get("redirect_uri") != redirect {
			t.Fatal("sign-in must use the exact registered callback")
		}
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
