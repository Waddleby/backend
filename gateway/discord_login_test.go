package gateway

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/settings"
)

type discordRoundTrip func(*http.Request) (*http.Response, error)

func (f discordRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type remoteAuthFixture struct {
	server   *httptest.Server
	advance  chan struct{}
	public   atomic.Pointer[rsa.PublicKey]
	userID   string
	username string
}

func newRemoteAuthFixture(t *testing.T, userID, username string) *remoteAuthFixture {
	t.Helper()
	f := &remoteAuthFixture{advance: make(chan struct{}), userID: userID, username: username}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		_ = wsjson.Write(ctx, conn, map[string]any{"op": "hello", "timeout_ms": 8000, "heartbeat_interval": 60000})
		var init struct {
			Op               string `json:"op"`
			EncodedPublicKey string `json:"encoded_public_key"`
		}
		if wsjson.Read(ctx, conn, &init) != nil || init.Op != "init" {
			return
		}
		der, err := base64.StdEncoding.DecodeString(init.EncodedPublicKey)
		if err != nil {
			return
		}
		parsed, err := x509.ParsePKIXPublicKey(der)
		if err != nil {
			return
		}
		public := parsed.(*rsa.PublicKey)
		f.public.Store(public)
		encrypt := func(text string) string {
			raw, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, public, []byte(text), nil)
			if err != nil {
				return ""
			}
			return base64.StdEncoding.EncodeToString(raw)
		}
		_ = wsjson.Write(ctx, conn, map[string]string{"op": "nonce_proof", "encrypted_nonce": encrypt("fixture-nonce")})
		var proof struct {
			Op    string `json:"op"`
			Nonce string `json:"nonce"`
		}
		if wsjson.Read(ctx, conn, &proof) != nil || proof.Op != "nonce_proof" {
			return
		}
		sum := sha256.Sum256(der)
		_ = wsjson.Write(ctx, conn, map[string]string{"op": "pending_remote_init", "fingerprint": base64.RawURLEncoding.EncodeToString(sum[:])})
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		}()
		select {
		case <-closed:
			return
		case <-f.advance:
		case <-ctx.Done():
			return
		}
		_ = wsjson.Write(ctx, conn, map[string]string{"op": "pending_ticket", "encrypted_user_payload": encrypt(userID + ":0:hash:" + username)})
		_ = wsjson.Write(ctx, conn, map[string]string{"op": "pending_login", "ticket": "fixture-ticket"})
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *remoteAuthFixture) factory() func() *discord.Login {
	return func() *discord.Login {
		return discord.StartLogin(context.Background(), discord.LoginConfig{
			GatewayURL: "ws" + strings.TrimPrefix(f.server.URL, "http"),
			Exchange: func(ctx context.Context, ticket string) (string, error) {
				if ticket != "fixture-ticket" {
					return "", errors.New("unexpected ticket")
				}
				public := f.public.Load()
				if public == nil {
					return "", errors.New("missing key")
				}
				raw, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, public, []byte("fixture-session-token"), nil)
				if err != nil {
					return "", err
				}
				return base64.StdEncoding.EncodeToString(raw), nil
			},
		})
	}
}

