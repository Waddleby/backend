package home

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home/hometest"
)

// A villa is a registry in the form Home Assistant sends it.
type villa struct{ areas, devices, entities, states []string }

func newVilla() villa {
	return villa{
		areas: []string{`{"area_id":"bed","name":"Bedroom","created_at":1.5}`, `{"area_id":"hall","name":"Hall","created_at":2.5}`},
		devices: []string{
			`{"created_at":3,"id":"lock1","name":"Front door","area_id":"hall","connections":[["mac","aa"]],"identifiers":[["matter","1"]]}`,
			`{"created_at":3,"id":"plug","name":"Plug","area_id":"hall","identifiers":[["zha","2"]]}`,
			`{"created_at":3,"id":"outlet","name":"Outlet","area_id":null,"parent_device_id":"plug","identifiers":[["zha","2-1"]]}`,
			`{"created_at":3,"id":"cam","name":"Camera","area_id":"bed","identifiers":[["cam","3"]]}`,
		},
		entities: []string{
			`{"created_at":3,"entity_id":"lock.front","id":"r1","device_id":"lock1","area_id":null}`,
			`{"created_at":3,"entity_id":"switch.outlet","id":"r2","device_id":"outlet","area_id":null}`,
			`{"created_at":3,"entity_id":"camera.bed","id":"r3","device_id":"cam","area_id":"hall"}`,
			`{"created_at":3,"entity_id":"script.party","id":"r4","device_id":null,"area_id":null}`,
			`{"created_at":3,"entity_id":"light.hall","id":"r5","device_id":null,"area_id":"hall"}`,
		},
		states: []string{"lock.front", "switch.outlet", "camera.bed", "script.party", "light.hall"},
	}
}

func (v villa) census(t *testing.T) census {
	t.Helper()
	var r rooms
	for part, out := range map[string]any{strings.Join(v.areas, ","): &r.areas, strings.Join(v.devices, ",") + " ": &r.devices, strings.Join(v.entities, ",") + "  ": &r.entities} {
		if err := json.Unmarshal([]byte("["+part+"]"), out); err != nil {
			t.Fatal(err)
		}
	}
	return r.census()
}

func swap(list []string, old, now string) []string {
	out := slices.Clone(list)
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], old, now)
	}
	return out
}

