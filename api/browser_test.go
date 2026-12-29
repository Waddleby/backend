package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/chat"
)

func TestBrowserSocket(t *testing.T) {
	token := strings.Repeat("a", 64)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/live" || r.Header.Get("Authorization") != "Bearer inner" || r.Header.Get("Origin") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, data) != nil {
				return
			}
		}
	}))
	defer service.Close()
	revoked := make(chan struct{})
	s := New(nil)
	web := &fakeSessions{key: "session"}
	s.Web = web
	s.Device = func(key string) <-chan struct{} {
		if key == "device" {
			return revoked
		}
		return nil
	}
	server := httptest.NewServer(s.Handler(token))
	defer server.Close()
	dial := func(key string) (*websocket.Conn, int) {
		opts := &websocket.DialOptions{HTTPHeader: http.Header{"X-Waddleby-Contract": {"v1"}, "Authorization": {"Bearer " + key}}}
		if key == "" {
			opts = &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {server.URL}}, Subprotocols: []string{browserProtocol}}
		}
		c, res, err := websocket.Dial(t.Context(), server.URL+browserSocket, opts)
		if err != nil {
			return nil, res.StatusCode
		}
		return c, 101
	}
	if _, code := dial("device"); code != http.StatusNotFound {
		t.Fatal("disabled browser returned", code)
	}
	s.EnableBrowser(service.URL+"/", "inner")
	if _, code := dial("wrong"); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	// A web session never travels in a header on a socket.
	if _, code := dial("session"); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	echo := func(c *websocket.Conn, first string) error {
		if first != "" {
			if err := c.Write(t.Context(), websocket.MessageText, []byte(first)); err != nil {
				return err
			}
		}
		if err := c.Write(t.Context(), websocket.MessageBinary, []byte("picture")); err != nil {
			return err
		}
		kind, data, err := c.Read(t.Context())
		if err == nil && (kind != websocket.MessageBinary || string(data) != "picture") {
			t.Errorf("got %v %q", kind, data)
		}
		return err
	}
	page, _ := dial("")
	if err := echo(page, "session"); err != nil {
		t.Fatal(err)
	}
	stranger, _ := dial("")
	if err := echo(stranger, "guess"); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatal("unknown session", err)
	}
	// Its sites are signed in, so a page that only a call keeps open has no part in it.
	web.call.Store(chat.CallRef{ID: "call"})
	unattended, _ := dial("")
	if err := echo(unattended, "session"); websocket.CloseStatus(err) != closeSignIn {
		t.Fatal("an unattended page uses the browser", err)
	}
	web.call.Store(chat.CallRef{})
	device, _ := dial("device")
	if err := echo(device, ""); err != nil {
		t.Fatal(err)
	}
	close(revoked)
	bound, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	if _, _, err := device.Read(bound); err == nil || bound.Err() != nil {
		t.Fatal("a removed device keeps watching", err)
	}
	service.Close()
	page2, _ := dial("")
	if err := echo(page2, "session"); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
		t.Fatal("missing service", err)
	}
}
