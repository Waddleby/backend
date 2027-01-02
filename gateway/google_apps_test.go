package gateway

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
)

// Each account signs in and refreshes with its own app. Otherwise one person's
// token would go out with the secret of another app, or stop working.
func TestSeveralGoogleApps(t *testing.T) {
	const back = "https://console.example" + callbackPath
	export := func(project string) string {
		return `{"web":{"client_id":"` + project + `.apps.example","project_id":"` + project + `","client_secret":"secret-` + project + `","redirect_uris":["` + back + `"]}}`
	}
	for name, raw := range map[string]string{"files": export("private") + "\n" + export("work"), "list": "[" + export("private") + "," + export("work") + "]"} {
		if apps, err := GoogleExport(raw, back); err != nil || len(apps) != 2 || apps[1].Project != "work" || apps[1].ClientSecret != "secret-work" {
			t.Fatal(name, apps, err)
		}
	}
	for name, raw := range map[string]string{"empty": " ", "twice": export("work") + export("work"), "cut off": export("work") + `{"web":`,
		"other callback": export("private") + strings.ReplaceAll(export("work"), "console.example", "other.example")} {
		if _, err := GoogleExport(raw, back); err == nil || strings.Contains(err.Error(), "secret-") {
			t.Error(name, err)
		}
	}

	var used []string
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		used = append(used, r.FormValue("grant_type")+" "+r.FormValue("client_id")+" "+r.FormValue("client_secret"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"synthetic","refresh_token":"unseen-refresh","token_type":"Bearer","expires_in":3600}`)
	}))
	defer token.Close()
	c, mux := testServer(t)
	apps, err := GoogleExport(export("private")+export("work"), back)
	if err != nil {
		t.Fatal(err)
	}
	for i := range apps {
		apps[i].Endpoint.TokenURL = token.URL
	}
	c.useProviders(&providerSet{google: apps})
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	group := func() group {
		var p panel
		if err := json.UnmarshalRead(send(t, mux, "fixture-session", nil, 200).Body, &p); err != nil {
			t.Fatal(err)
		}
		return p.Groups["gmail"]
	}
	link := func(entry settings.Values) string {
		t.Helper()
		g := group()
		var out struct {
			URL string `json:"url"`
		}
		res := send(t, mux, "fixture-session", &change{Service: "gmail", Rev: g.Rev, FormRev: g.FormRev, Entry: entry}, 200)
		if json.UnmarshalRead(res.Body, &out) != nil {
			t.Fatal("no sign-in link")
		}
		u, _ := url.Parse(out.URL)
		r := httptest.NewRequest("GET", back+"?state="+u.Query().Get("state")+"&code=test-code", nil)
		r.AddCookie(res.Cookies()[0])
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Header().Get("Location") != "/?linked=linked" {
			t.Fatal("sign-in failed", w.Code, w.Header())
		}
		return u.Query().Get("client_id")
	}
	if f := group().Form.Fields[1]; f.Key != "app" || len(f.Options) != 2 || f.Options[1].Label != "work" {
		t.Fatal("no choice of the app", f)
	}
	if id := link(settings.Values{"name": "Work", "write": false, "filters": false, "app": "work.apps.example"}); id != "work.apps.example" {
		t.Fatal("signed in with", id)
	}
	saved := group().Entries[0]
	if saved["app"] != "work.apps.example" {
		t.Fatal("the account forgot its app", saved)
	}
	tg, _, err := c.lookup(saved["id"].(string) + ".gmail")
	if err != nil || tg.Entry.App != "" {
		t.Fatal("the choice was stored besides the grant", err)
	}
	if _, err := c.accountToken(t.Context(), tg); err != nil {
		t.Fatal(err)
	}
	if want := "authorization_code work.apps.example secret-work,refresh_token work.apps.example secret-work"; strings.Join(used, ",") != want {
		t.Fatal("wrong credentials", used)
	}

	// A new label needs no sign-in. Another app does.
	g := group()
	saved["name"] = "Office"
	send(t, mux, "fixture-session", &change{Service: "gmail", Rev: g.Rev, FormRev: g.FormRev, Entry: saved}, 204)
	saved["app"] = "private.apps.example"
	if id := link(saved); id != "private.apps.example" {
		t.Fatal("moved to", id)
	}
	// Without its app an account asks for a new sign-in and sends nothing to another one.
	tg, _, _ = c.lookup(saved["id"].(string) + ".gmail")
	c.useProviders(&providerSet{google: apps[1:]})
	used = nil
	if _, err := c.accountToken(t.Context(), tg); !errors.Is(err, mcpclient.ErrSignIn) || len(used) > 0 {
		t.Fatal("used another app", err, used)
	}
	if group().Form.Fields[1].Key == "app" {
		t.Fatal("a choice with one app")
	}
}
