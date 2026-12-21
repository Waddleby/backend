package triage

import (
	"encoding/json"
	"testing"
)

func TestStablePolicyPrefix(t *testing.T) {
	b := Batch{Time: "clock", Items: []Item{{Text: "new", Rule: "b"}, {Text: "old", Rule: "a"}}}
	var previous string
	for i := range 2 {
		d, err := decisionBody(b, "scope", DefaultDecisionModel)
		var p struct {
			Input []struct {
				Content []struct {
					Text string
					Mark any `json:"prompt_cache_breakpoint"`
				}
			}
			Questions []question
		}
		if err != nil || json.Unmarshal(d, &p) != nil || len(p.Questions) != 2 || len(p.Input) != 1 || len(p.Input[0].Content) != 2 {
			t.Fatal("invalid request")
		}
		parts := p.Input[0].Content
		if parts[0].Mark == nil || parts[1].Mark != nil || i == 1 && parts[0].Text != previous {
			t.Fatal("moving policy boundary")
		}
		previous = parts[0].Text
		var tail struct{ Items []evidence }
		if json.Unmarshal([]byte(parts[1].Text), &tail) != nil || len(tail.Items) != 2 || tail.Items[0].Policy != 2-i {
			t.Fatal("policy misapplied")
		}
		b.Items[0], b.Items[1] = b.Items[1], b.Items[0]
		b.Time = "changed"
	}
}
