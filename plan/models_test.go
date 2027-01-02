package plan

import (
	"testing"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
)

func TestModelsOnThePage(t *testing.T) {
	dir := t.TempDir()
	old := inference.Profiles{"lark": {Model: "gpt-6.2-sol", Effort: "auto"}, "pip": {Model: "auto"}}
	m, err := OpenModels(dir, old)
	if err != nil {
		t.Fatal(err)
	}
	change := func(id, model, effort string) setup.Reply {
		return m.Change(t.Context(), setup.Change{Group: "models", Rev: m.file.Rev, Action: "save", ID: id, Values: settings.Values{"model": model, "effort": effort}})
	}
	if r := change("pip", "gpt-6.3-astra", "none"); r.Problem == "" {
		t.Fatal("accepted a level that the model lacks")
	}
	if r := change("lark", "", ""); r != (setup.Reply{}) {
		t.Fatal(r)
	}
	if r := change("pip", "gpt-6.2-sol", "high"); r != (setup.Reply{}) {
		t.Fatal(r)
	}
	// The variables are still set. The page wins.
	m, err = OpenModels(dir, old)
	if got := m.Profiles(); err != nil || len(got) != 1 || got["pip"] != (inference.Preference{Model: "gpt-6.2-sol", Effort: "high"}) {
		t.Fatal(got, err)
	}
}
