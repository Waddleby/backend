package home

import (
	"encoding/json/v2"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// Runs the optional features against a disposable Home Assistant with the demo
// integration. It creates and deletes an area and installs a demo update.
// WADDLEBY_TEST_HA_ADMIN_TOKEN belongs to an administrator, the other token to
// a user without those rights.
func TestLiveHomeFeatures(t *testing.T) {
	address, admin, user := os.Getenv("WADDLEBY_TEST_HA_URL"), os.Getenv("WADDLEBY_TEST_HA_ADMIN_TOKEN"), os.Getenv("WADDLEBY_TEST_HA_TOKEN")
	if address == "" || admin == "" || user == "" {
		t.Skip("set WADDLEBY_TEST_HA_URL, WADDLEBY_TEST_HA_TOKEN and WADDLEBY_TEST_HA_ADMIN_TOKEN for a disposable demo server")
	}
	open := func(token string) *Client {
		c, err := New(Config{URL: address, Token: token, AllowHTTP: true, Visible: []string{"sensor.outside_temperature", "light.bed_light", "automation.evening_light"}, Access: everything})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c, plain := open(admin), open(user)
	now := time.Now()
	read := func(c *Client, tool, args string) string {
		t.Helper()
		out, err := c.Read(t.Context(), tool, args, time.UTC)
		if err != nil {
			t.Fatal(tool, err)
		}
		t.Log(tool, out)
		return out
	}
	span := `"from":"` + now.Add(-2*time.Hour).Format(time.RFC3339) + `","to":"` + now.Format(time.RFC3339) + `"`
	if out := read(plain, agenttools.HomeStatistics, `{}`); !strings.Contains(out, "sensor.outside_temperature") || strings.Contains(out, "humidity") {
		t.Fatal("wrong statistics")
	}
	read(plain, agenttools.HomeStatistic, `{"device":"sensor.outside_temperature",`+span+`}`)
	read(plain, agenttools.HomeRepairs, `{}`)
	read(plain, agenttools.HomeAreas, `{}`)
	read(plain, agenttools.HomeUpdates, `{}`)
	for tool, args := range map[string]string{agenttools.HomeTraces: `{}`, agenttools.HomeLogs: `{}`} {
		if _, err := plain.Read(t.Context(), tool, args, time.UTC); !errors.Is(err, ErrAdmin) {
			t.Fatal(tool, "without administrator rights", err)
		}
	}
	for tool, args := range map[string]string{agenttools.HomeCreateArea: `{"name":"Attic"}`, agenttools.HomeInstallUpdate: `{"update":"update.demo_add_on","version":"1.0.1"}`} {
		if _, err := plain.Prepare(t.Context(), tool, args); !errors.Is(err, ErrAdmin) {
			t.Fatal(tool, "without administrator rights", err)
		}
	}

	out := read(c, agenttools.HomeTraces, `{}`)
	var page struct {
		Runs []runSummary `json:"runs"`
	}
	if json.Unmarshal([]byte(out), &page) != nil || len(page.Runs) == 0 || strings.Contains(out, "private_one") {
		t.Fatal("wrong runs")
	}
	out = read(c, agenttools.HomeTrace, `{"automation":"automation.evening_light","run":"`+page.Runs[0].Run+`"}`)
	for _, leak := range []string{"super-secret", "camera.demo_camera", "lock.front_door"} {
		if strings.Contains(out, leak) {
			t.Fatal("leaked", leak)
		}
	}
	// The lock is not shared, so neither its state nor a tracker's place shows.
	for _, leak := range []string{`\"state\":\"locked\"`, "latitude", "47.37", "SECRET", "lock.is_locked", "bedroom"} {
		if strings.Contains(out, leak) {
			t.Fatal("leaked", leak)
		}
	}
	if !strings.Contains(out, "light.bed_light") {
		t.Fatal("lost a shared device")
	}
	out = read(c, agenttools.HomeLogs, `{}`)
	for _, leak := range []string{"hunter2", "bob:pw", "token=abc", "camera.demo_camera"} {
		if strings.Contains(out, leak) {
			t.Fatal("leaked", leak)
		}
	}

	apply := func(tool, args, reason string) Change {
		t.Helper()
		change, err := c.Prepare(t.Context(), tool, args)
		if err != nil {
			t.Fatal(tool, err)
		}
		t.Log(change)
		if r := c.Apply(t.Context(), tool, args, "stale", func() bool { return true }); r.Outcome != "failed" || r.Reason != "changed" {
			t.Fatal(tool, "ran with a stale approval", r)
		}
		r := c.Apply(t.Context(), tool, args, change.State, func() bool { return true })
		if t.Log(r); r.Outcome != "completed" || r.Reason != reason {
			t.Fatal(tool, r)
		}
		return change
	}
	apply(agenttools.HomeCreateArea, `{"name":"Attic"}`, "verified")
	apply(agenttools.HomeRenameArea, `{"area":"attic","name":"Loft"}`, "verified")
	var rooms struct {
		Devices []struct {
			ID   string `json:"device"`
			Name string `json:"name"`
		} `json:"devices"`
	}
	if json.Unmarshal([]byte(read(c, agenttools.HomeAreas, `{"search":"bed_light"}`)), &rooms) != nil || len(rooms.Devices) != 1 {
		t.Fatal("wrong devices", rooms)
	}
	device := rooms.Devices[0].ID
	apply(agenttools.HomeRenameDevice, `{"device":"`+device+`","name":"Reading light"}`, "verified")
	apply(agenttools.HomeAssignArea, `{"target":"`+device+`","area":"attic"}`, "verified")
	if _, err := c.Prepare(t.Context(), agenttools.HomeAssignArea, `{"target":"sensor.outside_temperature","area":"attic"}`); !errors.Is(err, agenttools.ErrHomeMain) {
		t.Fatal("Home Assistant would refuse this", err)
	}
	apply(agenttools.HomeAssignArea, `{"target":"automation.evening_light","area":"attic"}`, "verified")
	change := apply(agenttools.HomeDeleteArea, `{"area":"attic"}`, "verified")
	if i := slices.IndexFunc(change.Fields, func(f field) bool { return strings.HasPrefix(f.Label, "Devices") }); !change.Destructive || i < 0 || change.Fields[i].Value != "Reading light" {
		t.Fatal("the owner cannot see what loses its area", change)
	}
	apply(agenttools.HomeRenameDevice, `{"device":"`+device+`","name":"`+rooms.Devices[0].Name+`"}`, "verified")

	read(c, agenttools.HomeReleaseNotes, `{"update":"update.demo_update_with_progress"}`)
	apply(agenttools.HomeInstallUpdate, `{"update":"update.demo_add_on","version":"1.0.1"}`, "verified")
	apply(agenttools.HomeInstallUpdate, `{"update":"update.demo_update_with_progress","version":"1.94.2"}`, "started")
	if out := read(c, agenttools.HomeRepairs, `{}`); strings.Contains(out, `"repair"`) {
		var list struct {
			Repairs []repair `json:"repairs"`
		}
		_ = json.Unmarshal([]byte(out), &list)
		id := list.Repairs[0].ID
		if list.Repairs[0].Ignored {
			t.Fatal("use a fresh server")
		}
		apply(agenttools.HomeIgnoreRepair, `{"repair":"`+id+`","ignored":"true"}`, "verified")
		apply(agenttools.HomeIgnoreRepair, `{"repair":"`+id+`","ignored":"false"}`, "verified")
	}
}
