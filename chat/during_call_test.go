package chat

import (
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/integration"
)

// An unattended page gets the conversation of its call and nothing beside it.
func TestPageDuringCall(t *testing.T) {
	const here, private = "kitchen", "PRIVATE"
	ask := func(topic string) Prompt {
		return Prompt{ID: "ask-" + topic, Topic: topic, Kind: "approval", Title: "Send email", Line: private, Account: private, Result: private}
	}
	rooms := Prompt{ID: "rooms", Topic: here, Kind: "question", Title: "Which room?", Result: "Garden", Question: &integration.Question{}}
	page := Page{
		ChatID: "main", Mode: ProtocolMode, More: true, Capabilities: &ClientCapabilities{},
		Messages:    []Message{{ID: "one", Body: "Kitchen plans", Prompts: []Prompt{ask(here)}, LoginCode: &LoginCode{Code: private}}},
		Prompts:     &Prompts{Items: []Prompt{ask(here), ask("lawyer"), rooms}},
		Memory:      &MemorySnapshot{Book: private, Notes: []Note{{Body: private}}},
		TopicMemory: &MemorySnapshot{Notes: []Note{{Body: private}}},
		Workspace: &Workspace{
			Identity: Identity{Name: "Pip", Rev: 2}, SetupTurn: private, HiddenTips: []string{private}, Attention: Attention{Rev: 1, SignIn: private},
			Topics:      []WorkTopic{{ID: here, Title: "Kitchen", Goal: private, Blocker: private}, {ID: "lawyer", Title: private}},
			Schedules:   []Schedule{{ID: "s1", Topic: here, Detail: "Compare ovens"}, {ID: "s2", Topic: "lawyer", Detail: private}},
			Tasks:       []WorkTask{{Title: private}},
			Files:       []ChatFile{{Name: private}},
			Connections: []Connection{{ID: private}},
		},
		WorkspaceUpdate: &WorkspaceUpdate{Connections: []Connection{{ID: private}}},
	}
	data, err := json.Marshal(page.DuringCall(CallRef{ID: "call", Chat: "main", Topic: here}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), private) || strings.Contains(string(data), "lawyer") {
		t.Fatalf("private: %s", data)
	}
	for _, want := range []string{"Kitchen plans", `"rev":2`, `"title":"Kitchen"`, "Compare ovens", "Send email", "Garden"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("the call needs %s: %s", want, data)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, []string{"capabilities", "chatId", "memory", "messages", "mode", "more", "prompts", "pushEnabled", "workspace"}) {
		t.Fatal("a new field reached the page", got)
	}
}
