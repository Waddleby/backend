package chat

import (
	"testing"

	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
)

// A paused installation stays paused after the upgrade, and a switch on the page
// reaches another process.
func TestOptionsDatabase(t *testing.T) {
	f := disposable(t)
	policy, err := NewSchedulePolicy("UTC", "22:00-07:00", false, true)
	if err != nil {
		t.Fatal(err)
	}
	worker, api := NewStore(f.store.db, policy, nil), f.store
	if err := worker.ConfigureTriage(TriageConfig{Mode: "local", MonthlyTokens: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Setup().Groups(f.ctx); err == nil {
		t.Fatal("offered settings that the worker has not saved yet")
	}
	if err := worker.TakeOptions(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.loadOptions(f.ctx); err != nil || api.schedule.runsAI() || !api.schedule.checksApps() {
		t.Fatal("the upgrade turned paused work on", err)
	}
	change := func(group string, values settings.Values) setup.Reply {
		groups, err := api.Setup().Groups(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return api.Setup().Change(f.ctx, setup.Change{Group: group, Rev: groups[0].Rev, Action: "save", ID: group, Values: values})
	}
	if r := change(screeningOptions, settings.Values{"screening": "filter", "confidence": 2.0}); r.Problem == "" {
		t.Fatal("accepted a certainty of 200 percent")
	}
	if r := change(screeningOptions, settings.Values{"scheduledAI": true}); r.Problem == "" {
		t.Fatal("one form changed the other")
	}
	if r := change(screeningOptions, settings.Values{"screening": "shadow", "confidence": 0.9, "monthlyTokens": 7.0}); r != (setup.Reply{}) {
		t.Fatal(r)
	}
	if r := change(workOptions, settings.Values{"scheduledAI": true}); r != (setup.Reply{}) {
		t.Fatal(r)
	}
	// A restart with the old variables changes nothing.
	if err := worker.TakeOptions(f.ctx); err != nil {
		t.Fatal(err)
	}
	if c := worker.screening(); !worker.schedule.runsAI() || c.Mode != "shadow" || c.Confidence != 0.9 || c.MonthlyTokens != 7 || api.screening().Mode != "" {
		t.Fatalf("%+v", c)
	}
}
