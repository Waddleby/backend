package home

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home/hometest"
)

// Home Assistant puts whole states, rendered templates and error texts into a
// recorded run. None of it may describe a device the owner does not share.
func TestTraceResultsStayInsideTheSelection(t *testing.T) {
	f := newFlat()
	const head = `"state":"stopped","script_execution":"error","timestamp":{"start":"2026-12-01T10:00:00+00:00","finish":"2026-12-01T10:00:09+00:00"},"domain":"automation","error":"In 'numeric_state' condition: entity camera.bed state 'SECRET-run' cannot be processed as a number","trigger":"Samsung turn on trigger for SECRET-bedroom"`
	step := func(path, second, rest string) string {
		return `"` + path + `":[{"path":"` + path + `","timestamp":"2026-12-01T10:00:0` + second + `+00:00",` + rest + `}]`
	}
	f.answers["trace/list"] = `[{"run_id":"r1","item_id":"a1",` + head + `}]`
	f.answers["trace/get"] = `{"run_id":"r1","item_id":"a1",` + head + `,"trace":{` + strings.Join([]string{
		step("condition/0", "1", `"result":{"result":true,"state":"SECRET-armed_away","wanted_state":"SECRET-armed_away"}`),
		step("condition/1", "2", `"result":{"result":true,"state":"on","wanted_state":"on"}`),
		step("condition/2", "2", `"error":"In 'numeric_state' condition: entity camera.bed state 'SECRET-value' cannot be processed as a number"`),
		step("condition/3", "2", `"result":{"result":false,"message":"value 'SECRET-template' is non-numeric and treated as False"},"template_errors":["SECRET-templates"]`),
		step("condition/4", "2", `"result":{"result":false,"state":"SECRET-indirect","wanted_state":"on"}`),
		step("action/0", "3", `"result":{"wait":{"completed":true,"remaining":null,"trigger":{"entity_id":"camera.bed","to_state":{"state":"SECRET-home","attributes":{"latitude":47.3769,"longitude":8.5417,"friendly_name":"SECRET-tracker"}}}}}`),
		step("action/1", "4", `"result":{"params":{"domain":"notify","service":"phone","service_data":{"message":"SECRET-is home","title":"Fixed title"},"target":{}},"running_script":false}`),
		step("action/2", "5", `"result":{"delay":47.3769,"done":true}`),
		step("action/3", "6", `"result":{"delay":5,"done":true}`),
		step("action/4", "7", `"result":{"event":"x","event_data":{"where":"SECRET-event"}}`),
		step("action/6", "8", `"error":"Error in script: SECRET-inner is unreachable"`),
		step("action/5", "8", `"result":{"params":{"domain":"light","service":"turn_on","service_data":{"brightness_pct":40},"target":{"entity_id":["light.desk"]}}},"error":"light.desk is broken"`),
	}, ",") + `},
 "config":{"conditions":[
  {"condition":"state","entity_id":"camera.bed","state":"SECRET-expected"},
  {"condition":"state","entity_id":"light.desk","state":"on"},
  {"condition":"numeric_state","entity_id":"camera.bed","above":1},
  {"condition":"numeric_state","entity_id":"light.desk","above":1,"value_template":"{{ states.camera.bed.state }}"},
  {"condition":"state","entity_id":"light.desk","state":"on","for":"{{ x }}"}],
 "actions":[
  {"wait_for_trigger":[{"trigger":"state","entity_id":"camera.bed"}]},
  {"action":"notify.phone","data":{"message":"{{ states('camera.bed') }} is home","title":"Fixed title"}},
  {"delay":"{{ states('camera.bed') }}"},
  {"delay":5},
  {"event":"x","event_data":{"where":"{{ x }}"}},
  {"action":"light.turn_on","target":{"entity_id":"light.desk"},"data":{"brightness_pct":40}},
  {"action":"script.night","data":{"lamp":"light.desk"}}]}}`
	c, _ := connectFlat(t, f, true, everything)
	list, err := c.Read(t.Context(), agenttools.HomeTraces, `{}`, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Read(t.Context(), agenttools.HomeTrace, `{"automation":"automation.evening","run":"r1"}`, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"SECRET", "47.3769", "8.5417", "camera.bed", "bed.state"} {
		if strings.Contains(out, leak) || strings.Contains(list, leak) {
			t.Error("leaked", leak)
		}
	}
	// What the owner shares still explains the run.
	for _, want := range []string{`\"state\":\"on\"`, `\"wanted_state\":\"on\"`, `\"delay\":5`, "Fixed title", `\"brightness_pct\":40`, "light.desk is broken", `\"result\":false`} {
		if !strings.Contains(out, want) {
			t.Error("lost", want)
		}
	}
	if t.Failed() {
		t.Log(list, "\n", out)
	}
}

const flatOutlet = `{"entity_id":"switch.outlet","name":null,"original_name":"Outlet","area_id":null,"device_id":"d3","platform":"demo","unique_id":"9"},`

// Parts of a device without their own area move with it.
func TestMovingADeviceShowsItsParts(t *testing.T) {
	start := func() (*flat, *Client) {
		f := newFlat()
		f.answers["config/entity_registry/list"] = `[` + flatOutlet + flatEntities[1:]
		f.after["config/device_registry/update"] = map[string]string{"config/device_registry/list": strings.Replace(flatDevices, `"area_id":"study"`, `"area_id":"hall"`, 1)}
		c, _ := connectFlat(t, f, true, everything)
		return f, c
	}
	const args = `{"target":"d1","area":"hall"}`
	f, c := start()
	change, err := c.Prepare(t.Context(), agenttools.HomeAssignArea, args)
	if err != nil {
		t.Fatal(err)
	}
	card := compact(change.Fields, 4000)
	for _, want := range []string{"Desk outlet (not shared)", "switch.outlet (not shared)"} {
		if !strings.Contains(card, want) {
			t.Error("the approval hides", want, card)
		}
	}
	for name, edit := range map[string]func(*flat){
		"a new part": func(f *flat) {
			f.set("config/device_registry/list", strings.TrimSuffix(flatDevices, "]")+`,{"id":"d4","name":"Desk fan","area_id":null,"parent_device_id":"d1"}]`)
		},
		"a new entity of a part": func(f *flat) {
			f.set("config/entity_registry/list", `[`+strings.Replace(flatOutlet, "switch.outlet", "switch.outlet_2", 1)+flatOutlet+flatEntities[1:])
		},
	} {
		f, c := start()
		edit(f)
		if r := c.Apply(t.Context(), agenttools.HomeAssignArea, args, change.State, yes); r.Reason != "changed" || len(f.sent) != 0 {
			t.Error("moved", name, "without showing it", r)
		}
	}
	if r := c.Apply(t.Context(), agenttools.HomeAssignArea, args, change.State, yes); r.Reason != "verified" || len(f.sent) != 1 {
		t.Fatal(r)
	}
}

// An approval may shorten a list, but never the part Pip does not know.
func TestApprovalNamesEveryPrivateEntry(t *testing.T) {
	f := newFlat()
	c, _ := connectFlat(t, f, true, everything)
	entities := []string{}
	for i := range 60 {
		id := fmt.Sprintf("light.a%02d", i)
		c.visible[id] = true
		entities = append(entities, `{"entity_id":"`+id+`","area_id":"study","platform":"demo","unique_id":"s`+id+`"}`)
	}
	for i := range 50 {
		id := fmt.Sprintf("light.z%02d", i)
		entities = append(entities, `{"entity_id":"`+id+`","area_id":"study","platform":"demo","unique_id":"p`+id+`"}`)
	}
	f.set("config/entity_registry/list", `[`+strings.Join(entities, ",")+`]`)
	change, err := c.Prepare(t.Context(), agenttools.HomeDeleteArea, `{"area":"study"}`)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(change.Fields, func(f field) bool { return strings.HasPrefix(f.Label, "Entities") })
	text := change.Fields[i].Value
	for n := range 50 {
		if !strings.Contains(text, fmt.Sprintf("light.z%02d (not shared)", n)) {
			t.Fatal("hides a private entity", n, text)
		}
	}
	// What nobody could review is refused.
	for i := range 900 {
		entities = append(entities, fmt.Sprintf(`{"entity_id":"sensor.private_and_quite_long_name_%d","area_id":"study","platform":"demo","unique_id":"q%d"}`, i, i))
	}
	f.set("config/entity_registry/list", `[`+strings.Join(entities, ",")+`]`)
	if _, err := c.Prepare(t.Context(), agenttools.HomeDeleteArea, `{"area":"study"}`); !errors.Is(err, agenttools.ErrHomeLarge) {
		t.Fatal("asked for approval of something nobody can review", err)
	}
	if !strings.Contains(text, "50 of 110 not shared") || strings.Index(text, "light.a00") < strings.Index(text, "light.z49") {
		t.Fatal("wrong order or total", text)
	}
}

func TestRenameShowsAndChecksWhatItLists(t *testing.T) {
	const args = `{"device":"d1","name":"Bench"}`
	for name, edit := range map[string]func(*flat){
		"another entity": func(f *flat) {
			f.set("config/entity_registry/list", `[`+strings.Replace(flatOutlet, `"d3"`, `"d1"`, 1)+flatEntities[1:])
		},
		"another area name": func(f *flat) { f.set("config/area_registry/list", strings.Replace(flatAreas, "Study", "Office", 1)) },
	} {
		f := newFlat()
		f.after["config/device_registry/update"] = nil
		c, _ := connectFlat(t, f, true, everything)
		change, err := c.Prepare(t.Context(), agenttools.HomeRenameDevice, args)
		if err != nil {
			t.Fatal(err)
		}
		edit(f)
		if r := c.Apply(t.Context(), agenttools.HomeRenameDevice, args, change.State, yes); r.Reason != "changed" || len(f.sent) != 0 {
			t.Error("ran although the approval showed something else:", name, r)
		}
	}
}

func TestScrubPasswordForms(t *testing.T) {
	r := scrubber{}
	for in, want := range map[string]string{
		`login password=b'hunter2' failed`: `login password=[redacted] failed`,
		`user=bob pass=hunter2 host=x`:     `user=bob pass=[redacted] host=x`,
		`mqtt_pass: hunter2`:               `mqtt_pass: [redacted]`,
		`passcode: 4711`:                   `passcode: [redacted]`,
		`{'pass': 'a b'}`:                  `{'pass': [redacted]}`,
		`bypass: on, compass: north`:       `bypass: on, compass: north`,
	} {
		if got := r.text(in, 200); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if got := compact(r.value(map[string]any{"passcode": "x1", "wifi_pass": "x2", "bypass": "x3"}, 50), 200); strings.Contains(got, "x1") || strings.Contains(got, "x2") || !strings.Contains(got, "x3") {
		t.Error(got)
	}
}

func updateHome(t *testing.T, features, installed string) (*flat, *Client) {
	t.Helper()
	f, c, _ := updateHouse(t, features, installed)
	return f, c
}

func updateHouse(t *testing.T, features, installed string) (*flat, *Client, *hometest.House) {
	t.Helper()
	poll, start, wait := installPoll, installStart, installWait
	installPoll, installStart, installWait = 20*time.Millisecond, 100*time.Millisecond, time.Second
	t.Cleanup(func() { installPoll, installStart, installWait = poll, start, wait })
	state := func(installed string) string {
		return `{"entity_id":"update.app","state":"on","attributes":{"friendly_name":"App","title":"App","installed_version":"` + installed + `","latest_version":"1.0.1","in_progress":false,"supported_features":` + features + `}}`
	}
	f := newFlat()
	f.answers["get_states"] = `[` + state("1.0.0") + `]`
	f.after["call_service"] = nil
	c, h := connectFlat(t, f, true, everything)
	h.Reported = map[string]string{"update.app": state(installed)}
	return f, c, h
}

// Apps and the Supervisor install the newest version, whatever was approved.
func TestUnpinnedUpdateSaysSo(t *testing.T) {
	const args = `{"update":"update.app","version":"1.0.1"}`
	f, c := updateHome(t, "25", "1.0.2")
	change, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(change.Effect, "newest at that moment") {
		t.Error("promises an exact version", change.Effect)
	}
	r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes)
	if r.Reason != "verified" || !strings.Contains(r.Observed, "1.0.2") || !strings.Contains(r.Observed, "1.0.1") {
		t.Error("does not say that a newer version was installed", r)
	}
	if data, _ := f.sent[0]["service_data"].(map[string]any); data["version"] != nil {
		t.Error("sent a version that Home Assistant refuses", data)
	}
	_, c = updateHome(t, "11", "1.0.1")
	if change, err = c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args); err != nil || strings.Contains(change.Effect, "newest at that moment") {
		t.Error("a pinned version is exact", change, err)
	}
}

