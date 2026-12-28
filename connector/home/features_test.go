package home

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home/hometest"
)

type field = connector.ApprovalField

var everything = map[string]string{
	agenttools.FeatureStatistics: agenttools.HomeView, agenttools.FeatureTraces: agenttools.HomeView, agenttools.FeatureLogs: agenttools.HomeView,
	agenttools.FeatureRepairs: agenttools.HomeManage, agenttools.FeatureAreas: agenttools.HomeManage, agenttools.FeatureUpdates: agenttools.HomeManage,
}

// A flat answers registry commands and keeps what a change did.
type flat struct {
	mu      sync.Mutex
	answers map[string]string
	refuse  map[string]string
	// after replaces answers once a command ran.
	after map[string]map[string]string
	sent  []map[string]any
}

func (f *flat) set(kind, answer string) { f.mu.Lock(); f.answers[kind] = answer; f.mu.Unlock() }
func (f *flat) answer(kind string, msg map[string]any) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if code := f.refuse[kind]; code != "" {
		return "", code
	}
	if after, ok := f.after[kind]; ok {
		f.sent = append(f.sent, msg)
		maps.Copy(f.answers, after)
		return `null`, ""
	}
	return f.answers[kind], ""
}

const (
	flatEntities = `[{"entity_id":"light.desk","name":null,"original_name":"Lamp","area_id":null,"device_id":"d1","platform":"demo","unique_id":"1"},
 {"entity_id":"sensor.desk_power","name":null,"original_name":null,"area_id":null,"device_id":"d1","platform":"demo","unique_id":"2"},
 {"entity_id":"camera.bed","name":"Bed camera","original_name":null,"area_id":"study","device_id":"d2","platform":"demo","unique_id":"3"},
 {"entity_id":"automation.evening","name":null,"original_name":"Evening","area_id":null,"device_id":null,"platform":"automation","unique_id":"a1"},
 {"entity_id":"automation.private","name":null,"original_name":"Private","area_id":null,"device_id":null,"platform":"automation","unique_id":"a2"}]`
	flatDevices = `[{"id":"d1","name":"Desk","name_by_user":null,"area_id":"study"},{"id":"d2","name":"Bedroom camera","name_by_user":null,"area_id":null},{"id":"d3","name":"Desk outlet","name_by_user":null,"area_id":null,"parent_device_id":"d1"}]`
	flatAreas   = `[{"area_id":"study","name":"Study"},{"area_id":"hall","name":"Hall"}]`
	flatStates  = `[{"entity_id":"light.desk","state":"on","attributes":{}},{"entity_id":"camera.bed","state":"idle","attributes":{}}]`
)

func newFlat() *flat {
	return &flat{refuse: map[string]string{}, after: map[string]map[string]string{}, answers: map[string]string{
		"config/entity_registry/list": flatEntities, "config/device_registry/list": flatDevices, "config/area_registry/list": flatAreas, "get_states": flatStates,
		"search/related": `{"automation":["automation.evening","automation.private"]}`,
	}}
}

func connectFlat(t *testing.T, f *flat, admin bool, access map[string]string) (*Client, *hometest.House) {
	t.Helper()
	h := &hometest.House{T: t, Admin: admin, Answer: f.answer}
	return connect(h, Config{Visible: []string{"light.desk", "sensor.desk_power", "automation.evening"}, Access: access}), h
}

func yes() bool { return true }

