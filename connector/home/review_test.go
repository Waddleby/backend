package home

import (
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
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
