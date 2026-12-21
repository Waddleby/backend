package connector

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestManifestBoundary(t *testing.T) {
	a := Account{ID: "github", User: "owner", Operations: []string{"create_email"}}
	if a.Valid() {
		t.Fatal("connector advertised a different provider's write")
	}
	a.Operations = []string{"create_comment"}
	if !a.Valid() || Capability("github").Writes["create_comment"] == "" {
		t.Fatal("supported operation missing")
	}
	w := Write{ID: "review", Operation: "create_email", Deadline: time.Now().Add(time.Second), Binding: Binding{Message: "request", Expires: time.Now().Add(time.Minute).Unix()}}
	w.Digest = w.Fingerprint(a.ID, a.User)
	if w.Authorized(a.ID, a.User, time.Now()) {
		t.Fatal("signed unsupported write")
	}
}

func TestDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := Account{ID: "demo", User: "owner", Operations: []string{"create_message"}}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		var deliveries, reports int
		client := Client{Account: a, Exchange: func(_ context.Context, c Call) (Result, error) {
			if receipt := c.Receipt; receipt != nil {
				reports++
				if reports <= 2 {
					if receipt.ID != "approved" || receipt.Outcome != "unknown" {
						t.Fatal(receipt)
					}
					if reports == 1 {
						return Result{}, errors.New("lost receipt")
					}
				} else {
					if receipt.ID != "expired" || receipt.Outcome != "failed" {
						t.Fatal(receipt)
					}
					stop()
					return Result{OK: true}, nil
				}
			}
			w := Write{ID: "approved", Operation: "create_message", Deadline: time.Now().Add(time.Minute), Binding: Binding{Message: "instruction", Expires: time.Now().Add(time.Hour).Unix()}}
			if reports == 2 {
				w.ID = "expired"
				w.Deadline = time.Now().Add(-time.Second)
			}
			w.Digest = w.Fingerprint(a.ID, a.User)
			return Result{OK: true, Write: &w}, nil
		}}
		err := client.Run(ctx, func(_ context.Context, w Write) Receipt {
			if w.ID != "approved" {
				t.Fatalf("executed %s", w.ID)
			}
			deliveries++
			return Receipt{Outcome: "ambiguous"}
		})
		if err != nil || deliveries != 1 || reports != 3 {
			t.Fatal(deliveries, reports, err)
		}
	})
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
