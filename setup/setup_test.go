package setup

import (
	"context"
	"strings"
	"testing"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
)

func TestKeysStayOnTheServer(t *testing.T) {
	changes := 0
	files := &Files{Dir: t.TempDir(), Changed: func() { changes++ }, Forms: []Form{{
		ID: "calls", Title: "Calls", Fields: []connector.Field{
			{Key: "url", Type: "url", Label: "Address", Required: true}, {Key: "key", Type: "secret", Label: "Key", Required: true}},
		Try: func(_ context.Context, e settings.Entry) (string, error) { return "used " + Text(e, "key"), nil },
	}}}
	group := func() Group {
		groups, err := files.Groups(t.Context())
		if err != nil || len(groups) != 1 {
			t.Fatal(groups, err)
		}
		if strings.Contains(Encode(groups), "hidden") {
			t.Fatal("a key went to the page")
		}
		return groups[0]
	}
	change := func(action, id string, values settings.Values) Reply {
		return files.Change(t.Context(), Change{Group: "calls", Rev: group().Rev, Action: action, ID: id, Values: values})
	}
	old := Imported("Calls", settings.Values{"url": "https://one.example/v1"}, map[string]string{"key": "hidden"})
	if err := files.Import("calls", []string{"OLD"}, old); err != nil {
		t.Fatal(err)
	}
	id := group().Entries[0].ID
	if kept := group().Entries[0].Kept; len(kept) != 1 || kept[0] != "key" {
		t.Fatal("the page can't say that a key is saved", kept)
	}
	// An empty key keeps the saved one, but never for another address.
	if r := change("test", id, settings.Values{"url": "https://one.example/v1"}); r.Message != "used hidden" || changes != 0 {
		t.Fatal(r)
	}
	if r := change("save", id, settings.Values{"url": "https://two.example/v1"}); r.Problem == "" {
		t.Fatal("sent a saved key to a new address")
	}
	if r := files.Change(t.Context(), Change{Group: "calls", Rev: "old", Action: "remove", ID: id}); !r.Conflict {
		t.Fatal("accepted an old page", r)
	}
	if r := change("remove", id, nil); r != (Reply{}) || changes != 1 {
		t.Fatal(r)
	}
	// What the owner removed doesn't come back with the next start.
	if err := files.Import("calls", []string{"OLD"}, old); err != nil || len(group().Entries) != 0 {
		t.Fatal("imported twice", err)
	}
}
