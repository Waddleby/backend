package gateway

import (
	"bytes"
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

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/console"
	"waddleby.local/waddleby/settings"
)

func (fixture) AccountSuggestions(context.Context) (map[string]chat.AccountHints, error) {
	return nil, nil
}
func (fixture) Linked(context.Context) (*chat.Linked, error)           { return &chat.Linked{}, nil }
func (fixture) WorkPattern(context.Context) (*chat.WorkPattern, error) { return nil, nil }

func (fixture) WithdrawReports(context.Context, string) error                    { return nil }
func (fixture) PollStatuses(context.Context) (map[string]chat.PollStatus, error) { return nil, nil }

type fixture struct{ console.Store }

func (fixture) Exchange(context.Context, connector.Call) (connector.Result, error) {
	panic("unexpected exchange")
}
func (fixture) Webhook(context.Context, connector.Account, string, string, string, connector.Origin, time.Time) error {
	panic("unexpected hook")
}

func (fixture) History(context.Context, chat.Window) (chat.Page, error) {
	return chat.Page{Workspace: &chat.Workspace{}, Memory: &chat.MemorySnapshot{Notes: []chat.Note{{Category: "about", Body: "private biography"}, {Category: "communication", ProfilePage: "assistant", Body: "brief"}}}}, nil
}
func testServer(t *testing.T) (*Service, *http.ServeMux) {
	t.Helper()
	c := &Service{Providers: map[string]bool{"homeassistant": true}, Store: fixture{}, Root: t.TempDir()}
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
	api := &console.Console{Root: c.Root, Store: fixture{}, Integrations: Client{Bus: localCall{bus.Control, c.ControlHandler()}}}
	if err := api.LoadDevices(); err != nil {
		t.Fatal(err)
	}
	inner := http.NewServeMux()
	api.Mount(inner)
	var out strings.Builder
	if err := api.OpenEnrollment(&out, ""); err != nil {
		t.Fatal(err)
	}
	parts := strings.Fields(out.String())
	login := apiCall(t, inner, "/v1/settings/login", map[string]string{"password": "fixture-password", "bootstrap": parts[len(parts)-1]})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer fixture-session" {
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer "+login["session"].(string))
		}
		inner.ServeHTTP(w, r)
	})
	return c, mux
}

// Exercise both sides of the wire format without a live broker.
type localCall struct {
	lane   bus.Lane
	handle bus.Handler
}

func (l localCall) Call(ctx context.Context, lane bus.Lane, op string, data []byte) ([]byte, error) {
	if lane != l.lane {
		return nil, errDenied
	}
	if op == "http" && bytes.Contains(data, []byte("Authorization")) {
		return nil, errDenied
	}
	return l.handle(ctx, op, data)
}

func apiCall(t *testing.T, h http.Handler, path string, body map[string]string) map[string]any {
	t.Helper()
	data, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "https://console.example"+path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer fixture-session")
	r.Header.Set("X-Waddleby-Contract", "v1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == 204 {
		return nil
	}
	var result map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal(path, w.Code)
	}
	return result
}
func pairDevice(t *testing.T, h http.Handler) (string, func()) {
	t.Helper()
	issue := apiCall(t, h, "/v1/settings/devices", map[string]string{"action": "issue", "origin": "https://console.example"})
	pair := apiCall(t, h, "/v1/pair", map[string]string{"platform": "Mac", "code": issue["code"].(string)})
	return pair["token"].(string), func() {
		r := httptest.NewRequest("GET", "https://console.example/v1/settings/devices", nil)
		r.Header.Set("Authorization", "Bearer fixture-session")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var devices []struct {
			ID string `json:"id"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &devices) != nil || len(devices) != 1 {
			t.Fatal("device list")
		}
		apiCall(t, h, "/v1/settings/devices", map[string]string{"action": "revoke", "id": devices[0].ID})
	}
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

	in := &change{Service: "homeassistant", Entry: settings.Values{"name": "House", "url": "https://home.example", "token": "example-secret"}}
	send(t, mux, "fixture-session", in, 204)
	send(t, mux, "fixture-session", in, 409)
	res := send(t, mux, "fixture-session", nil, 200)
	data, _ := io.ReadAll(res.Body)
	var p struct {
		panel
		Notes []chat.Note `json:"notes"`
	}
	if json.Unmarshal(data, &p) != nil || strings.Contains(string(data), "example-secret") || strings.Contains(string(data), "private biography") || len(p.Groups) != 7 || len(p.Notes) != 1 {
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
	if err != nil || renewed.Automation || renewed.Poll || renewed.Rev == "before" {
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

func TestGoogleLocalSignInOrigin(t *testing.T) {
	const redirect = "http://127.0.0.1:8765" + callbackPath
	client, err := googleClient("test", "test", redirect)
	if err != nil {
		t.Fatal(err)
	}
	c := &Service{Google: client}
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

func (fixture) Hatched(context.Context) (bool, error)      { return true, nil }
func (fixture) SetupStage(context.Context) (string, error) { return "memory", nil }
