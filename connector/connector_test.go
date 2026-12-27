package connector

import (
	"fmt"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestManifestBoundary(t *testing.T) {
	// Only Discord sends through this type, after its review in the gateway.
	write := func(operation string) Write {
		w := Write{ID: "review", Operation: operation, Deadline: time.Now().Add(time.Second), Binding: Binding{Message: "request", Expires: time.Now().Add(time.Minute).Unix()}}
		w.Digest = w.Fingerprint("discord", "owner")
		return w
	}
	if !write("create_message").Authorized("discord", "owner", time.Now()) {
		t.Fatal("supported operation missing")
	}
	if write("create_email").Authorized("discord", "owner", time.Now()) {
		t.Fatal("signed unsupported write")
	}
	changed := write("create_message")
	changed.Body = "something else"
	if changed.Authorized("discord", "owner", time.Now()) {
		t.Fatal("ran other words than the approved ones")
	}
}

func TestHomeOverview(t *testing.T) {
	a := Account{ID: "homeassistant", User: "owner"}
	for i := range 1492 {
		a.Resources = append(a.Resources, Resource{ID: fmt.Sprintf("sensor.room_%d", i), State: fmt.Sprintf("%d W", i), Version: "1"})
	}
	a.Resources = append(a.Resources, Resource{ID: "light.desk", State: "on (40%)", Version: "1"}, Resource{ID: "update.core", State: "on (available version 3)", Version: "1"})
	if !a.Valid() {
		t.Fatal("invalid inventory")
	}
	p, err := a.Search(turn.SnapshotQuery{})
	if err != nil || len(p.Entities) != 20 || p.Next != 20 || p.Total != 1494 || p.Overview["light"]["on"] != 1 || p.Overview["update"]["on"] != 1 || p.Overview["sensor"]["total"] != 1492 || len(p.Overview["sensor"]) != 1 {
		t.Fatal(p.Overview, err)
	}
	for _, q := range []turn.SnapshotQuery{{Offset: 20}, {Query: "desk"}} {
		page, err := a.Search(q)
		if err != nil || page.Overview != nil || len(page.Entities) == 0 {
			t.Fatal(page, err)
		}
	}
}

func TestDeviceClassLookup(t *testing.T) {
	a := Account{ID: "homeassistant", Resources: []Resource{
		{ID: "binary_sensor.flur", State: "off", DeviceClass: "carbon_monoxide"},
		{ID: "sensor.garage", State: "820 W", DeviceClass: "power"},
		{ID: "binary_sensor.boden", State: "off", DeviceClass: "moisture"}}}
	v, err := a.Search(turn.SnapshotQuery{})
	if err != nil || v.Classes["power"] != 1 || v.Classes["moisture"] != 1 {
		t.Fatal(v, err)
	}
	v, err = a.Search(turn.SnapshotQuery{Query: "smoke | carbon monoxide | moisture | boden"})
	if err != nil || v.Total != 2 || v.Entities[0].DeviceClass != "carbon_monoxide" || v.Entities[1].Writable {
		t.Fatal(v, err)
	}
}

func TestCriticalScope(t *testing.T) {
	e := Event{ID: "first", Text: "incident", Critical: true}
	if !e.Valid() {
		t.Fatal("standalone incident")
	}
	e.Items = []Observation{{ID: "second", Text: "routine", Resource: "sample", Version: "1", At: time.Now()}}
	if e.Valid() {
		t.Fatal("a batch cannot promote unrelated observations")
	}
	e.Critical = false
	e.Items[0].Critical = true
	if !e.Valid() {
		t.Fatal("per-item incident")
	}
}

func TestSearchNamedUnicode(t *testing.T) {
	a := Account{ID: "homeassistant", Resources: []Resource{{ID: "light.desk", State: "off"}, {ID: "light.small_lamp", State: "on"}}}
	p, err := a.SearchNamed(turn.SnapshotQuery{Query: "missing | küche small lamp"}, map[string][]string{"light.small_lamp": {"KÜCHE"}})
	if err != nil || p.Total != 1 || len(p.Entities) != 1 || p.Entities[0].ID != "light.small_lamp" {
		t.Fatal(p, err)
	}
}
