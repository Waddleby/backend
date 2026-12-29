package home

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home/hometest"
)

func connect(h *hometest.House, cfg Config) *Client {
	h.T.Helper()
	server := httptest.NewServer(h)
	h.T.Cleanup(server.Close)
	cfg.URL, cfg.AllowHTTP, cfg.Token = server.URL, true, hometest.Token
	h.Allowed = cfg.Visible
	c, err := New(cfg)
	if err != nil {
		h.T.Fatal(err)
	}
	return c
}

// Home Assistant answers a missing or empty device list with every device.
func TestNothingPickedConnectsToNothing(t *testing.T) {
	h := &hometest.House{T: t}
	c := connect(h, Config{})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := c.Run(ctx, func(context.Context, connector.Call) (connector.Result, error) {
		t.Error("shared something")
		return connector.Result{OK: true}, nil
	})
	if err != nil || h.Sessions.Load() != 0 {
		t.Fatal("opened a session", err)
	}
	if _, err := c.History(t.Context(), "light.desk", time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, ErrDevice) {
		t.Fatal(err)
	}
	if _, _, err := c.parse(`{"device":"light.desk","action":"turn_on"}`); !errors.Is(err, ErrDevice) {
		t.Fatal(err)
	}
}

func seconds(at time.Time) string {
	data, _ := json.Marshal(float64(at.UnixMilli()) / 1000)
	return string(data)
}

