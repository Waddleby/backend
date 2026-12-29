package console

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

func TestEnrollmentAndDeviceAccess(t *testing.T) {
	c, mux := testServer(t)
	invoke := func(method, path, key string, body any, status int) map[string]string {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "https://example.org/v1/"+path, strings.NewReader(string(data)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Waddleby-Contract", "v1")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status %d want %d", path, w.Code, status)
		}
		var out map[string]string
		if status == 200 && path != "settings" {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	login := func(bootstrap, pw string, status int) string {
		return invoke("POST", "settings/login", "", map[string]string{"password": pw, "bootstrap": bootstrap}, status)["session"]
	}
	password := "a very synthetic choice"
	var out strings.Builder
	if err := c.OpenEnrollment(&out, ""); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(out.String())
	code := words[len(words)-1]
	login("", password, 401)
	session := login(code, password, 200)
	if session == "" {
		t.Fatal("no session")
	}
	login(code, "a replacement password", 401)
	login("", "another wrong password", 401)
	invoke("GET", "settings", code, nil, 401)
	invoke("GET", "settings", session, nil, 200)
	issue := func() string {
		return invoke("POST", "settings/devices", session, map[string]string{"action": "issue", "origin": "https://example.org"}, 200)["code"]
	}
	redeem := func(code string, status int) string {
		return invoke("POST", "pair", "", map[string]string{"platform": "Mac", "code": code}, status)["token"]
	}
	old := issue()
	current := issue()
	redeem(old, 401)
	c.access.expires = time.Now().Add(-time.Second)
	redeem(current, 401)
	current = issue()
	key := redeem(current, 200)
	redeem(current, 401)
	if c.Device(key) == nil || c.Device(current) != nil {
		t.Fatal("incorrect credential scope")
	}
	invoke("GET", "settings", key, nil, 401)
	// A device route lets the key through. No gateway answers here.
	transcript := func(key string, status int) {
		invoke("POST", "settings/meet", key, map[string]string{}, status)
	}
	transcript("wrong", 401)
	transcript(key, 503)
	other := login("", password, 200)
	pending := issue()
	change := func(key, old, next string, status int) {
		invoke("POST", "settings/password", key, map[string]string{"current": old, "password": next}, status)
	}
	change("", password, "new-test", 401)
	change(session, password, "seven!!", 422)
	change(session, "incorrect", "new-test", 403)
	change(session, password, "new-test", 204)
	invoke("GET", "settings", other, nil, 401)
	redeem(pending, 401)
	login("", password, 401)
	password = "new-test"
	activeCode := issue()
	invoke("DELETE", "settings/devices", session, nil, 204)
	invoke("GET", "settings", session, nil, 401)
	redeem(activeCode, 401)
	restarted := &Console{Root: c.Root, Store: c.Store}
	if err := restarted.LoadDevices(); err != nil {
		t.Fatal(err)
	}
	revoked, withdrawn := restarted.Device(key), restarted.Withdrawn()
	if revoked == nil {
		t.Fatal("device not persisted")
	}
	mux = http.NewServeMux()
	restarted.Mount(mux)
	session = login("", password, 200)
	invoke("POST", "settings/devices", session, map[string]string{"action": "revoke", "id": restarted.access.devices[0].ID}, 204)
	select {
	case <-revoked:
	default:
		t.Fatal("active socket left open")
	}
	select {
	case <-withdrawn:
	default:
		t.Fatal("a call from before a restart outlives its device")
	}
	if restarted.Device(key) != nil {
		t.Fatal("revoked device still authorized")
	}
	if err := restarted.LoadDevices(); err != nil || restarted.Device(key) != nil {
		t.Fatal("revoked device restored")
	}
	transcript(key, 401)
}

func TestOneTimeEnrollment(t *testing.T) {
	c, mux := testServer(t)
	var out strings.Builder
	if err := c.OpenEnrollment(&out, "https://waddleby.test"); err != nil {
		t.Fatal(err)
	}
	parts := strings.Fields(out.String())
	code := parts[len(parts)-1]
	enroll := func(password string, want int) {
		data, _ := json.Marshal(map[string]string{"bootstrap": code, "password": password})
		r := httptest.NewRequest("POST", "https://waddleby.test/v1/settings/login", strings.NewReader(string(data)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal("wrong enrollment response", w.Code)
		}
	}
	artwork := func(want bool) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "https://waddleby.test/v1/settings/login", nil))
		var out struct {
			Hatched *bool `json:"hatched"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Hatched == nil || *out.Hatched != want {
			t.Fatal("login artwork", w.Code)
		}
	}
	artwork(false)
	enroll(code, 401)
	c.enrollUntil = time.Now().Add(-time.Second)
	enroll("synthetic test password", 401)
	c.enrollUntil = time.Now().Add(time.Minute)
	enroll("1234567", 422)
	enroll("123456🙂", 422)
	enroll("1234567🙂", 200)
	artwork(true)
	data, _ := json.Marshal(map[string]string{"password": "1234567🙂"})
	r := httptest.NewRequest("POST", "https://waddleby.test/v1/settings/login", strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("eight-character sign-in", w.Code)
	}
	enroll("a different synthetic password", 401)
	out.Reset()
	if err := c.OpenEnrollment(&out, ""); err != nil || out.Len() != 0 {
		t.Fatal("reissued password after setup")
	}
}

// Words in a call keep the page open for the call and for nothing else.
func TestCallKeepsSession(t *testing.T) {
	c, mux := testServer(t)
	var out strings.Builder
	if err := c.OpenEnrollment(&out, ""); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(out.String())
	invoke := func(method, path, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://example.org/v1/settings"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(method, path, w.Code, want)
		}
		return w
	}
	login := func(key, bootstrap string) string {
		t.Helper()
		var reply map[string]string
		body := `{"password":"a synthetic choice","bootstrap":"` + bootstrap + `"}`
		if err := json.Unmarshal(invoke("POST", "/login", key, body, 200).Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply["session"]
	}
	state := func(key string, open bool, call string) {
		t.Helper()
		if gotOpen, gotCall := c.WebSession(key, true); gotOpen != open || gotCall.ID != call {
			t.Fatal("session", gotOpen, gotCall)
		}
	}
	tab := login("", words[len(words)-1])
	s := c.access.sessions[tab]
	ago := func(used, heard time.Duration) { s.used, s.heard = time.Now().Add(-used), time.Now().Add(-heard) }

	// A list that refreshes itself is no use of the page. A click is.
	ago(29*time.Minute, time.Hour)
	invoke("GET", "", tab, "", 200)
	if time.Since(s.used) < 29*time.Minute {
		t.Fatal("reading settings extended the session")
	}
	invoke("GET", "/devices", tab, "", 200)
	if time.Since(s.used) > time.Minute {
		t.Fatal("a click did not extend the session")
	}

	ago(31*time.Minute, time.Hour)
	s.heard = time.Now().Add(-29 * time.Minute)
	c.Heard(tab, chat.CallRef{ID: "call"})
	state(tab, true, "call")
	state(tab, true, "call") // The touch before changed nothing.
	for _, path := range []string{"", "/devices", "/gateway", "/passkeys", "/skills"} {
		if w := invoke("GET", path, tab, "", 401); !strings.Contains(w.Header().Get("WWW-Authenticate"), "insufficient_user_authentication") {
			t.Fatal("no request to sign in again", path)
		}
	}
	invoke("POST", "/password", tab, `{"current":"a synthetic choice","password":"another choice"}`, 401)
	invoke("POST", "/login", tab, `{"password":"a wrong choice"}`, 401)
	state(tab, true, "call")
	if login(tab, "") != tab {
		t.Fatal("signing in again would end the call")
	}
	state(tab, true, "")

	// The usual half hour starts from the last words. Nothing revives it.
	ended := c.Ended(tab)
	ago(31*time.Minute, 31*time.Minute)
	c.Heard(tab, chat.CallRef{ID: "call"})
	state(tab, false, "")
	select {
	case <-ended:
	default:
		t.Fatal("the call of an expired session goes on")
	}

	// Another tab changes the password, or this one signs out during a call.
	one, other := login("", ""), login("", "")
	ended = c.Ended(other)
	withdrawn := c.Withdrawn()
	invoke("POST", "/password", one, `{"current":"a synthetic choice","password":"another choice"}`, 204)
	select {
	case <-ended:
	default:
		t.Fatal("the call of another session goes on")
	}
	select {
	case <-withdrawn:
	default:
		t.Fatal("a call from before a restart outlives a password change")
	}
	s, ended = c.access.sessions[one], c.Ended(one)
	ago(31*time.Minute, 0)
	c.Heard(one, chat.CallRef{ID: "call"})
	invoke("DELETE", "/devices", one, "", 204)
	select {
	case <-ended:
	default:
		t.Fatal("signing out left the call open")
	}
}

// The web app compares these before it shows anything else, and clients are
// generated from the published file.
func TestSignInNamesTheContract(t *testing.T) {
	_, mux := testServer(t)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/settings/login", nil))
	var reply struct {
		Contract     string `json:"contract"`
		OldestClient string `json:"oldestClient"`
	}
	var published struct {
		Info struct {
			Version string `json:"version"`
			Oldest  string `json:"x-oldest-client"`
		} `json:"info"`
	}
	raw, err := os.ReadFile("../contracts/client/v1/openapi.json")
	if err != nil || json.Unmarshal(raw, &published) != nil || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
		t.Fatal(err, w.Body)
	}
	if reply.Contract != published.Info.Version || reply.OldestClient != published.Info.Oldest {
		t.Fatal("the server and openapi.json name different versions", reply, published)
	}
}

// What a tab keeps during an update must open nothing a second time, later, or
// after the owner locked the session or changed the password.
func TestHandover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, mux := testServer(t)
		salt := secret(16)
		if err := settings.Save(c.authDir(), "password", verifier{salt, passwordHash("old password", salt)}); err != nil {
			t.Fatal(err)
		}
		call := func(method, path, session string, in map[string]string, want int) map[string]string {
			t.Helper()
			body, _ := json.Marshal(in)
			r := httptest.NewRequest(method, "/v1/settings/"+path, strings.NewReader(string(body)))
			r.Header.Set("Content-Type", "application/json")
			if session != "" {
				r.Header.Set("Authorization", "Bearer "+session)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s got %d, want %d", path, w.Code, want)
			}
			var out map[string]string
			if want == 200 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
				t.Fatal(w.Body)
			}
			return out
		}
		unsent := map[string]string{"text": strings.Repeat("unsent ", 5000)}
		begin := func(session string) map[string]string {
			t.Helper()
			return map[string]string{"code": call("POST", "handover", session, unsent, 200)["code"]}
		}
		call("POST", "handover", "", unsent, 401)
		code := begin("fixture-session")
		claimed := call("POST", "handover/claim", "", code, 200)
		session := claimed["session"]
		if claimed["text"] != unsent["text"] || session == "fixture-session" {
			t.Fatal("the session was not replaced or the text changed")
		}
		call("POST", "handover/claim", "", code, 401)            // Once.
		call("POST", "handover", "fixture-session", unsent, 401) // The old session ended.
		late := begin(session)
		time.Sleep(handoverTime)
		synctest.Wait()
		if len(c.access.handovers) != 0 {
			t.Fatal("expired text stays in memory")
		}
		call("POST", "handover/claim", "", late, 401)
		changed := begin(session)
		call("POST", "password", session, map[string]string{"current": "old password", "password": "new password"}, 204)
		call("POST", "handover/claim", "", changed, 401)
		// Words in a call keep a session open for the call, not for a new page.
		talking := begin(session)
		s, ended := c.access.sessions[session], c.Ended(session)
		used := s.used
		c.Heard(session, chat.CallRef{ID: "call"})
		s.used = time.Now().Add(-idle)
		call("POST", "handover", session, unsent, 401)
		call("POST", "handover/claim", "", talking, 401)
		select {
		case <-ended:
			t.Fatal("a refused claim ended the call")
		default:
		}
		s.used = used
		locked := begin(session) // The owner keeps this session after a new password.
		call("DELETE", "devices", session, nil, 204)
		if len(c.access.handovers) != 0 {
			t.Fatal("a locked session leaves its text behind")
		}
		call("POST", "handover/claim", "", locked, 401)
	})
}