func TestScrub(t *testing.T) {
	r := scrubber{known: map[string]bool{"camera.bed": true, "light.desk": true}, visible: map[string]bool{"light.desk": true}}
	for name, c := range map[string]struct {
		in, want string
	}{
		"password":    {`Login failed password=hunter2, retry`, `Login failed password=[redacted], retry`},
		"python dict": {`{'api_key': 'a b c', 'room': 'Study'}`, `{'api_key': [redacted], 'room': 'Study'}`},
		"nested json": {`{"data":"{\"access_token\":\"abc\"}"}`, `{"data":"{\"access_token\":[redacted]}"}`},
		"address":     {`GET http://bob:pw@cam.local/x?auth=abc&n=1`, `GET http://[redacted]@cam.local/x?auth=[redacted]&n=1`},
		"bearer":      {`header Bearer abc.def-123`, `header Bearer [redacted]`},
		"jwt":         {`got eyJhbGciOiJIUzI1NiJ9.eyJpc3MiOiIxIn0.s5_c`, `got [redacted]`},
		"key block":   {"a -----BEGIN PRIVATE KEY-----\nMIIabc\n-----END PRIVATE KEY----- b", "a [redacted] b"},
		"long key":    {`device 8f0732e89b7cc1d92620f91d481d8b0a gone`, `device [redacted] gone`},
		"mail":        {`user lea@studio.example`, `user [redacted]`},
		"alarm code":  {`{'code': '1234', 'mode': 'away'}`, `{'code': [redacted], 'mode': 'away'}`},
		"hidden":      {`camera.bed and light.desk called light.turn_on`, `[device not shared] and light.desk called light.turn_on`},
		"plain":       {`Status code: 500 in homeassistant/components/generic_thermostat/climate.py line 12`, `Status code: 500 in homeassistant/components/generic_thermostat/climate.py line 12`},
		"long name":   {`sensor.living_room_temperature_and_humidity_2`, `sensor.living_room_temperature_and_humidity_2`},
	} {
		if got := r.text(c.in, 1000); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	got := compact(r.value(map[string]any{"code": 1234.0, "user": "x", "camera.bed": []any{"camera.bed"}}, 100), 1000)
	if got != `{"[device not shared]":["[device not shared]"],"code":"[redacted]","user":"x"}` {
		t.Fatal(got)
	}
	if got := r.text(strings.Repeat("ü", 5000), 101); len(got) > 110 || !strings.HasSuffix(got, "ü…") {
		t.Fatal("unbounded or broken text", len(got))
	}
}

// Off means off, even if someone calls the client directly.
func TestFeaturesNeedTheOwnersChoice(t *testing.T) {
	if _, err := New(Config{URL: "https://ha.example.org", Token: "x", Access: map[string]string{"logs": "manage"}}); err == nil {
		t.Fatal("accepted an access that does not exist")
	}
	view := map[string]string{}
	for feature := range everything {
		view[feature] = agenttools.HomeView
	}
	off, h := connectFlat(t, newFlat(), true, nil)
	reads, _ := connectFlat(t, newFlat(), true, view)
	for _, tool := range agenttools.HomeTools {
		if tool.Feature == "" {
			continue
		}
		if tool.Read {
			if _, err := off.Read(t.Context(), tool.Name, `{}`, time.UTC); !errors.Is(err, ErrDevice) {
				t.Error(tool.Name, "answered while off", err)
			}
			continue
		}
		for _, c := range []*Client{off, reads} {
			if _, err := c.Prepare(t.Context(), tool.Name, `{}`); !errors.Is(err, ErrDevice) {
				t.Error(tool.Name, "prepared without permission", err)
			}
			if r := c.Apply(t.Context(), tool.Name, `{}`, "x", yes); r.Outcome != "failed" {
				t.Error(tool.Name, "ran without permission", r)
			}
		}
	}
	if h.Sessions.Load() != 0 {
		t.Fatal("asked Home Assistant although everything is off")
	}
}

func TestFeaturesWithoutAdministratorRights(t *testing.T) {
	f := newFlat()
	f.answers["get_states"] = `[{"entity_id":"update.core","state":"on","attributes":{"installed_version":"1","latest_version":"2","supported_features":31}}]`
	f.answers["recorder/list_statistic_ids"], f.answers["repairs/list_issues"] = `[]`, `{"issues":[]}`
	c, h := connectFlat(t, f, false, everything)
	for tool, args := range map[string]string{agenttools.HomeStatistics: `{}`, agenttools.HomeRepairs: `{}`, agenttools.HomeAreas: `{}`, agenttools.HomeUpdates: `{}`, agenttools.HomeReleaseNotes: `{"update":"update.core"}`} {
		if out, err := c.Read(t.Context(), tool, args, time.UTC); err != nil {
			t.Error(tool, "needs no administrator", out, err)
		}
	}
	for tool, args := range map[string]string{agenttools.HomeTraces: `{}`, agenttools.HomeTrace: `{"automation":"automation.evening","run":"x"}`, agenttools.HomeLogs: `{}`} {
		if _, err := c.Read(t.Context(), tool, args, time.UTC); !errors.Is(err, ErrAdmin) {
			t.Error(tool, err)
		}
	}
	for tool, args := range map[string]string{agenttools.HomeCreateArea: `{"name":"Attic"}`, agenttools.HomeInstallUpdate: `{"update":"update.core","version":"2"}`} {
		if _, err := c.Prepare(t.Context(), tool, args); !errors.Is(err, ErrAdmin) {
			t.Error(tool, err)
		}
	}
	for _, kind := range []string{"trace/list", "trace/get", "system_log/list", "update/release_notes", "call_service"} {
		if h.Count(kind) != 0 {
			t.Error("sent a request that can only fail", kind)
		}
	}
	if text := agenttools.HomeFeatureRefusal(ErrAdmin); text["state"] != "unavailable" || !strings.Contains(text["error"], "administrator") {
		t.Error("unclear reason", text)
	}
}

func TestStatistics(t *testing.T) {
	f := newFlat()
	f.answers["recorder/list_statistic_ids"] = `[{"statistic_id":"sensor.desk_power","display_unit_of_measurement":"kWh","mean_type":0,"has_sum":true},{"statistic_id":"sensor.bed","mean_type":1,"has_sum":false},{"statistic_id":"grid:import","mean_type":0,"has_sum":true}]`
	f.answers["recorder/statistics_during_period"] = `{"sensor.desk_power":[{"start":1790000000000,"end":1790003600000,"change":1.25},{"start":1790003600000,"end":1790007200000,"change":0.5}]}`
	c, h := connectFlat(t, f, false, everything)
	out, err := c.Read(t.Context(), agenttools.HomeStatistics, `{}`, time.UTC)
	if err != nil || !strings.Contains(out, "sensor.desk_power") || strings.Contains(out, "sensor.bed") || strings.Contains(out, "grid") {
		t.Fatal(out, err)
	}
	const span = `"from":"2026-09-21T00:00:00Z","to":"2026-09-22T00:00:00Z"`
	out, err = c.Read(t.Context(), agenttools.HomeStatistic, `{"device":"sensor.desk_power",`+span+`}`, time.UTC)
	if err != nil || !strings.Contains(out, `"totalChange":1.75`) || !strings.Contains(out, `"from":"2026-09-21T14:13:20Z","change":1.25`) || !strings.Contains(out, `"period":"hour"`) {
		t.Fatal(out, err)
	}
	before := h.Count("recorder/statistics_during_period")
	for name, args := range map[string]string{
		"private device": `{"device":"sensor.bed",` + span + `}`, "imported": `{"device":"grid:import",` + span + `}`,
		"too many rows": `{"device":"sensor.desk_power","from":"2020-01-01T00:00:00Z","to":"2026-01-01T00:00:00Z","period":"hour"}`,
		"unknown field": `{"device":"sensor.desk_power",` + span + `,"statistic_ids":"sensor.bed"}`,
		"backwards":     `{"device":"sensor.desk_power","from":"2026-09-22T00:00:00Z","to":"2026-09-21T00:00:00Z"}`,
	} {
		if _, err := c.Read(t.Context(), agenttools.HomeStatistic, args, time.UTC); err == nil {
			t.Error("accepted", name)
		}
	}
	if h.Count("recorder/statistics_during_period") != before {
		t.Fatal("asked for something the owner does not share")
	}
}

func TestTracesStayInsideTheSelection(t *testing.T) {
	f := newFlat()
	const head = `"state":"stopped","script_execution":"finished","timestamp":{"start":"2026-12-01T10:00:00+00:00","finish":"2026-12-01T10:00:01+00:00"},"domain":"automation"`
	f.answers["trace/list"] = `[{"run_id":"r1","item_id":"a1","trigger":"state of camera.bed",` + head + `},{"run_id":"r2","item_id":"a2",` + head + `}]`
	f.answers["trace/get"] = `{"run_id":"r1","item_id":"a1",` + head + `,"trace":{
 "action/0":[{"path":"action/0","timestamp":"2026-12-01T10:00:00.5+00:00","result":{"params":{"service_data":{"code":"4711","message":"camera.bed token=abc"}}}}],
 "trigger/0":[{"path":"trigger/0","timestamp":"2026-12-01T10:00:00+00:00","changed_variables":{"trigger":{"entity_id":"camera.bed","from_state":{"state":"idle"},"to_state":{"state":"streaming","attributes":{"access_token":"xyz"}}}}}]},
 "config":{"triggers":[{"trigger":"state","entity_id":"camera.bed"}],"actions":[{"action":"alarm_control_panel.alarm_disarm","target":{"entity_id":"light.desk"},"data":{"code":"4711"}}]}}`
	c, h := connectFlat(t, f, true, everything)
	out, err := c.Read(t.Context(), agenttools.HomeTraces, `{}`, time.UTC)
	if err != nil || !strings.Contains(out, `"run":"r1"`) || strings.Contains(out, "r2") || strings.Contains(out, "camera.bed") {
		t.Fatal(out, err)
	}
	out, err = c.Read(t.Context(), agenttools.HomeTrace, `{"automation":"automation.evening","run":"r1"}`, time.UTC)
	if err != nil || strings.Index(out, "trigger/0") > strings.Index(out, "action/0") || !strings.Contains(out, "alarm_disarm") || !strings.Contains(out, "light.desk") {
		t.Fatal(out, err)
	}
	for _, leak := range []string{"4711", "camera.bed", "abc", "xyz", "streaming"} {
		if strings.Contains(out, leak) {
			t.Error("leaked", leak, out)
		}
	}
	if _, err := c.Read(t.Context(), agenttools.HomeTrace, `{"automation":"automation.private","run":"r2"}`, time.UTC); !errors.Is(err, ErrDevice) || h.Count("trace/get") != 1 {
		t.Fatal("read a private automation", err)
	}
}

func TestLogs(t *testing.T) {
	f := newFlat()
	entry := func(level, message, exception string) string {
		data, _ := json.Marshal(map[string]any{"name": "homeassistant.components.demo", "message": []string{message}, "level": level, "source": []any{"components/demo.py", 3}, "timestamp": 1790000000.5, "first_occurred": 1790000000.5, "exception": exception, "count": 2})
		return string(data)
	}
	f.answers["system_log/list"] = `[` + entry("ERROR", "camera.bed failed password=hunter2", strings.Repeat("frame\n", 1000)+"ValueError: token: abc") + `,` + entry("WARNING", "slow", "") + `]`
	c, _ := connectFlat(t, f, true, everything)
	out, err := c.Read(t.Context(), agenttools.HomeLogs, `{"level":"error"}`, time.UTC)
	if err != nil || strings.Contains(out, "slow") || !strings.Contains(out, "ValueError: token: [redacted]") || strings.Contains(out, "camera.bed") || strings.Contains(out, "hunter2") {
		t.Fatal(out, err)
	}
	// A search must not confirm what the answer hides.
	for _, probe := range []string{"hunter2", "camera.bed"} {
		if out, err := c.Read(t.Context(), agenttools.HomeLogs, `{"search":"`+probe+`"}`, time.UTC); err != nil || !strings.Contains(out, `"entries":[]`) {
			t.Error("a search revealed", probe, out, err)
		}
	}
	many := make([]string, 200)
	for i := range many {
		many[i] = entry("ERROR", strings.Repeat("long text ", 200), "")
	}
	f.set("system_log/list", `[`+strings.Join(many, ",")+`]`)
	if out, err := c.Read(t.Context(), agenttools.HomeLogs, `{}`, time.UTC); err != nil || len(out) > answerLimit+1000 || !strings.Contains(out, `"omitted":`) {
		t.Fatal("unbounded answer", len(out), err)
	}
}

func TestRepairs(t *testing.T) {
	f := newFlat()
	issues := func(ignored string) string {
		return `{"issues":[{"domain":"demo","issue_id":"old_camera.bed","translation_key":"old","translation_placeholders":{"entity":"camera.bed","n":3},"severity":"warning","ignored":` + ignored + `,"is_fixable":true,"created":"2026-12-01T10:00:00+00:00"}]}`
	}
	f.answers["repairs/list_issues"] = issues("false")
	f.answers["frontend/get_translations"] = `{"resources":{"component.demo.issues.old.title":"{entity} is outdated ({n})"}}`
	f.after["repairs/ignore_issue"] = map[string]string{"repairs/list_issues": issues("true")}
	// Home Assistant allows this without administrator rights.
	c, _ := connectFlat(t, f, false, everything)
	out, err := c.Read(t.Context(), agenttools.HomeRepairs, `{}`, time.UTC)
	if err != nil || !strings.Contains(out, "[device not shared] is outdated (3)") || strings.Contains(out, "camera.bed") {
		t.Fatal(out, err)
	}
	id := issue{Domain: "demo", ID: "old_camera.bed"}.handle()
	args := `{"repair":"` + id + `","ignored":"true"}`
	change, err := c.Prepare(t.Context(), agenttools.HomeIgnoreRepair, args)
	if err != nil || !slices.Contains(change.Fields, field{Label: "ID", Value: "old_camera.bed"}) {
		t.Fatal("the owner needs the exact issue", change, err)
	}
	if r := c.Apply(t.Context(), agenttools.HomeIgnoreRepair, args, change.State, yes); r.Reason != "verified" || len(f.sent) != 1 || f.sent[0]["issue_id"] != "old_camera.bed" || f.sent[0]["ignore"] != true {
		t.Fatal(r, f.sent)
	}
	if r := c.Apply(t.Context(), agenttools.HomeIgnoreRepair, args, change.State, yes); r.Outcome != "failed" || len(f.sent) != 1 {
		t.Fatal("ran again", r)
	}
}

func TestAreaChanges(t *testing.T) {
	c, _ := connectFlat(t, newFlat(), true, everything)
	out, err := c.Read(t.Context(), agenttools.HomeAreas, `{}`, time.UTC)
	if err != nil || !strings.Contains(out, `"device":"d1"`) || strings.Contains(out, "camera") || strings.Contains(out, "d2") || !strings.Contains(out, "Hall") {
		t.Fatal("areas show devices that are not shared", out, err)
	}
	for name, bad := range map[string][2]string{
		"private device":   {agenttools.HomeRenameDevice, `{"device":"d2","name":"X"}`},
		"private entity":   {agenttools.HomeAssignArea, `{"target":"camera.bed","area":"hall"}`},
		"main entity":      {agenttools.HomeAssignArea, `{"target":"sensor.desk_power","area":"hall"}`},
		"unknown area":     {agenttools.HomeAssignArea, `{"target":"d1","area":"nowhere"}`},
		"same area":        {agenttools.HomeAssignArea, `{"target":"d1","area":"study"}`},
		"used name":        {agenttools.HomeCreateArea, `{"name":"st udy"}`},
		"hidden character": {agenttools.HomeCreateArea, "{\"name\":\"a\\nb\"}"},
		"name for an ID":   {agenttools.HomeDeleteArea, `{"area":"Study"}`},
		"second target":    {agenttools.HomeDeleteArea, `{"area":"study","device":"d1"}`},
	} {
		if _, err := c.Prepare(t.Context(), bad[0], bad[1]); err == nil {
			t.Error("accepted", name)
		}
	}

	for name, x := range map[string]struct {
		tool, args, kind string
		after            map[string]string
		want             map[string]any
	}{
		"create": {agenttools.HomeCreateArea, `{"name":"Attic"}`, "config/area_registry/create", map[string]string{"config/area_registry/list": `[{"area_id":"attic","name":"Attic"}]`}, map[string]any{"name": "Attic"}},
		"rename": {agenttools.HomeRenameArea, `{"area":"study","name":"Office"}`, "config/area_registry/update", map[string]string{"config/area_registry/list": `[{"area_id":"study","name":"Office"}]`}, map[string]any{"area_id": "study", "name": "Office"}},
		"device": {agenttools.HomeRenameDevice, `{"device":"d1","name":"Bench"}`, "config/device_registry/update", map[string]string{"config/device_registry/list": strings.Replace(flatDevices, `"name_by_user":null`, `"name_by_user":"Bench"`, 1)}, map[string]any{"device_id": "d1", "name_by_user": "Bench"}},
		"move":   {agenttools.HomeAssignArea, `{"target":"d1","area":""}`, "config/device_registry/update", map[string]string{"config/device_registry/list": strings.Replace(flatDevices, `"area_id":"study"`, `"area_id":null`, 1)}, map[string]any{"device_id": "d1", "area_id": nil}},
		"entity": {agenttools.HomeAssignArea, `{"target":"light.desk","area":"hall"}`, "config/entity_registry/update", map[string]string{"config/entity_registry/list": strings.Replace(flatEntities, `"area_id":null`, `"area_id":"hall"`, 1)}, map[string]any{"entity_id": "light.desk", "area_id": "hall"}},
		"delete": {agenttools.HomeDeleteArea, `{"area":"study"}`, "config/area_registry/delete", map[string]string{"config/area_registry/list": `[{"area_id":"hall","name":"Hall"}]`}, map[string]any{"area_id": "study"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlat()
			f.after[x.kind] = x.after
			c, _ := connectFlat(t, f, true, everything)
			change, err := c.Prepare(t.Context(), x.tool, x.args)
			if err != nil {
				t.Fatal(err)
			}
			if x.tool == agenttools.HomeDeleteArea {
				all := compact(change.Fields, 4000)
				for _, part := range []string{"Desk", "Desk outlet", "camera.bed", "automation.private"} {
					if !strings.Contains(all, part) {
						t.Error("the approval hides", part, all)
					}
				}
				if !change.Destructive {
					t.Error("looks harmless")
				}
			}
			for why, permit := range map[string]func() bool{"no permission": func() bool { return false }, "none": nil} {
				if r := c.Apply(t.Context(), x.tool, x.args, change.State, permit); r.Outcome != "failed" {
					t.Error("ran with", why, r)
				}
			}
			if len(f.sent) != 0 {
				t.Fatal("sent without permission")
			}
			if r := c.Apply(t.Context(), x.tool, x.args, change.State, yes); r.Outcome != "completed" || r.Reason != "verified" {
				t.Fatal(r)
			}
			delete(f.sent[0], "id")
			delete(f.sent[0], "type")
			if compact(f.sent[0], 500) != compact(x.want, 500) {
				t.Fatal("sent something else than approved", f.sent[0])
			}
			// The home differs from the approval now.
			if r := c.Apply(t.Context(), x.tool, x.args, change.State, yes); r.Outcome != "failed" || len(f.sent) != 1 {
				t.Fatal("ran against a changed home", r)
			}
		})
	}

	// Another device moved in after the owner looked.
	f := newFlat()
	c, _ = connectFlat(t, f, true, everything)
	change, err := c.Prepare(t.Context(), agenttools.HomeDeleteArea, `{"area":"study"}`)
	if err != nil {
		t.Fatal(err)
	}
	f.set("config/device_registry/list", strings.Replace(flatDevices, `"area_id":null`, `"area_id":"study"`, 1))
	if r := c.Apply(t.Context(), agenttools.HomeDeleteArea, `{"area":"study"}`, change.State, yes); r.Reason != "changed" {
		t.Fatal(r)
	}
	// A command that is accepted but has no effect stays unconfirmed.
	f = newFlat()
	f.after["config/area_registry/create"] = nil
	c, _ = connectFlat(t, f, true, everything)
	change, _ = c.Prepare(t.Context(), agenttools.HomeCreateArea, `{"name":"Attic"}`)
	if r := c.Apply(t.Context(), agenttools.HomeCreateArea, `{"name":"Attic"}`, change.State, yes); r.Outcome != "unknown" {
		t.Fatal(r)
	}
}

func TestInstallUpdate(t *testing.T) {
	state := func(installed, busy string, features string) string {
		return `{"entity_id":"update.core","state":"on","attributes":{"friendly_name":"Core","title":"Home Assistant Core","installed_version":"` + installed + `","latest_version":"2027.1.0","in_progress":` + busy + `,"supported_features":` + features + `}}`
	}
	start := func(features string) (*flat, *Client) {
		f := newFlat()
		f.answers["get_states"] = `[` + state("2026.12.3", "false", features) + `]`
		f.after["call_service"] = nil
		c, h := connectFlat(t, f, true, everything)
		h.Reported = map[string]string{"update.core": state("2027.1.0", "false", features)}
		return f, c
	}
	const args = `{"update":"update.core","version":"2027.1.0"}`
	f, c := start("31")
	change, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args)
	if err != nil || !change.Destructive {
		t.Fatal(change, err)
	}
	for _, want := range []field{{Label: "Installed now", Value: "2026.12.3"}, {Label: "New version", Value: "2027.1.0"}, {Label: "Backup first", Value: "Yes"}} {
		if !slices.Contains(change.Fields, want) {
			t.Error("the approval lacks", want, change.Fields)
		}
	}
	if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes); r.Reason != "verified" {
		t.Fatal(r)
	}
	if got := compact(f.sent[0]["service_data"], 200) + compact(f.sent[0]["target"], 200); got != `{"backup":true,"version":"2027.1.0"}{"entity_id":"update.core"}` {
		t.Fatal(got)
	}
	// Without a backup the approval is another one.
	bare := `{"update":"update.core","version":"2027.1.0","backup":"false"}`
	if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, bare, change.State, yes); r.Reason != "changed" || len(f.sent) != 1 {
		t.Fatal("dropped the approved backup", r)
	}
	f.set("get_states", `[`+strings.Replace(state("2026.12.3", "false", "31"), "2027.1.0", "2027.1.1", 1)+`]`)
	if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes); r.Reason != "changed" || len(f.sent) != 1 {
		t.Fatal("installed another version", r)
	}

	for name, x := range map[string][2]string{"another version": {"31", `{"update":"update.core","version":"2026.11.0"}`}, "no such backup": {"3", `{"update":"update.core","version":"2027.1.0","backup":"true"}`}, "cannot install": {"16", args}, "not an update": {"31", `{"update":"light.desk","version":"2027.1.0"}`}} {
		_, c := start(x[0])
		if _, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, x[1]); err == nil {
			t.Error("accepted", name)
		}
	}
	_, c = start("1")
	if change, err := c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args); err != nil || !slices.ContainsFunc(change.Fields, func(f field) bool { return f.Label == "Backup first" && strings.HasPrefix(f.Value, "No") }) {
		t.Fatal("hides that there is no backup", change, err)
	}
	// A failed installation may have changed something.
	f, c = start("31")
	change, _ = c.Prepare(t.Context(), agenttools.HomeInstallUpdate, args)
	delete(f.after, "call_service")
	f.refuse["call_service"] = "home_assistant_error"
	if r := c.Apply(t.Context(), agenttools.HomeInstallUpdate, args, change.State, yes); r.Outcome != "unknown" {
		t.Fatal(r)
	}
}

// The older action must not get around the setting for updates.
func TestControlCannotInstallUpdates(t *testing.T) {
	h := &hometest.House{T: t}
	c := connect(h, Config{Visible: []string{"update.core"}, Controls: []string{"update.core"}})
	const raw = `{"device":"update.core","action":"install"}`
	if _, err := c.Propose(raw); !errors.Is(err, agenttools.ErrHomeUpdate) {
		t.Fatal(err)
	}
	if r := c.Control(t.Context(), raw, "on", yes); r.Outcome != "failed" || h.Count("call_service") != 0 {
		t.Fatal(r)
	}
	services := catalog{"update": {"install": {Target: []byte(`{}`)}, "skip": {Target: []byte(`{}`)}}}
	if got := services.actions("update.core"); !slices.Equal(got, []string{"skip"}) {
		t.Fatal(got)
	}
}