func TestLiveChangesStayInsideTheSelection(t *testing.T) {
	now := time.Now()
	h := &hometest.House{T: t, States: map[string]string{
		"binary_sensor.smoke": `{"s":"off","a":{"device_class":"smoke","friendly_name":"Smoke"},"lc":` + seconds(now.Add(-time.Hour)) + `}`,
		"light.desk":          `{"s":"off","a":{"friendly_name":"Desk lamp"},"lc":` + seconds(now.Add(-time.Hour)) + `}`,
		"camera.bed":          `{"s":"idle","lc":` + seconds(now.Add(-time.Hour)) + `}`,
	}}
	h.Live = func(_ context.Context, send func(string), _ int) {
		send(`{"a":{"lock.front":{"s":"locked","lc":` + seconds(now) + `}},"c":{"camera.bed":{"+":{"s":"recording","lc":` + seconds(now) + `}},"binary_sensor.smoke":{"+":{"s":"on","lc":` + seconds(now) + `}}}}`)
	}
	c := connect(h, Config{Visible: []string{"light.desk", "binary_sensor.smoke"}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var snapshot, alarm atomic.Bool
	err := c.Run(ctx, func(_ context.Context, call connector.Call) (connector.Result, error) {
		if !call.Account.Valid() || call.Account.ID != ID {
			t.Error("invalid account", call.Account)
		}
		if call.Resume {
			return connector.Result{OK: true}, nil
		}
		if e := call.Event; e != nil {
			if len(e.Items) != 1 || e.Items[0].Resource != "binary_sensor.smoke" || !e.Items[0].Critical {
				t.Error("wrong event", e)
			}
			alarm.Store(true)
		} else {
			r := call.Account.Resources
			if len(r) != 2 || r[1].ID != "light.desk" || r[1].Name != "Study Desk lamp" || r[1].Writable || len(r[1].Actions) != 0 {
				t.Error("wrong snapshot", r)
			}
			snapshot.Store(true)
		}
		if snapshot.Load() && alarm.Load() {
			cancel()
		}
		return connector.Result{OK: true}, nil
	})
	if err != nil || !snapshot.Load() || !alarm.Load() {
		t.Fatal("missing snapshot or alarm", err)
	}
}

func TestRefusedTokenStops(t *testing.T) {
	h := &hometest.House{T: t}
	c := connect(h, Config{Visible: []string{"light.desk"}})
	c.cfg.Token = "revoked"
	err := c.Run(t.Context(), func(context.Context, connector.Call) (connector.Result, error) {
		return connector.Result{OK: true}, nil
	})
	if !errors.Is(err, ErrSignIn) || h.Sessions.Load() != 1 {
		t.Fatal("kept trying a refused token", err, h.Sessions.Load())
	}
}

// A water leak came and went, and a door opened, while the gateway was down.
func TestHistoryFillsAGap(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	at := func(minutes int) string { return seconds(now.Add(-time.Duration(minutes) * time.Minute)) }
	every := snapshotEvery
	snapshotEvery = 20 * time.Millisecond
	t.Cleanup(func() { snapshotEvery = every })
	// Stop once the worker has what this case checks and has heard nothing
	// new in a few later snapshots.
	run := func(history string, enough func(edges, events int) bool) (edges []connector.WatchEdge, gaps []string, covered []time.Time, events map[string]connector.Observation) {
		events = map[string]connector.Observation{}
		h := &hometest.House{T: t, History: history, States: map[string]string{
			"binary_sensor.leak": `{"s":"off","a":{"device_class":"moisture"},"lc":` + at(20) + `}`,
			"binary_sensor.door": `{"s":"on","a":{"device_class":"door"},"lc":` + at(5) + `}`,
		}}
		c := connect(h, Config{Visible: []string{"binary_sensor.leak", "binary_sensor.door"}, Cursor: now.Add(-time.Hour)})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		var mu sync.Mutex
		if err := c.Run(ctx, func(_ context.Context, call connector.Call) (connector.Result, error) {
			if call.Resume {
				return connector.Result{OK: true}, nil
			}
			mu.Lock()
			defer mu.Unlock()
			defer func() {
				if len(gaps) > 5 && enough(len(edges), len(events)) {
					cancel()
				}
			}()
			if call.Event != nil {
				for _, o := range call.Event.Items {
					events[o.Resource] = o
				}
				return connector.Result{OK: true}, nil
			}
			edges = append(edges, call.Edges...)
			gaps = append(gaps, call.Gap)
			covered = append(covered, call.Covered)
			return connector.Result{OK: true, Watched: map[string][]string{"binary_sensor.door": {"binary_sensor.door = on"}}}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if h.Count("history/history_during_period") != 1 {
			t.Error("asked for history", h.Count("history/history_during_period"))
		}
		return edges, gaps, covered, events
	}
	leak := `"binary_sensor.leak":[{"s":"off","lu":` + at(60) + `},{"s":"on","lu":` + at(30) + `},{"s":"off","lu":` + at(20) + `}]`
	edges, gaps, covered, events := run(`{`+leak+`,"binary_sensor.door":[{"s":"off","lu":`+at(60)+`}]}`, func(edges, events int) bool { return edges >= 3 && events > 0 })
	if o := events["binary_sensor.leak"]; !o.Critical || !o.At.Equal(now.Add(-30*time.Minute)) {
		t.Fatal("lost the leak", events)
	}
	// The recorder had not stored the last change yet. The snapshot had it.
	if last := len(edges) - 1; len(edges) != 3 || edges[last].ID != "binary_sensor.door" || edges[last].After != "on" || !edges[last].At.Equal(now.Add(-5*time.Minute)) {
		t.Fatal("lost the watched door", edges)
	}
	if slices.ContainsFunc(gaps, func(g string) bool { return g != "" }) {
		t.Fatal("reported a gap that history covers", gaps)
	}
	if !covered[0].Equal(now.Add(-time.Hour)) {
		t.Fatal("watches cannot continue", covered)
	}
	// Without a record for one device, watches must not assume continuity.
	if _, gaps, covered, _ = run(`{`+leak+`}`, func(int, int) bool { return true }); gaps[0] != "reconnect" || !covered[0].IsZero() {
		t.Fatal("hid a gap", gaps)
	}
	// The door closed and opened again after the last record.
	if _, gaps, covered, _ = run(`{`+leak+`,"binary_sensor.door":[{"s":"on","lu":`+at(60)+`}]}`, func(int, int) bool { return true }); gaps[0] != "reconnect" || !covered[0].IsZero() {
		t.Fatal("hid that the door moved", gaps)
	}
}

// Follow keeps a session open until the test ends.
func follow(t *testing.T, c *Client) {
	t.Helper()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	var once sync.Once
	go func() {
		done <- c.Run(ctx, func(_ context.Context, call connector.Call) (connector.Result, error) {
			if !call.Resume { // that one comes before the live states
				once.Do(func() { close(ready) })
			}
			return connector.Result{OK: true}, nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("never connected")
	}
}

func TestApprovedAction(t *testing.T) {
	at := seconds(time.Now().Add(-time.Hour))
	base := func(call func(context.Context, *websocket.Conn, int, map[string]any)) (*hometest.House, *Client) {
		h := &hometest.House{T: t, Call: call, States: map[string]string{"light.desk": `{"s":"off","lc":` + at + `}`, "lock.front": `{"s":"locked","lc":` + at + `}`}}
		return h, connect(h, Config{Visible: []string{"light.desk", "lock.front"}, Controls: []string{"light.desk"}})
	}
	send := func(ctx context.Context, c *websocket.Conn, raw string) {
		_ = c.Write(ctx, websocket.MessageText, []byte(raw))
	}
	number := func(v int) string { data, _ := json.Marshal(v); return string(data) }
	yes := func() bool { return true }
	const on = `{"device":"light.desk","action":"turn_on","data":"{\"brightness_pct\":50}"}`

	h, c := base(func(ctx context.Context, conn *websocket.Conn, id int, msg map[string]any) {
		target, _ := msg["target"].(map[string]any)
		data, _ := msg["service_data"].(map[string]any)
		if msg["domain"] != "light" || msg["service"] != "turn_on" || len(target) != 1 || target["entity_id"] != "light.desk" || data["brightness_pct"] != 50.0 {
			t.Error("wrong request", msg)
		}
		send(ctx, conn, `{"id":`+number(id)+`,"type":"result","success":true,"result":{"context":{"id":"ours"}}}`)
		send(ctx, conn, `{"id":`+number(id-1)+`,"type":"event","event":{"c":{"light.desk":{"+":{"s":"on","a":{"brightness":128},"lc":`+seconds(time.Now())+`}}}}}`)
	})
	if _, err := c.Propose(on); err == nil {
		t.Fatal("proposed without a live state")
	}
	follow(t, c)
	if d, err := c.Propose(on); err != nil || d.State != "off" {
		t.Fatal(d, err)
	}
	if r := c.Control(t.Context(), on, "off", yes); r.Outcome != "completed" || r.Reason != "verified" || r.Observed != "on (50%)" {
		t.Fatal(r)
	}
	if h.Count("call_service") != 1 || !c.echo.own("ours") {
		t.Fatal("would wake Pip for its own change")
	}

	_, c = base(func(context.Context, *websocket.Conn, int, map[string]any) { t.Error("ran a refused action") })
	follow(t, c)
	for name, raw := range map[string]string{
		"read-only device": `{"device":"lock.front","action":"unlock"}`,
		"private device":   `{"device":"light.bed","action":"turn_on"}`,
		"second target":    `{"device":"light.desk","action":"turn_on","data":"{\"entity_id\":\"lock.front\"}"}`,
		"extra field":      `{"device":"light.desk","action":"turn_on","target":{"area_id":"study"}}`,
		"global action":    `{"device":"light.desk","action":"reload"}`,
		"unknown field":    `{"device":"light.desk","action":"turn_on","data":"{\"flash\":\"long\"}"}`,
	} {
		if _, err := c.Propose(raw); err == nil {
			t.Error("proposed", name)
		}
		if r := c.Control(t.Context(), raw, "off", yes); r.Outcome != "failed" {
			t.Error("ran", name, r)
		}
	}
	if r := c.Control(t.Context(), on, "on", yes); r.Reason != "changed" {
		t.Fatal("ran on a stale approval", r)
	}
	if r := c.Control(t.Context(), on, "off", func() bool { return false }); r.Outcome != "failed" {
		t.Fatal("ran after access was withdrawn", r)
	}

	// The connection drops after sending. Nobody knows whether it worked.
	h, c = base(func(_ context.Context, conn *websocket.Conn, _ int, _ map[string]any) { _ = conn.CloseNow() })
	if r := c.Control(t.Context(), on, "off", yes); r.Outcome != "unknown" || h.Count("call_service") != 1 {
		t.Fatal("retried or guessed an uncertain action", r)
	}
}

func TestCursorWaitsForDelivery(t *testing.T) {
	now := time.Now()
	p := progress{at: now.Add(-7 * time.Hour), urgent: []connector.Event{{Items: []connector.Observation{{At: now.Add(-3 * time.Hour)}}}}}
	if got := p.advance(now); !got.Before(now.Add(-3 * time.Hour)) {
		t.Fatal("a restart would lose the alarm", got)
	}
}

// A door that is opened and shut within the minute that groups its changes.
func TestShortOpeningIsReported(t *testing.T) {
	var b batch
	now := time.Now()
	for i, state := range []string{"on", "off"} {
		at := now.Add(time.Duration(i) * 20 * time.Second)
		b.add(observation{at: at, entity: "binary_sensor.door", class: "door", before: "off", after: state,
			item: connector.Observation{ID: state, Resource: "binary_sensor.door", Version: state, At: at, Text: "The door is " + state + "."}}, at)
	}
	e := b.flush(now.Add(time.Hour))
	if len(e.Items) != 1 || !strings.Contains(e.Items[0].Text, "The door is off."+connector.EarlierChange+"The door is on.") {
		t.Fatal("lost the opening", e.Items)
	}
}