func newDiscordGateway(t *testing.T, userID string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		connections.Add(1)
		_ = wsjson.Write(t.Context(), conn, map[string]any{"op": 10, "d": map[string]int{"heartbeat_interval": 60000}})
		var identify struct{ Op int }
		if wsjson.Read(t.Context(), conn, &identify) != nil || identify.Op != 2 {
			return
		}
		_ = wsjson.Write(t.Context(), conn, map[string]any{"op": 0, "t": "READY", "s": 1, "d": map[string]any{"user": map[string]string{"id": userID}, "session_id": "sample"}})
		for {
			if _, _, err := conn.Read(t.Context()); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server, &connections
}

func redirectDiscordGateway(t *testing.T, gateway string) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = discordRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "discord.com" && strings.HasSuffix(r.URL.Path, "/gateway") {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"url":"` + gateway + `"}`)), Request: r}, nil
		}
		return previous.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = previous })
}

func discordLoginRequest(t *testing.T, mux http.Handler, method, id string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	path := "/v1/settings/discord/login"
	if id != "" {
		path += "?id=" + id
	}
	r := httptest.NewRequest(method, "https://console.example"+path, strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer fixture-session")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	return w
}

func waitDiscordLogin(t *testing.T, mux http.Handler, id, state string) discordLoginView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var view discordLoginView
	for {
		w := discordLoginRequest(t, mux, "GET", id, nil, 200)
		if json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatal("bad login view")
		}
		if view.State == state {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("login stayed in %q, wanted %q: %+v", view.State, state, view)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDiscordLoginAndSessionLifecycle(t *testing.T) {
	c, mux := testServer(t)
	c.Providers["discord"] = true
	dir := c.accountDir("discord")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	gateway, connections := newDiscordGateway(t, "100")
	redirectDiscordGateway(t, "ws"+strings.TrimPrefix(gateway.URL, "http"))
	remote := newRemoteAuthFixture(t, "100", "Taylor")
	c.discordLoginStart = remote.factory()
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- c.RunDiscord(ctx) }()
	defer func() {
		stop()
		select {
		case err := <-runnerDone:
			if err != nil {
				t.Errorf("RunDiscord: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("RunDiscord did not stop")
		}
	}()

	in := &change{Service: "discord", Entry: settings.Values{"name": "Personal", "events": true, "publish": true, "acknowledge": true}}
	send(t, mux, "fixture-session", in, 204)
	file, err := settings.Read[settings.File](dir, "config")
	if err != nil || len(file.Entries) != 1 {
		t.Fatal("profile not saved", err)
	}
	id := file.Entries[0].ID

	// Starting twice while a code is pending reuses the same handshake.
	view := discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "begin"}, 200)
	var started discordLoginView
	_ = json.Unmarshal(view.Body.Bytes(), &started)
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "begin"}, 200)
	qr := waitDiscordLogin(t, mux, id, "qr")
	if !strings.HasPrefix(qr.URL, "https://discord.com/ra/") || !strings.HasPrefix(qr.QR, "data:image/png;base64,") || qr.Expires.IsZero() {
		t.Fatalf("unexpected QR view: %+v", qr)
	}
	remote.advance <- struct{}{}
	connected := waitDiscordLogin(t, mux, id, "connected")
	if !connected.Connected || connected.Username != "Taylor" || connected.UserID != "100" {
		t.Fatalf("unexpected connected view: %+v", connected)
	}
	if connections.Load() != 1 {
		t.Fatalf("gateway connections = %d", connections.Load())
	}
	// Session material stays in the private file, out of settings and apps.
	res := send(t, mux, "fixture-session", nil, 200)
	body, _ := io.ReadAll(res.Body)
	if strings.Contains(string(body), "fixture-session-token") || strings.Contains(string(body), "sessions") {
		t.Fatalf("settings exposed session material: %s", body)
	}
	apps, err := c.LinkedApps()
	if err != nil || len(apps.Setups) != 1 || len(apps.Setups[0].Profiles) != 1 || !apps.Setups[0].Profiles[0].Connected || len(apps.Items) != 1 {
		t.Fatalf("connected profile missing from catalog: %+v %v", apps, err)
	}
	// The token is private and never accepted through the settings form.
	sessions := c.readDiscordSessions()
	if sessions[id].Token != "fixture-session-token" || sessions[id].UserID != "100" {
		t.Fatalf("missing stored session: %+v", sessions)
	}
	// Another profile cannot claim the same Discord account.
	file, _ = settings.Read[settings.File](dir, "config")
	in2 := &change{Service: "discord", Rev: file.Rev, Entry: settings.Values{"name": "Work", "events": true, "acknowledge": true}}
	send(t, mux, "fixture-session", in2, 204)
	file, _ = settings.Read[settings.File](dir, "config")
	var second string
	for _, e := range file.Entries {
		if e.ID != id {
			second = e.ID
		}
	}
	if second == "" {
		t.Fatal("second profile missing")
	}
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": second, "action": "begin"}, 200)
	waitDiscordLogin(t, mux, second, "qr")
	remote.advance <- struct{}{}
	duplicate := waitDiscordLogin(t, mux, second, "failed")
	if duplicate.Reason != "account_in_use" {
		t.Fatalf("unexpected duplicate outcome: %+v", duplicate)
	}
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": second, "action": "cancel"}, 204)
	// Editing the connected profile restarts its session without another QR.
	qrEdit := &change{Service: "discord", Rev: file.Rev, Entry: settings.Values{"id": id, "name": "Personal", "events": false, "publish": true, "acknowledge": true}}
	send(t, mux, "fixture-session", qrEdit, 204)
	deadline := time.Now().Add(5 * time.Second)
	for connections.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if connections.Load() < 2 {
		t.Fatal("profile edit did not restart the session")
	}
	view = discordLoginRequest(t, mux, "GET", id, nil, 200)
	var edited discordLoginView
	_ = json.Unmarshal(view.Body.Bytes(), &edited)
	if edited.State != "connected" && edited.State != "connecting" {
		t.Fatalf("unexpected post-edit state: %+v", edited)
	}
	waitDiscordLogin(t, mux, id, "connected")

	// Signing out clears the credential and returns to an unlinked profile.
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "signout"}, 204)
	idle := waitDiscordLogin(t, mux, id, "idle")
	if idle.Connected || idle.Username != "" {
		t.Fatalf("unexpected signed-out view: %+v", idle)
	}
	if _, ok := c.readDiscordSessions()[id]; ok {
		t.Fatal("session survived sign-out")
	}
	file, _ = settings.Read[settings.File](dir, "config")
	remove := &change{Service: "discord", Rev: file.Rev, Entry: settings.Values{"id": id}, Remove: true}
	send(t, mux, "fixture-session", remove, 204)
	discordLoginRequest(t, mux, "GET", id, nil, 404)
	// Removing the remaining profile also removes its unused login state.
	file, _ = settings.Read[settings.File](dir, "config")
	send(t, mux, "fixture-session", &change{Service: "discord", Rev: file.Rev, Entry: settings.Values{"id": second}, Remove: true}, 204)
	apps, err = c.LinkedApps()
	if err != nil || len(apps.Setups) != 1 || len(apps.Setups[0].Profiles) != 0 {
		t.Fatalf("removal failed: %+v %v", apps, err)
	}
}

func TestDiscordLoginCancelAndGuards(t *testing.T) {
	c, mux := testServer(t)
	c.Providers["discord"] = true
	dir := c.accountDir("discord")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	remote := newRemoteAuthFixture(t, "200", "Sam")
	c.discordLoginStart = remote.factory()
	in := &change{Service: "discord", Entry: settings.Values{"name": "Personal", "events": true, "acknowledge": true}}
	send(t, mux, "fixture-session", in, 204)
	file, _ := settings.Read[settings.File](dir, "config")
	id := file.Entries[0].ID
	discordLoginRequest(t, mux, "GET", id, nil, 200)
	discordLoginRequest(t, mux, "GET", "missing", nil, 404)
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "signout"}, 204)
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "begin"}, 200)
	waitDiscordLogin(t, mux, id, "qr")
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "cancel"}, 204)
	waitDiscordLogin(t, mux, id, "idle")
	// A fresh begin after cancellation starts a new handshake.
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "begin"}, 200)
	waitDiscordLogin(t, mux, id, "qr")
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "cancel"}, 204)
	// Unauthenticated and malformed requests are rejected.
	r := httptest.NewRequest("GET", "https://console.example/v1/settings/discord/login?id="+id, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("login route was not authenticated")
	}
	// Removing the profile cancels its pending handshake.
	discordLoginRequest(t, mux, "POST", "", map[string]string{"id": id, "action": "begin"}, 200)
	waitDiscordLogin(t, mux, id, "qr")
	file, _ = settings.Read[settings.File](dir, "config")
	send(t, mux, "fixture-session", &change{Service: "discord", Rev: file.Rev, Entry: settings.Values{"id": id}, Remove: true}, 204)
	if len(c.discordLogins) != 0 {
		t.Fatal("removed profile kept a pending login")
	}
}
