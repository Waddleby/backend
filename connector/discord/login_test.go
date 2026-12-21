package discord

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func loginEncrypt(t *testing.T, key *rsa.PublicKey, text string) string {
	t.Helper()
	raw, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, key, []byte(text), nil)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func loginWrite(t *testing.T, ctx context.Context, conn *websocket.Conn, value any) error {
	t.Helper()
	return wsjson.Write(ctx, conn, value)
}

func waitLogin(t *testing.T, login *Login, state string) LoginStatus {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		status := login.Status()
		if status.State == state {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("login stayed in %q, wanted %q", status.State, state)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRemoteAuthLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var clientKey atomic.Pointer[rsa.PublicKey]
	var ticketSeen atomic.Value
	qrReady := make(chan struct{})
	sendTicket := make(chan struct{})
	serverDone := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(err error) {
			select {
			case serverDone <- err:
			default:
			}
		}
		if r.Header.Get("Origin") != "https://discord.com" {
			fail(errors.New("missing Discord Origin header"))
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
		if err != nil {
			fail(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		if err = loginWrite(t, ctx, conn, map[string]any{"op": "hello", "timeout_ms": 6000, "heartbeat_interval": 25}); err != nil {
			fail(err)
			return
		}
		var init loginPacket
		if err = wsjson.Read(ctx, conn, &init); err != nil || init.Op != "init" {
			fail(errors.New("expected init"))
			return
		}
		encoded, err := base64.StdEncoding.DecodeString(init.EncodedPublicKey)
		if err != nil {
			fail(err)
			return
		}
		parsed, err := x509.ParsePKIXPublicKey(encoded)
		if err != nil {
			fail(err)
			return
		}
		public := parsed.(*rsa.PublicKey)
		clientKey.Store(public)
		nonce := []byte("sample-nonce")
		if err = loginWrite(t, ctx, conn, map[string]string{"op": "nonce_proof", "encrypted_nonce": loginEncrypt(t, public, string(nonce))}); err != nil {
			fail(err)
			return
		}
		var proof loginPacket
		if err = wsjson.Read(ctx, conn, &proof); err != nil || proof.Op != "nonce_proof" || proof.Nonce != base64.RawURLEncoding.EncodeToString(nonce) {
			fail(errors.New("incorrect nonce proof"))
			return
		}
		fingerprint := base64.RawURLEncoding.EncodeToString(func() []byte {
			sum := sha256.Sum256(encoded)
			return sum[:]
		}())
		if err = loginWrite(t, ctx, conn, map[string]string{"op": "pending_remote_init", "fingerprint": fingerprint}); err != nil {
			fail(err)
			return
		}
		close(qrReady)
		<-sendTicket
		if err = loginWrite(t, ctx, conn, map[string]string{"op": "pending_ticket", "encrypted_user_payload": loginEncrypt(t, public, "100:0:hash:Taylor")}); err != nil {
			fail(err)
			return
		}
		if err = loginWrite(t, ctx, conn, map[string]string{"op": "pending_login", "ticket": "fixture-ticket"}); err != nil {
			fail(err)
			return
		}
		// Acknowledge heartbeats until the client closes after exchanging.
		for {
			var packet loginPacket
			if err = wsjson.Read(ctx, conn, &packet); err != nil {
				serverDone <- nil
				return
			}
			if packet.Op == "heartbeat" {
				_ = wsjson.Write(ctx, conn, map[string]string{"op": "heartbeat_ack"})
			}
		}
	}))
	defer server.Close()

	login := StartLogin(ctx, LoginConfig{
		GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http"),
		Exchange: func(ctx context.Context, ticket string) (string, error) {
			ticketSeen.Store(ticket)
			public := clientKey.Load()
			if public == nil {
				return "", errors.New("no client key")
			}
			return loginEncrypt(t, public, "fixture-session-token"), nil
		},
	})
	defer login.Close()

	<-qrReady
	qr := waitLogin(t, login, "qr")
	if !strings.HasPrefix(qr.URL, "https://discord.com/ra/") || qr.Expires.IsZero() {
		t.Fatalf("unexpected QR status: %+v", qr)
	}
	close(sendTicket)
	// Give the heartbeat a chance to be sent and acknowledged while waiting.
	time.Sleep(90 * time.Millisecond)
	identity, err := login.Wait(ctx)
	if err != nil || identity.UserID != "100" || identity.Username != "Taylor" || identity.Token != "fixture-session-token" || ticketSeen.Load() != "fixture-ticket" {
		t.Fatalf("unexpected login result: %+v %v", identity, err)
	}
	status := login.Status()
	if status.State != "completed" || status.URL != "" || status.Username != "Taylor" {
		t.Fatalf("unexpected completed status: %+v", status)
	}
	if raw, _ := json.Marshal(status); strings.Contains(string(raw), "fixture-session-token") || strings.Contains(string(raw), "token") {
		t.Fatalf("status exposed a token: %s", raw)
	}
	select {
	case err = <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("gateway did not close")
	}
}

func TestRemoteAuthFailureStates(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_ = wsjson.Write(t.Context(), conn, map[string]any{"op": "hello", "timeout_ms": 70, "heartbeat_interval": 60000})
			for {
				if _, _, err := conn.Read(t.Context()); err != nil {
					return
				}
			}
		}))
		defer server.Close()
		login := StartLogin(t.Context(), LoginConfig{GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http")})
		defer login.Close()
		_, err := login.Wait(t.Context())
		if !errors.Is(err, ErrLoginExpired) || login.Status().State != "expired" || login.Status().Reason != "timeout" {
			t.Fatalf("unexpected timeout result: %v %+v", err, login.Status())
		}
	})
	t.Run("fingerprint mismatch", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_ = wsjson.Write(t.Context(), conn, map[string]any{"op": "hello", "timeout_ms": 6000, "heartbeat_interval": 60000})
			var init loginPacket
			if wsjson.Read(t.Context(), conn, &init) != nil {
				return
			}
			_ = wsjson.Write(t.Context(), conn, map[string]string{"op": "pending_remote_init", "fingerprint": "not-the-key-digest"})
			_, _, _ = conn.Read(t.Context())
		}))
		defer server.Close()
		login := StartLogin(t.Context(), LoginConfig{GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http")})
		defer login.Close()
		_, err := login.Wait(t.Context())
		if !errors.Is(err, ErrLoginRejected) || login.Status().State != "failed" || login.Status().Reason != "rejected" {
			t.Fatalf("unexpected mismatch result: %v %+v", err, login.Status())
		}
	})
	t.Run("server cancel", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_ = wsjson.Write(t.Context(), conn, map[string]any{"op": "hello", "timeout_ms": 6000, "heartbeat_interval": 60000})
			_ = wsjson.Write(t.Context(), conn, map[string]string{"op": "cancel"})
			_, _, _ = conn.Read(t.Context())
		}))
		defer server.Close()
		login := StartLogin(t.Context(), LoginConfig{GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http")})
		defer login.Close()
		_, err := login.Wait(t.Context())
		if !errors.Is(err, ErrLoginCancelled) || login.Status().State != "cancelled" || login.Status().Reason != "cancelled" {
			t.Fatalf("unexpected cancel result: %v %+v", err, login.Status())
		}
	})
	t.Run("local close", func(t *testing.T) {
		ready := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_ = wsjson.Write(t.Context(), conn, map[string]any{"op": "hello", "timeout_ms": 6000, "heartbeat_interval": 60000})
			close(ready)
			for {
				if _, _, err := conn.Read(t.Context()); err != nil {
					return
				}
			}
		}))
		defer server.Close()
		login := StartLogin(t.Context(), LoginConfig{GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http")})
		<-ready
		time.Sleep(20 * time.Millisecond)
		login.Close()
		_, err := login.Wait(t.Context())
		if !errors.Is(err, ErrLoginCancelled) || login.Status().State != "cancelled" {
			t.Fatalf("unexpected close result: %v %+v", err, login.Status())
		}
	})
	t.Run("missed heartbeat", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"discord.com"}})
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_ = wsjson.Write(t.Context(), conn, map[string]any{"op": "hello", "timeout_ms": 5000, "heartbeat_interval": 25})
			for {
				if _, _, err := conn.Read(t.Context()); err != nil {
					return
				}
			}
		}))
		defer server.Close()
		login := StartLogin(t.Context(), LoginConfig{GatewayURL: "ws" + strings.TrimPrefix(server.URL, "http")})
		defer login.Close()
		_, err := login.Wait(t.Context())
		if !errors.Is(err, ErrLoginUnavailable) || login.Status().State != "failed" || login.Status().Reason != "unavailable" {
			t.Fatalf("unexpected heartbeat result: %v %+v", err, login.Status())
		}
	})
}

