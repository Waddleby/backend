package home

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
)

// Runs against a disposable Home Assistant with the demo integration. Never
// point it at a real home, because it switches a light.
func TestLiveHomeAssistant(t *testing.T) {
	address, token := os.Getenv("WADDLEBY_TEST_HA_URL"), os.Getenv("WADDLEBY_TEST_HA_TOKEN")
	if address == "" || token == "" {
		t.Skip("set WADDLEBY_TEST_HA_URL and WADDLEBY_TEST_HA_TOKEN for a disposable demo server")
	}
	picker, err := New(Config{URL: address, Token: token, AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	choices, _, err := picker.Choices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const light, lock, sensor = "light.bed_light", "lock.front_door", "sensor.outside_temperature"
	for _, id := range []string{light, lock, sensor} {
		i := slices.IndexFunc(choices, func(c Choice) bool { return c.ID == id })
		if i < 0 || choices[i].Name == "" {
			t.Fatal("missing demo device", id)
		}
		t.Log(choices[i])
	}
	t.Log(len(choices), "devices to choose from")

	cursor := time.Now().Add(-time.Minute)
	c, err := New(Config{URL: address, Token: token, AllowHTTP: true, Visible: []string{light, lock, sensor}, Controls: []string{light}, Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	snapshots := make(chan connector.Call, 64)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx, func(_ context.Context, call connector.Call) (connector.Result, error) {
			if call.Event == nil {
				snapshots <- call
			}
			return connector.Result{OK: true, Watched: map[string][]string{light: {light + " = on"}}}, nil
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	first := <-snapshots
	if len(first.Account.Resources) != 3 || first.Gap != "" || first.Covered.IsZero() {
		t.Fatal("wrong first snapshot", first)
	}
	t.Log(first.Account.Resources)

	// Flip the light through an approved action and see it arrive live.
	toggle := func() string {
		state, action := "", "turn_on"
		for _, r := range (<-snapshots).Account.Resources {
			if r.ID == light {
				state, _, _ = strings.Cut(r.State, " ")
			}
		}
		if state == "on" {
			action = "turn_off"
		}
		raw := `{"device":"` + light + `","action":"` + action + `"}`
		if d, err := c.Propose(raw); err != nil || d.State != state {
			t.Fatal(d, err)
		}
		r := c.Control(t.Context(), raw, state, func() bool { return true })
		if r.Outcome != "completed" || r.Reason != "verified" {
			t.Fatal(r)
		}
		return strings.TrimPrefix(action, "turn_")
	}
	want := toggle()
	deadline := time.After(15 * time.Second)
	for seen := false; !seen; {
		select {
		case call := <-snapshots:
			seen = slices.ContainsFunc(call.Edges, func(e connector.WatchEdge) bool { return e.ID == light && strings.HasPrefix(e.After, want) })
		case <-deadline:
			t.Fatal("no live change")
		}
	}
	if r := c.Control(t.Context(), `{"device":"`+lock+`","action":"unlock"}`, "locked", func() bool { return true }); r.Outcome != "failed" {
		t.Fatal("changed a read-only device", r)
	}

	// The recorder commits every few seconds.
	time.Sleep(7 * time.Second)
	h, err := c.History(t.Context(), light, time.Now().Add(-10*time.Minute), time.Now())
	if err != nil || h.Changes < 1 || !strings.HasPrefix(h.Points[len(h.Points)-1].State, want) {
		t.Fatal("history misses the change", h, err)
	}
	if h, err = c.History(t.Context(), sensor, time.Now().Add(-10*time.Minute), time.Now()); err != nil || h.Unit == "" || len(h.Points) == 0 {
		t.Fatal(h, err)
	}
	t.Log(h)

	if at := c.reports(t.Context(), []string{sensor})[sensor]; at.IsZero() || time.Since(at) > time.Hour {
		t.Fatal("no report time", at)
	}

	// A new client starts from the old cursor and finds the same change.
	cancel()
	again, err := New(Config{URL: address, Token: token, AllowHTTP: true, Visible: []string{light, lock, sensor}, Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	late, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	recovered := false
	_ = again.Run(late, func(_ context.Context, call connector.Call) (connector.Result, error) {
		recovered = recovered || call.Gap == "" && !call.Covered.IsZero() && slices.ContainsFunc(call.Edges, func(e connector.WatchEdge) bool { return e.ID == light && e.After == want })
		if recovered {
			stop()
		}
		return connector.Result{OK: true}, nil
	})
	if !recovered {
		t.Fatal("history did not restore the change after a restart")
	}
}