// What the owner left out stays out, whatever Home Assistant does to it. What
// cannot be told apart from it stays out as well.
func TestExceptionsOutliveTheRegistry(t *testing.T) {
	except := func(kind, id string) []Limit { return []Limit{{Kind: kind, ID: id, Access: AccessNone}} }
	rename := func(old, now string) func(*villa) {
		return func(v *villa) { v.entities, v.states = swap(v.entities, old, now), swap(v.states, old, now) }
	}
	add := func(device, entity string) func(*villa) {
		return func(v *villa) {
			if device != "" {
				v.devices = append(v.devices, `{"created_at":20,`+device+`}`)
			}
			var id struct {
				ID string `json:"entity_id"`
			}
			_ = json.Unmarshal([]byte(`{`+entity+`}`), &id)
			v.entities, v.states = append(v.entities, `{"created_at":20,`+entity+`}`), append(v.states, id.ID)
		}
	}
	remove := func(what string) func(*villa) {
		return func(v *villa) {
			other := func(s string) bool { return strings.Contains(s, what) }
			v.devices, v.entities, v.states = slices.DeleteFunc(v.devices, other), slices.DeleteFunc(v.entities, other), slices.DeleteFunc(v.states, func(id string) bool {
				return !slices.ContainsFunc(v.entities, func(e string) bool { return strings.Contains(e, `"`+id+`"`) })
			})
		}
	}
	deleteBedroom := func(v *villa) { v.areas, v.devices = v.areas[1:], swap(v.devices, `"bed"`, `null`) }
	for name, test := range map[string]struct {
		except []Limit
		edits  []func(*villa) // the registry is read after each
		hidden []string
	}{
		"a new and a renamed entity of a device":   {except(KindDevice, "lock1"), []func(*villa){add("", `"entity_id":"event.ring","id":"r9","device_id":"lock1"`), rename("lock.front", "lock.main")}, []string{"lock.main", "event.ring"}},
		"a part of a device":                       {except(KindDevice, "plug"), nil, []string{"switch.outlet"}},
		"the same hardware in another integration": {except(KindDevice, "lock1"), []func(*villa){add(`"id":"aaa","connections":[["mac","aa"]]`, `"entity_id":"sensor.esp","id":"r9","device_id":"aaa"`)}, []string{"lock.front", "sensor.esp"}},
		"the same hardware added again":            {except(KindDevice, "lock1"), []func(*villa){remove(`"lock1"`), add(`"id":"new","connections":[["mac","aa"]]`, `"entity_id":"lock.again","id":"r9","device_id":"new"`)}, []string{"lock.again"}},
		// The replacement takes over an ID that the lock only got later.
		"a rename, then a replacement": {except(KindDevice, "lock1"), []func(*villa){rename("lock.front", "lock.main"), func(v *villa) {
			remove(`"lock1"`)(v)
			add(`"id":"new"`, `"entity_id":"lock.main","id":"r8","device_id":"new"`)(v)
			add("", `"entity_id":"sensor.battery","id":"r9","device_id":"new"`)(v)
		}, rename("lock.main", "lock.other")}, []string{"lock.other", "sensor.battery"}},
		"a replacement while the lock is still there": {except(KindDevice, "lock1"), []func(*villa){rename("lock.front", "lock.main"), func(v *villa) {
			rename("lock.main", "lock.old")(v)
			add(`"id":"new"`, `"entity_id":"lock.main","id":"r8","device_id":"new"`)(v)
		}}, []string{"lock.old", "lock.main"}},
		"a replacement without anything in common": {except(KindDevice, "lock1"), []func(*villa){remove(`"lock1"`), add(`"id":"new","area_id":"hall"`, `"entity_id":"lock.new","id":"r9","device_id":"new"`)}, []string{"lock.new"}},
		"a renamed entity":                         {except(KindEntity, "script.party"), []func(*villa){rename("script.party", "script.rave")}, []string{"script.rave"}},
		"an entity made again":                     {except(KindEntity, "script.party"), []func(*villa){func(v *villa) { v.entities = swap(v.entities, `"r4"`, `"r8"`) }}, []string{"script.party"}},
		// Only one entry of the same camera has a room, and a part has its own.
		"all of the hardware in a room": {except(KindArea, "bed"), []func(*villa){
			add(`"id":"onvif","identifiers":[["cam","3"]]`, `"entity_id":"camera.onvif","id":"r9","device_id":"onvif"`),
			add(`"id":"part","area_id":"hall","parent_device_id":"cam"`, `"entity_id":"light.ring","id":"r10","device_id":"part"`),
		}, []string{"camera.bed", "camera.onvif", "light.ring"}},
		"a new thing before it gets its room": {except(KindArea, "bed"), []func(*villa){add(`"id":"new"`, `"entity_id":"fan.new","id":"r9","device_id":"new"`)}, []string{"camera.bed", "fan.new"}},
		"a deleted room": {except(KindArea, "bed"), []func(*villa){deleteBedroom, func(v *villa) {
			v.devices = swap(v.devices, `"id":"cam","name":"Camera","area_id":null`, `"id":"cam","name":"Camera","area_id":"hall"`)
		}}, []string{"camera.bed", "script.party"}},
		"a deleted room whose name is used again": {except(KindArea, "bed"), []func(*villa){func(v *villa) {
			v.areas, v.devices = swap(v.areas, "1.5", "9.5"), swap(v.devices, `"bed"`, `null`)
		}}, []string{"camera.bed", "script.party"}},
	} {
		v := newVilla()
		now := v.census(t)
		saved := now.remember(test.except, nil, now.newest)
		for _, edit := range test.edits {
			edit(&v)
			now = v.census(t)
			saved = now.follow(saved)
		}
		hidden := func(except []Exception) (out []string) {
			s := now.resolve(slices.Clone(v.states), except)
			for _, id := range v.states {
				if s.control[id] && !s.visible[id] {
					t.Error("controls what it hides:", id)
				}
				if !s.visible[id] {
					out = append(out, id)
				}
			}
			slices.Sort(out)
			return out
		}
		slices.Sort(test.hidden)
		if got := hidden(saved); !slices.Equal(got, test.hidden) {
			t.Errorf("%s: hides %v instead of %v", name, got, test.hidden)
			continue
		}
		// Saving the settings again as they are shown must not share more.
		if got := hidden(now.follow(now.remember(now.limits(v.states, saved), saved, now.newest))); !slices.Equal(got, test.hidden) {
			t.Errorf("%s: saving again hides %v instead of %v", name, got, test.hidden)
		}
	}
}

