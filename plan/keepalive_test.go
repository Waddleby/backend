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
			pings := make(chan struct{}, 100)
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{OnPingReceived: func(context.Context, []byte) bool {
				pings <- struct{}{}
				return true
			}})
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
			// Outlive several checks before answering.
			for range 5 {
				select {
				case <-pings:
				case <-read.Done():
					return
				}
			}
			_ = c.Write(read, websocket.MessageText, []byte("late"))
		}))
		c, _, err := websocket.Dial(t.Context(), server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		watch, stop := context.WithCancel(t.Context())
		go keepAlive(watch, c, 20*time.Millisecond, time.Second)
		bound, cancel := context.WithTimeout(t.Context(), time.Minute)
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
