package chat

import "testing"

func TestMorningBriefEmptySelection(t *testing.T) {
	b := MessageBrief{Morning: true}
	b.agenda([]briefItem{{id: "due", kind: "deadline", body: "Submit permit"}, {id: "routine", kind: "task", body: "Tidy reading list"}}, []string{"deadlines", "tasks"}, false)
	b.delta(nil, false)
	b.keepSelection(nil)
	if len(b.Sections) != 1 || len(b.Sections[0].Items) != 1 {
		t.Fatal(b.Sections)
	}
	if got := b.Sections[0].Items[0]; got.Kind != "task" || got.ID != "due" {
		t.Fatal(got)
	}
}
