package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// One sequential lane per authenticated owner. Only the socket is reused.
// A response ID never leaves the turn that obtained it.
type lane struct {
	last    time.Time
	account *connection
	sock    *websocket.Conn
}

func (l *lane) close() {
	if l.sock != nil {
		_ = l.sock.CloseNow()
		l.sock = nil
	}
}
func socketPayload(in obj) obj {
	out := maps.Clone(in)
	delete(out, "stream")
	out["type"] = "response.create"
	return out
}
func (l *lane) connect(ctx context.Context) error {
	if l.sock == nil {
		c, res, err := websocket.Dial(ctx, "wss://api.openai.com/v1/responses", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + l.account.Token.Access}}})
		if err != nil {
			if res != nil {
				return fmt.Errorf("WS handshake HTTP %d", res.StatusCode)
			}
			return errors.New("WS connection failed")
		}
		l.sock = c
		l.sock.SetReadLimit(4 << 20)
	}
	return nil
}
func (l *lane) send(ctx context.Context, in obj, emit func(string) error) (response, error) {
	if err := l.connect(ctx); err != nil {
		return response{}, err
	}
	b, err := json.Marshal(socketPayload(in))
	if err != nil {
		return response{}, err
	}
	if l.sock.Write(ctx, websocket.MessageText, b) != nil {
		l.close()
		return response{}, errors.New("WS send failed")
	}
	// Without a time limit nothing else would notice a dead connection.
	if _, limited := ctx.Deadline(); !limited {
		watch, stop := context.WithCancel(ctx)
		defer stop()
		go keepAlive(watch, l.sock, pingEvery, pongWithin)
	}
	var assembled assembler
	for {
		_, b, err := l.sock.Read(ctx)
		if err != nil {
			l.close()
			return response{firstOutput: assembled.firstOutput}, errors.New("WS disconnected")
		}
		r, done, err := assembled.accept(b, emit)
		if err != nil {
			l.close()
		}
		if done || err != nil {
			r.firstOutput = assembled.firstOutput
			return r, err
		}
	}
}

const (
	pingEvery  = 30 * time.Second
	pongWithin = 20 * time.Second
)

// keepAlive closes a connection whose peer stopped answering. The provider may
// think for as long as it likes. The concurrent read receives each pong.
func keepAlive(ctx context.Context, sock *websocket.Conn, every, within time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		ping, stop := context.WithTimeout(ctx, within)
		err := sock.Ping(ping)
		stop()
		if err != nil {
			if ctx.Err() == nil {
				_ = sock.CloseNow()
			}
			return
		}
	}
}
