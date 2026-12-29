package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/home/hometest"
	"waddleby.local/waddleby/gateway"
	"waddleby.local/waddleby/turn"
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

// The owner shares fewer devices of a home, picked one by one before or not. The
// next real session forgets what waits for the others and keeps the rest.
func TestUnsharedSessionDatabase(t *testing.T) {
	f := newOutageFixture(t)
	ids := []string{"cover.garage", "light.lamp", "light.porch"}
	house := &hometest.House{T: t, Whole: true, Allowed: ids, States: map[string]string{}}
	server := httptest.NewServer(house)
	defer server.Close()
	handler := gateway.StateHandler(f.store)
	exchange := func(ctx context.Context, call connector.Call) (result connector.Result, err error) {
		data, _ := json.Marshal(call)
		if data, err = handler(ctx, "home", data); err == nil {
			err = json.Unmarshal(data, &result)
		}
		return result, err
	}
	// session follows the home until its first inventory arrived.
	session := func(picked ...string) (stop func()) {
		t.Helper()
		client, err := home.New(home.Config{URL: server.URL, AllowHTTP: true, Token: hometest.Token, All: len(picked) == 0, Visible: picked})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() { done <- client.Run(ctx, exchange) }()
		want := len(picked)
		if want == 0 {
			want = len(ids)
		}
		for count := -1; count != want; {
			if err := f.store.db.QueryRow(f.ctx, "SELECT coalesce((SELECT jsonb_array_length(resources) FROM connector_accounts WHERE id='homeassistant' AND read_at IS NOT NULL),-1)").Scan(&count); err != nil {
				t.Fatal("the inventory never arrived", err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		return func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	for name, before := range map[string][]string{"picked": ids, "all": nil} {
		t.Run(name, func(t *testing.T) {
			f.t = t
			for _, id := range ids {
				house.States[id] = fmt.Sprintf(`{"s":"on","lc":%d}`, 1790000000+len(before))
			}
			session(before...)()
			account := connector.Account{ID: home.ID}
			var resources []connector.Resource
			if err := f.store.db.QueryRow(f.ctx, "SELECT account,resources FROM connector_accounts WHERE id='homeassistant'").Scan(&account.User, &resources); err != nil {
				t.Fatal(err)
			}
			for _, r := range resources {
				o := connector.Observation{ID: newID(), Resource: r.ID, Version: r.Version, At: time.Now(), Text: name + " " + r.ID}
				if _, err := exchange(f.ctx, connector.Call{Account: account, Event: &connector.Event{ID: o.ID, Text: o.Text, Items: []connector.Observation{o}}}); err != nil {
					t.Fatal(err)
				}
			}
			// One of them was checked already and waits for the brief.
			f.exec("UPDATE connector_events SET state='deferred' WHERE body=$1", name+" light.porch")
			f.exec("INSERT INTO brief_items(source_id,kind,topic_id,body,release_at) SELECT id,'event',$1,body,now() FROM connector_events WHERE body=$2", f.chat, name+" light.porch")
			// The gateway does this between the two sessions.
			if err := f.store.WithdrawReports(f.ctx, "homeassistant_1."+turn.HomeShared); err != nil {
				t.Fatal(err)
			}
			if calls := f.work(judge); calls != 0 {
				t.Fatal("used a device before it is known what is shared")
			}
			stop := session("cover.garage")
			defer stop()
			f.work(func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
				if strings.Contains(r.History[len(r.History)-1].Body, name+" light.") {
					t.Error("a model saw a device that is no longer shared")
				}
				return judge(ctx, r, u, p)
			})
			f.tick()
			if f.messages(name+" cover.garage") != 1 || f.messages(name+" light.") != 0 {
				t.Fatal("forgot the wrong device", f.trail())
			}
			var kept int
			if err := f.store.db.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM connector_events WHERE body<>'')+(SELECT count(*) FROM brief_items)").Scan(&kept); err != nil || kept != 0 {
				t.Fatal("kept a private text", kept, err)
			}
		})
	}
}
