package plan

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// In a live run the provider refused the first search after a team's lead, with
// unsupported_parameter for tools. This server does the same on a connection
// whose first request had no web search.
func TestSearchAfterLead(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for first, searches := true, false; ; first = false {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			web := strings.Contains(string(data), `"web_search"`)
			if first {
				searches = web
			}
			reply := obj{"type": "error", "status": 400, "error": obj{"code": "unsupported_parameter", "param": "tools"}}
			if !web || searches {
				done := answer(`{"depth":"deep","questions":["When?"]}`)
				if web {
					done = answer("Open on Sunday.\nhttps://zoo.test/hours")
					done.Output = append([]json.RawMessage{raw(obj{"type": "web_search_call", "id": "s", "status": "completed", "action": obj{"type": "search", "query": "zoo"}})}, done.Output...)
				}
				var asked struct{ Model string }
				if json.Unmarshal(data, &asked) != nil {
					return
				}
				reply = obj{"type": "response.completed", "response": obj{"model": asked.Model, "id": "test", "status": "completed", "output": done.Output, "usage": obj{"total_tokens": 64}}}
			}
			if c.Write(r.Context(), websocket.MessageText, raw(reply)) != nil {
				return
			}
		}
	}))
	defer server.Close()
	old := client
	client = &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // The test server stands in for the provider.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}}
	defer func() { client = old }()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	a := connection{Host: "test", ClientID: "client", Subject: "owner", Until: time.Now().Add(time.Hour), Token: grant{Access: "synthetic", Scope: permission}}
	if err := os.WriteFile(filepath.Join(dir, "connection.json"), raw(a), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(dir)
	defer p.Close()
	ask := func(r turn.Request) {
		t.Helper()
		r.Role, r.Long, r.History = turn.Kite, true, []turn.Line{{Author: "owner", Body: "When does the zoo open?"}}
		if _, err := p.Run(t.Context(), r, nil, nil, inference.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	ask(turn.Request{Team: turn.Lead, Difficult: true})
	ask(turn.Request{Research: true})
}
