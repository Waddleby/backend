package home

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"slices"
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

func TestConfig(t *testing.T) {
	ok := Config{URL: "https://ha.example.org", Token: hometest.Token, Visible: []string{"light.a", "lock.b"}, Controls: []string{"light.a"}}
	if _, err := New(ok); err != nil {
		t.Fatal(err)
	}
	ok.URL = "https://ha.example.org/api/mcp"
	if c, err := New(ok); err != nil || c.endpoint != "wss://ha.example.org/api/websocket" {
		t.Fatal("existing accounts must keep working", err)
	}
	for name, edit := range map[string]func(*Config){
		"plain http":        func(c *Config) { c.URL = "http://ha.example.org" },
		"credentials":       func(c *Config) { c.URL = "https://me@ha.example.org" },
		"query":             func(c *Config) { c.URL = "https://ha.example.org/?token=x" },
		"other path":        func(c *Config) { c.URL = "https://ha.example.org/other" },
		"no token":          func(c *Config) { c.Token = "" },
		"pattern":           func(c *Config) { c.Visible = []string{"light.*"} },
		"everything":        func(c *Config) { c.Visible = []string{"*"} },
		"duplicate":         func(c *Config) { c.Visible = []string{"light.a", "light.a"} },
		"control not shown": func(c *Config) { c.Controls = []string{"light.other"} },
	} {
		cfg := ok
		edit(&cfg)
		if _, err := New(cfg); err == nil {
			t.Error("accepted", name)
		}
	}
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
		if !call.Account.Valid() || len(call.Account.Operations) != 0 || call.Account.ID != ID {
			t.Error("invalid account", call.Account)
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
	run := func(history string) (edges []connector.WatchEdge, gaps []string, covered []time.Time, events map[string]connector.Observation) {
		events = map[string]connector.Observation{}
		h := &hometest.House{T: t, History: history, States: map[string]string{
			"binary_sensor.leak": `{"s":"off","a":{"device_class":"moisture"},"lc":` + at(20) + `}`,
			"binary_sensor.door": `{"s":"on","a":{"device_class":"door"},"lc":` + at(5) + `}`,
		}}
		c := connect(h, Config{Visible: []string{"binary_sensor.leak", "binary_sensor.door"}, Cursor: now.Add(-time.Hour)})
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		var mu sync.Mutex
		if err := c.Run(ctx, func(_ context.Context, call connector.Call) (connector.Result, error) {
			mu.Lock()
			defer mu.Unlock()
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
	edges, gaps, covered, events := run(`{` + leak + `,"binary_sensor.door":[{"s":"off","lu":` + at(60) + `}]}`)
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
	if _, gaps, covered, _ = run(`{` + leak + `}`); gaps[0] != "reconnect" || !covered[0].IsZero() {
		t.Fatal("hid a gap", gaps)
	}
}

// The live change and its copy from history must share an ID.
func TestHistoryRepeatsTheLiveID(t *testing.T) {
	live := states{"binary_sensor.leak": {value: "off", class: "moisture", version: "1000.5"}}
	var first observation
	var d delta
	if err := json.Unmarshal([]byte(`{"c":{"binary_sensor.leak":{"+":{"s":"on","lc":2000.123456}}}}`), &d); err != nil {
		t.Fatal(err)
	}
	live.apply(map[string]bool{"binary_sensor.leak": true}, d, func(o observation) { first = o })
	next := state{value: "off", class: "moisture"}
	old := next
	next.merge(change{State: "on", Updated: 2000.123456}, nil)
	again, ok := transition("binary_sensor.leak", old, next)
	if !ok || first.item.ID == "" || first.item.ID != again.item.ID {
		t.Fatal("a reconnect would repeat the alert", first.item.ID, again.item.ID)
	}
}

func TestCursorWaitsForDelivery(t *testing.T) {
	now := time.Now()
	p := progress{at: now.Add(-time.Hour)}
	if got := p.advance(now); !got.Equal(now.Add(-skew)) {
		t.Fatal(got)
	}
	p = progress{at: now.Add(-7 * time.Hour)}
	reading := observation{at: now.Add(-5 * time.Hour), entity: "sensor.freezer", telemetry: true, item: connector.Observation{ID: "a", At: now.Add(-5 * time.Hour)}}
	p.batch.add(reading, now)
	if got := p.advance(now); !got.Before(reading.at) || got.Before(reading.at.Add(-time.Minute)) {
		t.Fatal("a restart would lose the grouped reading", got)
	}
	p.batch.pending = nil
	p.urgent = []connector.Event{{Items: []connector.Observation{{At: now.Add(-3 * time.Hour)}}}}
	if got := p.advance(now); !got.Before(now.Add(-3 * time.Hour)) {
		t.Fatal("a restart would lose the alarm", got)
	}
	before := p.at
	p.urgent = []connector.Event{{Items: []connector.Observation{{At: now.Add(-9 * time.Hour)}}}}
	if got := p.advance(now); !got.Equal(before) {
		t.Fatal("cursor moved back", got)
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
		done <- c.Run(ctx, func(context.Context, connector.Call) (connector.Result, error) {
			once.Do(func() { close(ready) })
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

func TestHistoryAnswer(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	h := &hometest.House{T: t, States: map[string]string{"binary_sensor.door": `{"s":"off","lc":` + seconds(now.Add(-time.Hour)) + `}`},
		History: `{"binary_sensor.door":[{"s":"off","lu":` + seconds(now.Add(-48*time.Hour)) + `},{"s":"on","lu":` + seconds(now.Add(-2*time.Hour)) + `},{"s":"off","lu":` + seconds(now.Add(-time.Hour)) + `}]}`}
	c := connect(h, Config{Visible: []string{"binary_sensor.door"}})
	from := now.Add(-24 * time.Hour)
	out, err := c.History(t.Context(), "binary_sensor.door", from, now)
	if err != nil || out.Changes != 2 || len(out.Points) != 3 || !out.Points[0].At.Equal(from) || out.Points[1].State != "on" {
		t.Fatal(out, err)
	}
	for _, bad := range []struct {
		device   string
		from, to time.Time
	}{{"camera.bed", from, now}, {"binary_sensor.door", now, from}, {"binary_sensor.door", now.Add(-60 * 24 * time.Hour), now}, {"binary_sensor.door", time.Time{}, now}} {
		if _, err := c.History(t.Context(), bad.device, bad.from, bad.to); err == nil {
			t.Error("accepted", bad)
		}
	}
	// 20 degrees most of the day with a short dense spike.
	answer := History{Unit: "°C", From: from, To: now}
	rows := []change{{State: "20", Updated: float64(from.Unix())}}
	spike := from.Add(12 * time.Hour)
	for i := range 200 {
		rows = append(rows, change{State: "30", Updated: float64(spike.Add(time.Duration(i) * time.Second).Unix())})
	}
	rows = append(rows, change{State: "20", Updated: float64(spike.Add(5 * time.Minute).Unix())})
	answer = answer.fill(rows)
	if len(answer.Points) != 0 || len(answer.Buckets) != 48 {
		t.Fatal(answer)
	}
	b := answer.Buckets[24]
	if b.High != 30 || b.Low != 20 || b.Average > 22 || answer.Buckets[0].Average != 20 || answer.Buckets[47].Average != 20 {
		t.Fatal("dense readings distort the average", b)
	}
	if data, err := answer.JSON(); err != nil || len(data) > 8000 {
		t.Fatal(len(data), err)
	}
}

func TestChoices(t *testing.T) {
	h := &hometest.House{T: t}
	c := connect(h, Config{})
	list, err := c.Choices(t.Context())
	if err != nil || len(list) != 2 || list[0].Name != "Desk lamp" || list[0].Area != "Study" || !list[0].Actions || list[1].ID != "camera.bed" || list[1].Actions {
		t.Fatal(list, err)
	}
	if h.Count("subscribe_entities") != 0 {
		t.Fatal("listing devices must not follow them")
	}
}

func TestReportsOnlyForSilentSensorWatches(t *testing.T) {
	h := &hometest.House{T: t, Reported: map[string]string{
		"sensor.meter": `{"entity_id":"sensor.meter","state":"4","last_reported":"2026-12-22T10:00:00+00:00"}`,
		"sensor.old":   `{"entity_id":"sensor.old","state":"4"}`,
	}}
	c := connect(h, Config{Visible: []string{"sensor.meter", "sensor.old", "sensor.gone", "light.desk"}})
	w := watchBuffer{predicates: map[string][]string{"sensor.meter": {"sensor.meter stale 20m"}, "sensor.old": {"sensor.old stale 1h"}, "sensor.gone": {"sensor.gone stale 1h"}, "light.desk": {"light.desk = on"}, "camera.bed": {"camera.bed stale 1h"}}}
	devices := w.silent()
	if slices.Contains(devices, "light.desk") {
		t.Fatal("asked about an ordinary watch", devices)
	}
	got := c.reports(t.Context(), devices)
	if at, ok := got["sensor.meter"]; !ok || !at.Equal(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
	if at, ok := got["sensor.old"]; !ok || !at.IsZero() {
		t.Fatal("hid an unknown report time", got)
	}
	if _, ok := got["sensor.gone"]; ok || len(got) != 2 {
		t.Fatal("a failed request looks like a silent sensor", got)
	}
}

func TestRemovedAttributes(t *testing.T) {
	m := states{"light.desk": {value: "on", brightness: 50, unit: "x", version: "1"}}
	var d delta
	if err := json.Unmarshal([]byte(`{"c":{"light.desk":{"+":{"lu":2},"-":{"a":["brightness","unit_of_measurement"]}}}}`), &d); err != nil {
		t.Fatal(err)
	}
	m.apply(map[string]bool{"light.desk": true}, d, nil)
	if s := m["light.desk"]; s.brightness != 0 || s.unit != "" {
		t.Fatal("kept a removed value", s)
	}
}
