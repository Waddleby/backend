package chat

import (
	"strings"
	"testing"
)

// An unknown name costs one item its answer and leaves the others alone. An
// update for a project that was not listed must still reach the owner.
func TestBatchAnswers(t *testing.T) {
	const lamp, mail, garden = "e225fa5f-e752-4ed5-b54a-4261252aeeb9", "52f57eea-8bb8-4e43-a884-95f497d12217", "fa5faa8b-d800-4082-a1d4-280f26aa6f5a"
	j := Job{topic: "0b0e7c2e-3f3f-4d61-8a53-0d7b1f7f2a10", events: []wakeItem{{ID: lamp}, {ID: mail}}, targets: map[string]int64{garden: 3}}
	j.names.add("item", lamp, mail)
	j.names.add("topic", garden)
	prompt := j.names.shorten([]byte(`{"items":[{"id":"` + lamp + `"},{"id":"` + mail + `","text":"see \"` + garden + `\""}],"topics":[{"id":"` + garden + `"}]}`))
	if want := `{"items":[{"id":"item1"},{"id":"item2","text":"see \"` + garden + `\""}],"topics":[{"id":"topic1"}]}`; prompt != want {
		t.Fatal(prompt)
	}
	for _, tc := range []struct{ name, answer, lamp, mail, topic string }{
		{"short names", `{"id":"item1","decision":"silent"},{"id":"item2","decision":"notify","topicId":"topic1","summary":"Pots arrive."}`, "silent", "notify", garden},
		{"unknown project", `{"id":"item1","decision":"silent"},{"id":"item2","decision":"notify","topicId":"topic7","summary":"Pots arrive."}`, "silent", "notify", ""},
		{"unknown item", `{"id":"item1","decision":"silent"},{"id":"item3","decision":"notify","summary":"Pots arrive."}`, "silent", "", ""},
		{"two answers", `{"id":"item2","decision":"notify","summary":"Pots arrive."},{"id":"item1","decision":"silent"},{"id":"` + mail + `","decision":"silent"}`, "silent", "", ""},
	} {
		got := j.classify(`{"decisions":[` + tc.answer + `]}`)
		if got[lamp].Decision != tc.lamp || got[mail].Decision != tc.mail || got[mail].Topic != tc.topic {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
	// A batch of one may be answered without a list.
	one := j
	one.events = j.events[1:]
	for _, name := range []string{"topic1", "topic7"} {
		want := map[string]string{"topic1": garden}[name]
		if got := one.classify(`{"decision":"notify","topicId":"` + name + `","summary":"Pots arrive."}`)[mail]; got.Decision != "notify" || got.Topic != want {
			t.Errorf("single answer for %s: %+v", name, got)
		}
	}
	if got := j.classify(`{"decisions":[{"id":"item2","decision":"forward","topicId":"topic7","summary":"Pots arrive."}]}`); j.validDecision(j.events[1], got[mail]) || !strings.HasPrefix(got[mail].Topic, "topic") {
		t.Error("a handoff to an unknown project was accepted")
	}
}