func TestDefaultExchange(t *testing.T) {
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	var status int
	var body string
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://discord.com/api/v9/users/@me/remote-auth/login" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected ticket exchange request: %s %s", r.Method, r.URL)
		}
		raw, _ := io.ReadAll(r.Body)
		if string(raw) != `{"ticket":"fixture-ticket"}` {
			t.Errorf("unexpected ticket body: %s", raw)
		}
		return response(status, body), nil
	})
	status, body = 200, `{"encrypted_token":"fixture-encrypted"}`
	encrypted, err := exchangeTicket(t.Context(), "fixture-ticket")
	if err != nil || encrypted != "fixture-encrypted" {
		t.Fatalf("exchange: %q %v", encrypted, err)
	}
	status, body = 400, `{"captcha_key":["captcha-required"],"captcha_service":"hcaptcha"}`
	if _, err = exchangeTicket(t.Context(), "fixture-ticket"); !errors.Is(err, ErrLoginCaptcha) {
		t.Fatalf("captcha: %v", err)
	}
	status, body = 400, `{"message":"invalid ticket"}`
	if _, err = exchangeTicket(t.Context(), "fixture-ticket"); !errors.Is(err, ErrLoginRejected) {
		t.Fatalf("rejected: %v", err)
	}
	status, body = 429, `{"retry_after":1}`
	if _, err = exchangeTicket(t.Context(), "fixture-ticket"); !errors.Is(err, ErrLoginUnavailable) {
		t.Fatalf("rate limit: %v", err)
	}
}
