package plan

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
func TestCallback(t *testing.T) {
	for _, v := range []struct {
		q, prior string
		ok       bool
	}{
		{"state=x&code=c&client_id=a", "", true}, {"state=x&code=c", "a", true},
		{"state=x&state=x&code=c", "a", false}, {"state=x&code=c&client_id=b", "a", false},
		{"state=x&error=access_denied&code=c", "a", false}, {"state=y&code=c", "a", false},
		{"state=x&code=c", "", false}, {"state=x&code=c&client_id=dynamic_agent_client", "", false},
	} {
		q, _ := url.ParseQuery(v.q)
		_, e := callbackID(q, "x", v.prior)
		if (e == nil) != v.ok {
			t.Error("unexpected OAuth result")
		}
	}
}
func TestStream(t *testing.T) {
	b := "event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"yes\"}\r\n\r\n"
	var text string
	r, err := stream(strings.NewReader(b+"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"usage\":{\"total_tokens\":10}}}\n\n"), func(d string) error { text += d; return nil })
	if err != nil || text != "yes" || r.Usage.Total != 10 {
		t.Fatal(err)
	}
	for _, bad := range []string{b, b + "data: [DONE]\n\n", "data: {\"type\":\"error\",\"error\":{\"message\":\"SENSITIVE\",\"code\":\"failure\"}}\n\n", "data: {\"type\":\"response.failed\"}\n\n"} {
		_, err := stream(strings.NewReader(bad), nil)
		if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
			t.Fatal("bad stream accepted or leaked")
		}
	}
}

func TestWebLoginCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	login := WebLogin(dir, nil)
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

// The web settings show this list. A model that the plan hides counts as missing.
func TestModelOffers(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := save(filepath.Join(dir, "connection.json"), connection{Host: "h", Until: time.Now().Add(time.Hour), Token: grant{Access: "synthetic", Scope: permission}}); err != nil {
		t.Fatal(err)
	}
	mock(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != api+"/models" {
			t.Error("more than a look at the list", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"gpt-6.3-astra","visibility":"list"},{"slug":"gpt-6.2-sol","visibility":"hide"}]}`))}, nil
	})
	const want = `[{"model":"gpt-6.3-astra","for":["Pip","Robin","Kite","Complex Kite","Owl","Lark","Jay","calls and meeting notes"],"available":true},` +
		`{"model":"gpt-6.2-sol","for":["Wren"],"available":false},{"model":"gpt-6.1-terra","for":["quick web questions"],"optional":true,"available":false}]`
	if got := WebLogin(dir, nil)(t.Context(), "models"); got != want {
		t.Fatal(got)
	}
}