func TestWholeHomeNeverShowsWhatIsLeftOut(t *testing.T) {
	every, wait, soon := snapshotEvery, settle, newDevices
	snapshotEvery, settle, newDevices = 5*time.Millisecond, time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { snapshotEvery, settle, newDevices = every, wait, soon })
	v := newVilla()
	var mu sync.Mutex
	h := &hometest.House{T: t, Whole: true, States: map[string]string{}, Answer: func(kind string, _ map[string]any) (string, string) {
		mu.Lock()
		defer mu.Unlock()
		switch kind {
		case "config/area_registry/list":
			return "[" + strings.Join(v.areas, ",") + "]", ""
		case "config/device_registry/list":
			return "[" + strings.Join(v.devices, ",") + "]", ""
		case "config/entity_registry/list":
			return "[" + strings.Join(v.entities, ",") + "]", ""
		}
		return "", ""
	}}
	for _, id := range v.states {
		h.States[id] = `{"s":"on","lc":1790000000}`
	}
	var stored []Exception
	learn := func(now []Exception) error {
		mu.Lock()
		defer mu.Unlock()
		stored = now
		return nil
	}
	c := connect(h, Config{All: true, Learn: learn, Except: v.census(t).remember([]Limit{{Kind: KindDevice, ID: "lock1", Access: AccessNone}, {Kind: KindArea, ID: "bed", Access: AccessNone}, {Kind: KindDevice, ID: "plug", Access: AccessRead}}, nil, 3)})
	on := func(id string) string { return fmt.Sprintf(`{"device":%q,"action":"turn_on"}`, id) }
	if _, err := c.Propose(on("light.hall")); !errors.Is(err, ErrUnavailable) {
		t.Fatal("decided without knowing the home", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	seen := make(chan []string)
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, func(ctx context.Context, call connector.Call) (connector.Result, error) {
			if call.Event == nil && !call.Resume {
				var ids []string
				for _, r := range call.Account.Resources {
					if ids = append(ids, r.ID); strings.HasPrefix(r.ID, "lock.") || strings.HasPrefix(r.ID, "event.") || strings.HasPrefix(r.ID, "camera.") {
						t.Error("showed", r.ID)
					}
					if r.State == "private" {
						t.Error("showed the state of the lock as", r.ID)
					}
				}
				select {
				case seen <- ids:
				case <-ctx.Done():
				}
			}
			return connector.Result{OK: true}, nil
		})
	}()
	until := func(want ...string) {
		t.Helper()
		for {
			select {
			case got := <-seen:
				if slices.Equal(got, want) {
					return
				}
			case <-ctx.Done():
				t.Fatal("never shared exactly", want)
			}
		}
	}
	until("light.hall", "script.party", "switch.outlet")
	if _, err := c.Propose(on("light.hall")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.parse(on("switch.outlet")); !errors.Is(err, ErrDevice) {
		t.Fatal("controls a device that is only shared for viewing", err)
	}
	if _, err := c.History(t.Context(), "lock.front", time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, ErrDevice) {
		t.Fatal("read the history of a device that is left out", err)
	}

	// The lock gets another entity, and a lamp arrives. Only the lamp shows up.
	mu.Lock()
	v.entities = append(v.entities, `{"entity_id":"event.ring","id":"r8","device_id":"lock1"}`, `{"entity_id":"light.new","id":"r9"}`)
	h.States["event.ring"], h.States["light.new"] = h.States["lock.front"], h.States["lock.front"]
	mu.Unlock()
	h.Announce("", `{"a":{"event.ring":{"s":"pressed","lc":1790000001},"light.new":{"s":"on","lc":1790000001}}}`)
	until("light.hall", "light.new", "script.party", "switch.outlet")
	if n := h.Sessions.Load(); n != 1 {
		t.Fatal("a new device interrupts everything that is shared", n)
	}

	// The lock takes over the ID of the lamp. The update of the registry comes
	// first, so its state never leaves under the shared name.
	mu.Lock()
	v.entities = swap(v.entities, `"light.new","id":"r9"`, `"light.new","id":"r9","device_id":"lock1"`)
	mu.Unlock()
	h.Announce("entity_registry_updated", `{"event_type":"entity_registry_updated","data":{"action":"update","entity_id":"light.new","changes":{"device_id":null}}}`)
	h.Announce("", `{"c":{"light.new":{"+":{"s":"private","lc":1790000002}}}}`)
	for c.sees("light.new") && ctx.Err() == nil { // even while the worker is busy
		runtime.Gosched()
	}
	until("light.hall", "script.party", "switch.outlet")

	// Another device takes over the ID that the lock only got after the save.
	mu.Lock()
	v.devices = append(v.devices, `{"id":"other","area_id":"hall"}`)
	v.entities = append(swap(v.entities, "event.ring", "event.old"), `{"entity_id":"event.ring","id":"r10","device_id":"other"}`, `{"entity_id":"light.last","id":"r11"}`)
	h.States["light.last"] = h.States["light.hall"]
	if !slices.ContainsFunc(stored, func(e Exception) bool { return e.Entities["event.ring"] == "r8" }) {
		t.Error("a restart would forget what the lock was called", stored)
	}
	mu.Unlock()
	h.Announce("device_registry_updated", `{"event_type":"device_registry_updated","data":{"action":"create","device_id":"other"}}`)
	until("light.hall", "light.last", "script.party", "switch.outlet")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
