package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/home/hometest"
	"waddleby.local/waddleby/gateway"
)

// Every part between Home Assistant and the database, as they are deployed.
// A large home has to connect, and an alarm must not cost the owner its
// devices or the time a watch has already waited.
func TestHomeConnectionDatabase(t *testing.T) {
	f := disposable(t)
	ctx, stop := context.WithCancel(f.ctx)
	connect := func(role string) *bus.Bus {
		b, err := bus.Connect("nats://nats:4222", role, testSecret(t, "bus_"+role))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		return b
	}
	worker, sender := connect("worker"), connect("gateway")
	house := &hometest.House{T: t, Whole: true, States: map[string]string{
		"binary_sensor.door":  `{"s":"off","a":{"device_class":"door"},"lc":1790000000}`,
		"binary_sensor.smoke": `{"s":"off","a":{"device_class":"smoke"},"lc":1790000000}`,
	}}
	const devices = 302
	for i := range devices - len(house.States) {
		house.States[fmt.Sprintf("light.lamp_%d", i)] = `{"s":"off","lc":1790000000}`
	}
	server := httptest.NewServer(house)
	defer server.Close()
	client, err := home.New(home.Config{URL: server.URL, AllowHTTP: true, Token: hometest.Token, All: true})
	if err != nil {
		t.Fatal(err)
	}
	done, ready := make(chan error, 2), make(chan struct{})
	go func() {
		done <- worker.ServeLane(ctx, bus.State, gateway.StateHandler(f.store), func() { close(ready) })
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("the worker never listened")
	}
	go func() { done <- client.Run(ctx, gateway.Worker{Bus: sender}.Exchange) }()
	defer func() {
		stop()
		for range 2 {
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		}
	}()
	// One statement sees the inventory right after the event was stored.
	var inventory, alarms int
	var since *time.Time
	until := func(what string, ok func() bool) {
		t.Helper()
		for {
			if err := f.store.db.QueryRow(ctx, `SELECT coalesce((SELECT jsonb_array_length(resources) FROM connector_accounts WHERE id='homeassistant'),0),
 (SELECT count(*) FROM connector_events WHERE resource_id='binary_sensor.smoke'),(SELECT max(since) FROM home_watches)`).Scan(&inventory, &alarms, &since); err != nil {
				t.Fatal(what, err)
			}
			if ok() {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(what)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	until("the devices never arrived", func() bool { return inventory == devices })
	j := f.send("", "Tell me if the door stays open for ten minutes")
	j.proposals = []agenttools.Proposal{{Tool: "create_watch", Title: "Door open", Conditions: []string{"binary_sensor.door = on"}, Hold: "10m"}}
	f.complete(j, "Watch created.")
	change := func(id string) {
		house.Announce("", fmt.Sprintf(`{"c":{%q:{"+":{"s":"on","lc":%d}}}}`, id, time.Now().Unix()))
	}
	change("binary_sensor.door")
	until("the watch never started", func() bool { return since != nil })
	began := *since
	change("binary_sensor.smoke")
	until("the alarm never arrived", func() bool { return alarms > 0 })
	if inventory != devices {
		t.Fatal("the alarm emptied the inventory", inventory)
	}
	// The next full inventory has the alarm in it.
	until("the alarm never reached the inventory", func() bool {
		var state string
		_ = f.store.db.QueryRow(ctx, `SELECT coalesce(max(r->>'state'),'') FROM connector_accounts,jsonb_array_elements(resources) r WHERE id='homeassistant' AND r->>'id'='binary_sensor.smoke'`).Scan(&state)
		return state == "on"
	})
	if inventory != devices || since == nil || !since.Equal(began) {
		t.Fatal("the alarm restarted the watch", began, since)
	}
}