// The service can end long before the new version shows, or without it.
func TestFinishedInstallKeepsLooking(t *testing.T) {
	const args = `{"update":"update.app","version":"1.0.1"}`
	_, c := updateHome(t, "11", "1.0.0")
	change, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args)
	if err != nil {
		t.Fatal(err)
	}
	if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes); r.Outcome != "completed" || r.Reason != "accepted" || !strings.Contains(r.Observed, "1.0.0") {
		t.Fatal("forgot that Home Assistant finished", r)
	}
}

// Home Assistant can ban an address after repeated failed logins.
func TestRefusedTokenIsNotTriedAgain(t *testing.T) {
	h := &hometest.House{T: t, Admin: true}
	c := connect(h, Config{Visible: []string{"light.desk"}, Controls: []string{"light.desk"}, Access: everything})
	c.cfg.Token = "revoked"
	for range 3 {
		if _, err := c.Read(t.Context(), agenttools.HomeLogs, `{}`, time.UTC); !errors.Is(err, ErrSignIn) {
			t.Fatal(err)
		}
		if _, err := c.Prepare(t.Context(), agenttools.HomeCreateArea, `{"name":"Attic"}`); !errors.Is(err, ErrSignIn) {
			t.Fatal(err)
		}
		if _, err := c.History(t.Context(), "light.desk", time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, ErrSignIn) {
			t.Fatal(err)
		}
		if r := c.Control(t.Context(), `{"device":"light.desk","action":"turn_on"}`, "off", yes); r.Outcome != "failed" {
			t.Fatal(r)
		}
	}
	if n := h.Sessions.Load(); n != 1 {
		t.Fatal("signed in again with a refused token", n)
	}
}

