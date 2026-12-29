// Package hometest answers the Home Assistant commands Waddleby uses, for tests.
package hometest

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

const Token = "fake-token"

// A House answers the commands the client uses. It fails the test if a
// request names a device outside the selection, or asks for all of them.
type House struct {
	T       *testing.T
	Allowed []string
	States  map[string]string
	History string
	// Reported holds the state document of single devices.
	Reported map[string]string
	// Plain returns the status of a request outside the socket, or zero.
	Plain func() int
	// Call handles an approved action.
	Call func(ctx context.Context, c *websocket.Conn, id int, msg map[string]any)
	// Live runs after a subscription.
	Live func(ctx context.Context, send func(string), id int)
	// Whole allows a client that shares the whole home to follow everything.
	Whole bool
	// Admin makes the token one of an administrator.
	Admin bool
	// Answer handles the commands of optional features. It returns the result
	// or an error code. Without it such a command fails the test.
	Answer   func(kind string, msg map[string]any) (result, code string)
	Sessions atomic.Int32
	mu       sync.Mutex
	asked    []string
	news     map[string]func(event string)
}

// Announce sends an update to the subscriber of this event type, such as
// entity_registry_updated, or of the states if kind is empty.
func (h *House) Announce(kind, event string) {
	h.mu.Lock()
	send := h.news[kind]
	h.mu.Unlock()
	if send != nil {
		send(event)
	}
}

func (h *House) subscribed(kind string, send func(event string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.news == nil {
		h.news = map[string]func(string){}
	}
	h.news[kind] = send
}

func (h *House) record(s string) { h.mu.Lock(); h.asked = append(h.asked, s); h.mu.Unlock() }

// Count returns how often a command arrived.
func (h *House) Count(s string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.asked {
		if a == s {
			n++
		}
	}
	return n
}

func (h *House) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/states/"); ok {
		// The feature for updates covers every update.
		if r.Header.Get("Authorization") != "Bearer "+Token || !slices.Contains(h.Allowed, id) && !strings.HasPrefix(id, "update.") {
			h.T.Error("asked for a private device", id)
		}
		h.record("GET state")
		if h.Plain != nil {
			if status := h.Plain(); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		if h.Reported[id] == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(h.Reported[id]))
		return
	}
	if r.URL.Path != "/api/websocket" || r.URL.RawQuery != "" {
		h.T.Error("unexpected URL")
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		h.T.Error(err)
		return
	}
	defer func() { _ = c.CloseNow() }()
	h.Sessions.Add(1)
	ctx := r.Context()
	send := func(raw string) { _ = c.Write(ctx, websocket.MessageText, []byte(raw)) }
	reply := func(id int, result string) {
		data, _ := json.Marshal(id)
		send(`{"id":` + string(data) + `,"type":"result","success":true,"result":` + result + `}`)
	}
	send(`{"type":"auth_required"}`)
	for {
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg map[string]any
		if json.Unmarshal(raw, &msg) != nil {
			h.T.Error("invalid frame")
			return
		}
		kind, _ := msg["type"].(string)
		number, _ := msg["id"].(float64)
		id := int(number)
		h.record(kind)
		if kind == "subscribe_entities" || kind == "history/history_during_period" {
			list, _ := msg["entity_ids"].([]any)
			if len(list) == 0 && (!h.Whole || kind != "subscribe_entities") {
				h.T.Error("asked for every device")
			}
			for _, v := range list {
				if s, _ := v.(string); !slices.Contains(h.Allowed, s) {
					h.T.Error("asked for a private device", v)
				}
			}
		}
		if h.Answer != nil {
			if result, code := h.Answer(kind, msg); code != "" {
				data, _ := json.Marshal(id)
				send(`{"id":` + string(data) + `,"type":"result","success":false,"error":{"code":"` + code + `"}}`)
				continue
			} else if result != "" {
				reply(id, result)
				continue
			}
		}
		switch kind {
		case "auth":
			if msg["access_token"] != Token {
				send(`{"type":"auth_invalid"}`)
				return
			}
			send(`{"type":"auth_ok"}`)
		case "auth/current_user":
			admin := "false"
			if h.Admin {
				admin = "true"
			}
			reply(id, `{"id":"owner","is_admin":`+admin+`}`)
		case "config/entity_registry/list_for_display":
			reply(id, `{"entity_categories":{"0":"config","1":"diagnostic"},"entities":[{"ei":"sensor.signal","ec":1,"di":"d1"},{"ei":"light.desk","di":"d1"}]}`)
		case "config/entity_registry/list":
			reply(id, `[{"entity_id":"sensor.signal","entity_category":"diagnostic","device_id":"d1"},{"entity_id":"light.desk","device_id":"d1"}]`)
		case "subscribe_events":
			data, _ := json.Marshal(id)
			event, _ := msg["event_type"].(string)
			h.subscribed(event, func(event string) { send(`{"id":` + string(data) + `,"type":"event","event":` + event + `}`) })
			reply(id, `null`)
		case "config/area_registry/list":
			reply(id, `[{"area_id":"study","name":"Study"}]`)
		case "config/device_registry/list":
			reply(id, `[{"id":"d1","area_id":"study"}]`)
		case "get_services":
			reply(id, `{"light":{"turn_on":{"target":{"entity":{}},"fields":{"brightness_pct":{}}},"turn_off":{"target":{}},"reload":{"fields":{}}},"lock":{"unlock":{"target":{}}}}`)
		case "get_states":
			reply(id, `[{"entity_id":"light.desk","state":"off","attributes":{"friendly_name":"Desk lamp"}},{"entity_id":"camera.bed","state":"idle","attributes":{}}]`)
		case "subscribe_entities":
			reply(id, `null`)
			number, _ := json.Marshal(id)
			h.subscribed("", func(event string) { send(`{"id":` + string(number) + `,"type":"event","event":` + event + `}`) })
			var added []string
			// Home Assistant should filter. Send everything to prove we do too.
			for _, name := range slices.Sorted(func(yield func(string) bool) {
				for k := range h.States {
					if !yield(k) {
						return
					}
				}
			}) {
				added = append(added, `"`+name+`":`+h.States[name])
			}
			data, _ := json.Marshal(id)
			send(`{"id":` + string(data) + `,"type":"event","event":{"a":{` + strings.Join(added, ",") + `}}}`)
			if h.Live != nil {
				h.Live(ctx, func(event string) { send(`{"id":` + string(data) + `,"type":"event","event":` + event + `}`) }, id)
			}
		case "history/history_during_period":
			if h.History == "" {
				data, _ := json.Marshal(id)
				send(`{"id":` + string(data) + `,"type":"result","success":false,"error":{"code":"unknown_command"}}`)
				continue
			}
			reply(id, h.History)
		case "call_service":
			h.Call(ctx, c, id, msg)
		default:
			h.T.Error("unexpected command", kind)
		}
	}
}
