package agenttools

import (
	"slices"
	"testing"
)

// Monitors and replanned research search the public web.
func TestPublicBriefsRefuseUnsafeInput(t *testing.T) {
	const id = "55555555-1111-1111-1111-111111111111"
	replan := func(items string) string {
		return `{"target":"` + id + `","title":"Dates","detail":"April","adjustments":` + items + `}`
	}
	for _, tc := range []struct{ tool, raw string }{
		{"monitor_topic", `{"title":"Fare","detail":"mail user@example.com","compare":"available"}`},
		{"monitor_topic", `{"title":"Fare","detail":"flight","compare":"below","threshold":"9e2","unit":"CHF"}`},
		{"monitor_topic", `{"title":"Fare","detail":"flight","compare":"below","threshold":"900"}`},
		{"replan_topic", replan(`[{"id":"` + id + `","brief":"Ask user@example.org"}]`)},
		{"replan_topic", replan(`[{"id":"` + id + `","permitted":true}]`)},
		{"replan_topic", replan(`[{"id":"` + id + `"},{"id":"` + id + `"}]`)},
	} {
		if _, err := Parse(tc.tool, []byte(tc.raw)); err == nil {
			t.Error("accepted", tc.tool, tc.raw)
		}
	}
}

func TestNoWriteWithoutTheGateway(t *testing.T) {
	for _, name := range []string{"connector_write", "ask_permission"} {
		if _, err := Parse(name, []byte(`{"integration":"Slack","destination":"#trip","detail":"Post?"}`)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if _, err := Parse("create_task", []byte(`{"title":"Plan","integration":"Slack","destination":"#travel"}`)); err == nil {
		t.Fatal("internal tool accepted external fields")
	}
}

func TestRejectExplicitEmptyAndUnknownFields(t *testing.T) {
	for _, raw := range []string{`{}`, `{"title":"Home","approved":true}`, `{"title":"Home","detail":null}`, `{"title":"Home","title":"Duplicate"}`} {
		if _, err := Parse("create_task", []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := Parse("create_topic", []byte(`{"title":"Home","background":"none","tasks":[]}`)); err != nil {
		t.Error(err)
	}
}

// Text in a file can come from anyone. It must not start a search or save a note.
func TestFileTools(t *testing.T) {
	var names []string
	for _, s := range FileSpecs() {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ask_feedback", "capture_record", "link_topic", "save_document"}) {
		t.Fatal(names)
	}
}