// A proxy can refuse a plain request while the socket and its token are fine.
// That must not end events, history or control, now or after a reconnect.
func TestPlainRefusalLeavesTheSocketAlone(t *testing.T) {
	retry, every := retryAfter, snapshotEvery
	retryAfter, snapshotEvery = 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { retryAfter, snapshotEvery = retry, every })
	for name, permanent := range map[string]bool{"once": false, "permanent": true} {
		t.Run(name, func(t *testing.T) {
			var refusals atomic.Int32
			drop := make(chan struct{}, 1)
			h := &hometest.House{T: t, States: map[string]string{"sensor.meter": `{"s":"4","lc":1790000000}`, "light.desk": `{"s":"off","lc":1790000000}`},
				History:  `{"sensor.meter":[{"s":"4","lu":1790000000}]}`,
				Reported: map[string]string{"sensor.meter": `{"entity_id":"sensor.meter","last_reported":"2026-12-22T10:00:00+00:00"}`}}
			h.Plain = func() int {
				if refusals.Add(1) == 1 || permanent {
					return 401
				}
				return 0
			}
			h.Live = func(ctx context.Context, send func(string), _ int) {
				select {
				case <-drop:
					send("broken")
				default:
				}
			}
			h.Call = func(ctx context.Context, conn *websocket.Conn, id int, _ map[string]any) {
				_ = conn.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"id":%d,"type":"result","success":true,"result":{}}`, id))
			}
			c := connect(h, Config{Visible: []string{"sensor.meter", "light.desk"}, Controls: []string{"light.desk"}})
			snapshots := make(chan struct{}, 100)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			works := func(when string) {
				t.Helper()
				if _, err := c.History(t.Context(), "sensor.meter", time.Now().Add(-time.Hour), time.Now()); err != nil {
					t.Fatal("history ended", when, err)
				}
				if r := c.Control(t.Context(), `{"device":"light.desk","action":"turn_off"}`, "off", yes); r.Outcome == "failed" {
					t.Fatal("control ended", when, r)
				}
			}
			for range 5 {
				if got := c.reports(t.Context(), []string{"sensor.meter"}); len(got) != 0 {
					t.Fatal("made up a report", got)
				}
			}
			if n := h.Count("GET state"); n != 1 {
				t.Fatal("kept asking although refused", n)
			}
			works("after a refusal")
			before := h.Sessions.Load() // the client below adds its first at once
			drop <- struct{}{}          // breaks the first live session
			go func() {
				done <- c.Run(ctx, func(context.Context, connector.Call) (connector.Result, error) {
					select {
					case snapshots <- struct{}{}:
					default:
					}
					return connector.Result{OK: true}, nil
				})
			}()
			for deadline := time.Now().Add(time.Minute); h.Sessions.Load() < before+2; time.Sleep(10 * time.Millisecond) {
				select {
				case err := <-done:
					t.Fatal("live changes ended for good", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("never reconnected")
				}
			}
			for len(snapshots) > 0 {
				<-snapshots
			}
			select {
			case <-snapshots:
			case <-time.After(time.Minute):
				t.Fatal("no live changes after the reconnect")
			}
			works("after a reconnect")
			c.paused.Add(-int64(plainPause)) // As if the pause had passed.
			if got := c.reports(t.Context(), []string{"sensor.meter"}); (len(got) == 0) != permanent {
				t.Fatal("reports after the pause", got)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Names such as lock.is_unlocked already say the state that a check found.
func TestTraceHidesWhatAStepExpected(t *testing.T) {
	for name, x := range map[string]struct {
		config, result string
		hidden, shown  []string
	}{
		"named condition":     {`{"condition":"lock.is_unlocked","target":{"entity_id":"camera.bed"}}`, `{"result":true}`, []string{"unlocked", "camera.bed"}, []string{`"result\":true`}},
		"named trigger":       {`{"trigger":"lock.unlocked","target":{"entity_id":["light.desk","camera.bed"]}}`, `{"result":true}`, []string{"unlocked", "camera.bed"}, []string{"light.desk"}},
		"area":                {`{"condition":"alarm_control_panel.is_armed_away","target":{"area_id":"bedroom_secret"}}`, `{"result":true,"state":"armed"}`, []string{"armed", "bedroom_secret"}, nil},
		"shared and area":     {`{"condition":"light.is_on","target":{"entity_id":"light.desk","area_id":"bedroom_secret"}}`, `{"result":true,"state":"on"}`, []string{"is_on", "bedroom_secret", `state\"`}, []string{"light.desk"}},
		"floor":               {`{"condition":"light.is_on","target":{"floor_id":"upper_secret"}}`, `{"result":true}`, []string{"is_on", "upper_secret"}, nil},
		"label":               {`{"condition":"light.is_on","target":{"label_id":["kids_secret"]}}`, `{"result":true}`, []string{"is_on", "kids_secret"}, nil},
		"device":              {`{"condition":"light.is_on","target":{"device_id":"dev_secret"}}`, `{"result":true}`, []string{"is_on", "dev_secret"}, nil},
		"area of an action":   {`{"action":"light.turn_on","target":{"area_id":"bedroom_secret"}}`, `{"params":{"domain":"light","service":"turn_on","service_data":{},"target":{"area_id":["bedroom_secret"]}}}`, []string{"bedroom_secret"}, []string{"light.turn_on"}},
		"registry ID":         {`{"condition":"state","entity_id":["light.desk","0123456789abcdef0123456789abcdef"],"state":"SECRET"}`, `{"result":true,"state":"SECRET","wanted_state":"SECRET"}`, []string{"SECRET", "0123456789"}, []string{"light.desk"}},
		"renamed entity":      {`{"condition":"state","entity_id":["light.desk","lock.old_name"],"state":"SECRET"}`, `{"result":true,"state":"SECRET"}`, []string{"SECRET", "old_name"}, nil},
		"mentioned only":      {`{"condition":"state","alias":"light.desk","state":"SECRET"}`, `{"result":true,"state":"SECRET"}`, []string{"SECRET"}, nil},
		"unknown limit":       {`{"condition":"numeric_state","entity_id":"light.desk","above":"0123456789abcdef0123456789abcdef"}`, `{"result":false,"state":4711,"wanted_state_above":4712}`, []string{"4711", "4712"}, nil},
		"renamed helper":      {`{"condition":"state","entity_id":"light.desk","state":"input_select.old_name"}`, `{"result":false,"state":"on","wanted_state":"SECRET"}`, []string{"SECRET", "old_name"}, []string{"light.desk"}},
		"nested helper list":  {`{"condition":"and","conditions":[{"condition":"state","entity_id":"light.desk","state":["on","input_select.old_name"]}]}`, `{"result":false,"state":"on","wanted_state":"SECRET"}`, []string{"SECRET", "old_name"}, []string{`result\":false`}},
		"template by area":    {`{"condition":"template","value_template":"{{ area_entities('bedroom_secret') | select('is_state','on') | list }}"}`, `{"result":true}`, []string{"bedroom_secret"}, []string{"template"}},
		"delay block":         {`{"delay":"{% if is_state('camera.bed','on') %}4711{% else %}5{% endif %}"}`, `{"delay":4711,"done":true}`, []string{"4711"}, []string{"[from a template]"}},
		"nested delay block":  {`{"delay":{"seconds":"{% if x %}4711{% endif %}"}}`, `{"delay":4711,"done":true}`, []string{"4711"}, []string{"[from a template]"}},
		"key from a template": {`{"action":"notify.phone","data":{"title":"Fixed","{{ states('camera.bed') }}":1}}`, `{"params":{"domain":"notify","service":"phone","service_data":{"title":"Fixed","SECRET":1},"target":{}}}`, []string{"SECRET"}, []string{"Fixed", "[from a template]"}},
		"shared":              {`{"condition":"light.is_on","target":{"entity_id":"light.desk"},"options":{"behavior":"any"}}`, `{"result":true,"state":"on"}`, nil, []string{"light.is_on", "light.desk", `state\":\"on`}},
		"shared, limit":       {`{"condition":"numeric_state","entity_id":"sensor.desk_power","above":1.5,"below":"9"}`, `{"result":true,"state":2.5}`, nil, []string{`"above":1.5`, `state\":2.5`}},
		"no device":           {`{"condition":"time","after":"08:00:00","before":"09:00:00"}`, `{"result":false}`, nil, []string{"08:00:00", "time"}},
	} {
		t.Run(name, func(t *testing.T) {
			const head = `"state":"stopped","script_execution":"finished","timestamp":{"start":"2026-12-01T10:00:00+00:00"},"domain":"automation"`
			f := newFlat()
			f.answers["trace/get"] = `{"run_id":"r1","item_id":"a1",` + head + `,"trace":{"action/0":[{"path":"action/0","timestamp":"2026-12-01T10:00:00+00:00","result":` + x.result + `}]},"config":{"actions":[` + x.config + `]}}`
			c, _ := connectFlat(t, f, true, everything)
			out, err := c.Read(t.Context(), agenttools.HomeTrace, `{"automation":"automation.evening","run":"r1"}`, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			steps := out[strings.Index(out, `"steps"`):strings.Index(out, `"note"`)]
			for _, leak := range x.hidden {
				if strings.Contains(steps, leak) {
					t.Error("leaked", leak, steps)
				}
			}
			for _, want := range x.shown {
				if !strings.Contains(steps, want) {
					t.Error("lost", want, steps)
				}
			}
		})
	}
}

// Without an answer from the device nobody knows which version it has.
func TestFinishedInstallWithoutAVersion(t *testing.T) {
	const args = `{"update":"update.app","version":"1.0.1"}`
	for name, reported := range map[string]string{"unavailable": `{"entity_id":"update.app","state":"unavailable","attributes":{"friendly_name":"App"}}`, "gone": "", "refused": "401"} {
		f, c, h := updateHouse(t, "11", "1.0.0")
		h.Reported["update.app"] = reported
		if reported == "401" {
			h.Plain = func() int { return 401 }
		}
		change, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args)
		if err != nil {
			t.Fatal(err)
		}
		if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes); r.Outcome != "completed" || r.Reason != "unreported" || strings.Contains(r.Observed, "1.0.0") {
			t.Error(name, "claims to know the version", r)
		}
		if _, err := c.Read(t.Context(), agenttools.HomeUpdates, `{}`, time.UTC); err != nil {
			t.Error(name, "ended the connection", err)
		}
		_ = f
	}
}
