package plan

import (
	"encoding/json"
	"net/url"
	"os"
	"testing"
)

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestWebLoginCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	login := WebLogin(dir, &Models{dir: dir})
	if login(t.Context(), "status") != "disconnected" || login(t.Context(), "start https://example.org/auth/callback") != "unavailable" {
		t.Fatal("invalid initial status or redirect")
	}
	u, err := url.Parse(login(t.Context(), "start http://127.0.0.1:8765/auth/callback"))
	if err != nil || u.Host != "auth.openai.com" || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("missing PKCE")
	}
	if login(t.Context(), "finish state="+u.Query().Get("state")+"&error=access_denied") != "unavailable" || login(t.Context(), "status") != "disconnected" {
		t.Fatal("decline connected account")
	}
}
