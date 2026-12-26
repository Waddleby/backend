package plan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A provider that thinks for a long time still answers pings. A dead peer
// does not, and must not hold a request without a time limit forever.
func TestKeepAlive(t *testing.T) {
	for _, dead := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			if dead {
				// Pings are only answered while someone reads.
				<-r.Context().Done()
				return
			}
			read := c.CloseRead(r.Context())
			select {
			case <-time.After(300 * time.Millisecond):
				_ = c.Write(read, websocket.MessageText, []byte("late"))
			case <-read.Done():
			}
		}))
		c, _, err := websocket.Dial(t.Context(), server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		watch, stop := context.WithCancel(t.Context())
		go keepAlive(watch, c, 20*time.Millisecond, 100*time.Millisecond)
		bound, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, data, err := c.Read(bound)
		if dead && (err == nil || bound.Err() != nil) || !dead && (err != nil || string(data) != "late") {
			t.Error("dead peer:", dead, string(data), err)
		}
		cancel()
		stop()
		_ = c.CloseNow()
		server.CloseClientConnections()
		server.Close()
	}
}
