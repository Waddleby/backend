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

// An event split between two quiet choices is sure to need no attention. A
// missing or impossible score must never pass as a vote from a model without one.
func TestDecisionScores(t *testing.T) {
	r, err := decode([]byte(`{"answers":[
 {"name":"event_0","type":"choice","choice":"digest","confidence":0.4,"probabilities":[{"value":"digest","probability":0.5},{"value":"ignore","probability":0.3},{"value":"remember","probability":0.19},{"value":"wake","probability":0.01}]},
 {"name":"event_1","type":"choice","choice":"ignore","confidence":1,"probabilities":[{"value":"ignore","probability":0.7},{"value":"wake","probability":0.3}]},
 {"name":"event_2","type":"choice","choice":"ignore","probabilities":[{"value":"ignore","probability":1}]},
 {"name":"event_2","type":"refusal"},
 {"name":"event_3","type":"choice","choice":"wake","probabilities":[{"value":"wake","probability":0.5},{"value":"urgent","probability":0.3},{"value":"digest","probability":0.2}]},
 {"name":"event_4","type":"choice","choice":"remember","probabilities":[{"value":"remember","probability":1.1}]},
 {"name":"event_5","type":"choice","choice":"ignore","confidence":1},
 {"name":"event_6","type":"choice","choice":"send","probabilities":[{"value":"send","probability":1}]},
 {"name":"event_7","type":"choice","choice":"ignore","probabilities":[{"value":"ignore","probability":0.6},{"value":"digest","probability":0.41}]}
 ],"usage":{"input_tokens":100}}`))
	if err != nil || r.Tokens != 100 {
		t.Fatal(r, err)
	}
	for i, want := range []struct {
		choice string
		score  float64
		sure   bool
	}{{"digest", 0.99, true}, {"ignore", 0.7, false}, {}, {"wake", 0.8, false}, {}, {"ignore", 0, false}, {}, {"ignore", 1, true}} {
		a := r.Answers[Name(i)]
		if a.Choice != want.choice || a.Choice != "" && (a.Confidence == nil || *a.Confidence != want.score || a.Sure(DefaultConfidence) != want.sure) {
			t.Errorf("event %d: %+v, want %+v", i, a, want)
		}
	}
	if _, err := decode([]byte(`{"answers":[]}`)); err == nil {
		t.Fatal("unmetered request")
	}
}

func TestChoicesExplained(t *testing.T) {
	for _, n := range []int{1, BatchLimit} {
		raw, err := decisionBody(Batch{Items: make([]Item, n)}, "scope", DefaultDecisionModel)
		var request struct {
			Questions []question `json:"questions"`
		}
		if err != nil || json.Unmarshal(raw, &request) != nil || len(request.Questions) != n {
			t.Fatal("invalid request", err)
		}
		for _, q := range request.Questions {
			seen := map[string]bool{"": true}
			for _, c := range q.Choices {
				if seen[c.Description] {
					t.Fatalf("%s: %q has no description of its own", q.Name, c.Value)
				}
				seen[c.Description] = true
			}
		}
	}
}
