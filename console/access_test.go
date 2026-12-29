package console

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
	redeem := func(code string, status int) {
		invoke("POST", "pair", "", map[string]string{"platform": "Mac", "code": code}, status)
	}
	old := issue()
	current := issue()
	redeem(old, 401)
	c.access.expires = time.Now().Add(-time.Second)
	redeem(current, 401)
	current = issue()
	invoke("POST", "pair", "", map[string]string{"platform": "Mac", "code": current, "name": "two\nlines"}, 400)
	key := invoke("POST", "pair", "", map[string]string{"platform": "Mac", "code": current, "name": "Nora’s Mac"}, 200)["token"]
	redeem(current, 401)
	if c.Device(key) == nil || c.Device(current) != nil {
		t.Fatal("incorrect credential scope")
	}
	rename := func(id, name string, status int) {
		invoke("POST", "settings/devices", session, map[string]string{"action": "rename", "id": id, "name": name}, status)
	}
	paired := c.access.devices[0]
	if paired.Name != "Nora’s Mac" {
		t.Fatal("name from pairing", paired.Name)
	}
	rename("unknown", "Studio Mac", 404)
	rename(paired.ID, " ", 422)
	rename(paired.ID, strings.Repeat("x", 65), 422)
	rename(paired.ID, " Studio Mac ", 204)
	if c.Device(key) == nil {
		t.Fatal("renaming ended access")
	}
	invoke("GET", "settings", key, nil, 401)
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
	if got := restarted.access.devices[0].Name; got != "Studio Mac" {
		t.Fatal("name not persisted", got)
	}
	revoked := restarted.Device(key)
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
	if restarted.Device(key) != nil {
		t.Fatal("revoked device still authorized")
	}
	if err := restarted.LoadDevices(); err != nil || restarted.Device(key) != nil {
		t.Fatal("revoked device restored")
	}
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
