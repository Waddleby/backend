package triage

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestDecisionBatch(t *testing.T) {
	b := Batch{Items: []Item{{Source: "github", Text: "Review PR"}}}
	raw, err := decisionBody(b, "fixture", "custom-v2")
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Model     string `json:"model"`
		Input     string `json:"input"`
		Questions []struct {
			Name string `json:"name"`
		} `json:"questions"`
	}
	var shared Batch
	if json.Unmarshal(raw, &request) != nil || request.Model != "custom-v2" || json.Unmarshal([]byte(request.Input), &shared) != nil || len(shared.Items) != 1 || shared.Items[0].Text != b.Items[0].Text || len(request.Questions) != 1 || request.Questions[0].Name != "event_0" {
		t.Fatal("missing shared evidence or wrong question ids")
	}
	if _, err := Reserve(Batch{}); err == nil {
		t.Fatal("empty request")
	}
	b.Items = make([]Item, BatchLimit)
	if _, err := Reserve(b); err != nil {
		t.Fatal("exact batch cap", err)
	}
	b.Items = append(b.Items, Item{})
	if _, err := Reserve(b); err == nil {
		t.Fatal("too many items")
	}
	b.Items = []Item{{Source: "github", Text: "x"}}
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	b.Items[0].Text += strings.Repeat("a", (48<<10)-len(encoded))
	if n, err := Reserve(b); err != nil || n < 48<<10 {
		t.Fatal("quota reservation at byte limit", n, err)
	}
	b.Items[0].Text += "x"
	if _, err := Reserve(b); err == nil {
		t.Fatal("accepted over-budget evidence")
	}
}

func TestNoSuppressionOnUncertainDecision(t *testing.T) {
	for _, choice := range []string{"ignore", "remember", "digest"} {
		r, err := decode([]byte(strings.ReplaceAll(`{"answers":[
 {"name":"event_2","type":"choice","choice":"ignore","confidence":0.99},
 {"name":"event_0","type":"choice","choice":"ignore","confidence":0.989},
 {"name":"event_1","type":"choice","choice":"ignore","confidence":1},
 {"name":"event_1","type":"refusal"},
 {"name":"event_3","type":"choice","choice":"attention","confidence":0.9}
 ,{"name":"event_4","type":"choice","choice":"ignore","confidence":1.1}
 ],"usage":{"input_tokens":100}}`, "ignore", choice)))
		if err != nil || r.Tokens != 100 || r.Votes[Name(0)] != "" || r.Votes[Name(1)] != "" || r.Votes[Name(2)] != choice || r.Votes[Name(4)] != "" || r.Votes[Name(3)] != "attention" {
			t.Fatal(r, err)
		}
	}
	if _, err := decode([]byte(`{"answers":[]}`)); err == nil {
		t.Fatal("unmetered request")
	}
}
