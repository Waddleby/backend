package console

import (
	"encoding/json/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wa "github.com/go-webauthn/webauthn/webauthn"
	"waddleby.local/waddleby/settings"
)

func TestPasskeyList(t *testing.T) {
	c, mux := testServer(t)
	const origin = "https://waddleby.test"
	if err := c.OpenEnrollment(&strings.Builder{}, origin); err != nil {
		t.Fatal(err)
	}
	c.access.sessions = map[string]*session{"owner": {used: time.Now(), ended: make(chan struct{})}}
	invoke := func(method, path, key, body string, status int) []passkeyInfo {
		t.Helper()
		r := httptest.NewRequest(method, origin+"/v1/settings/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, status)
		}
		var list []passkeyInfo
		if status == 200 {
			if strings.Contains(w.Body.String(), "publicKey") || json.Unmarshal(w.Body.Bytes(), &list) != nil || list == nil {
				t.Fatal("unexpected list", w.Body)
			}
		}
		return list
	}
	if list := invoke("GET", "passkeys", "owner", "", 200); len(list) != 0 {
		t.Fatal("listed a passkey before one exists", list)
	}
	// The first passkey predates recorded dates.
	keychain := []byte{0xfb, 0xfc, 0x30, 0x07, 0x15, 0x4e, 0x4e, 0xcc, 0x8c, 0x0b, 0x6e, 0x02, 0x05, 0x57, 0xd7, 0xbd}
	owner := passkeys{ID: []byte("owner"), Credentials: []wa.Credential{
		{ID: []byte("old"), PublicKey: []byte("one"), Authenticator: wa.Authenticator{AAGUID: keychain}},
		{ID: []byte("new"), PublicKey: []byte("two"), Authenticator: wa.Authenticator{AAGUID: make([]byte, 16)}},
	}}
	if err := settings.Save(c.authDir(), "passkeys", owner); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(c.authDir(), "passkeys"))
	if err != nil {
		t.Fatal(err)
	}
	c.saveDates(owner, passkeyID(owner.Credentials[1]))
	if after, err := os.ReadFile(filepath.Join(c.authDir(), "passkeys")); err != nil || string(after) != string(before) {
		t.Fatal("dates changed the credential file an earlier version reads", err)
	}
	list := invoke("GET", "passkeys", "owner", "", 200)
	if len(list) != 2 || list[0].Name != "iCloud Keychain" || !list[0].Added.IsZero() || list[1].Name != "Passkey" || list[1].Added.IsZero() {
		t.Fatal("wrong names or dates", list)
	}

	remove := `{"id":"` + list[0].ID + `"}`
	invoke("GET", "passkeys", "stranger", "", 401)
	invoke("POST", "passkey/revoke", "stranger", remove, 401)
	invoke("POST", "passkey/revoke", "owner", `{}`, 404)
	invoke("POST", "passkey/revoke", "owner", remove, 204)
	invoke("POST", "passkey/revoke", "owner", remove, 404)
	left := invoke("GET", "passkeys", "owner", "", 200)
	if len(left) != 1 || left[0] != list[1] {
		t.Fatal("removed the wrong passkey or its date", left)
	}
	invoke("POST", "passkey/remove", "owner", "", 204)
	if left := invoke("GET", "passkeys", "owner", "", 200); len(left) != 0 {
		t.Fatal("passkeys left after removing all", left)
	}
}
