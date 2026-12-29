package inference

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestProfileOverrides(t *testing.T) {
	kite := turn.Request{Role: turn.Kite, Difficult: true}
	for _, tc := range []struct {
		name          string
		prefs         Profiles
		request       turn.Request
		model, effort string
	}{
		{"own model", Profiles{"wren": {Model: "own", Effort: "minimal"}}, turn.Request{Role: turn.Wren}, "own", "minimal"},
		{"account default", Profiles{"owl": {Model: "default", Effort: "default"}}, turn.Request{Role: turn.Owl}, "gpt-6.3-astra", "default"},
		{"complex", Profiles{"kite": {Model: "plain", Effort: "low"}, "kite-complex": {Model: "deep", Effort: "ultra"}}, kite, "deep", "ultra"},
		{"complex inherits", Profiles{"kite": {Model: "plain", Effort: "low"}}, kite, "plain", "high"},
		{"complex off", Profiles{"kite": {Model: "plain", Effort: "low"}, "kite-complex": {Effort: "off"}}, kite, "plain", "low"},
	} {
		if got := tc.prefs.TurnProfile(tc.request); got.Model != tc.model || got.Effort != tc.effort {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
	for _, bad := range []Profiles{{"chat": {}}, {"look-up": {Model: "own"}}, {"pip": {Model: "not a model"}}, {"robin": {Effort: "off"}}, {"owl": {Effort: "always"}},
		{"wren": {Effort: "none"}}, {"lark": {Effort: "persistent"}}, {"kite": {Model: "gpt-6.1-terra"}, "kite-complex": {Effort: "ultra"}}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, good := range []Profiles{{}, {"pip": {Model: "gpt-6.1-terra", Effort: "none"}}, {"pip": {Model: "gpt-7-nova", Effort: "ultra"}}, {"kite": {Effort: "max"}, "kite-complex": {Effort: "off"}}} {
		if err := good.Validate(); err != nil {
			t.Error(err)
		}
	}
}

// Calls keep their own model whatever Pip uses, and a model that only answers
// quick questions has a substitute.
func TestRequiredModels(t *testing.T) {
	uses := Profiles{"pip": {Model: "gpt-6.1-terra"}, "wren": {Model: "own"}}.Models()
	want := map[string]string{"gpt-6.1-terra": "Pip, quick web questions", "gpt-6.3-astra": "Robin, Kite, Complex Kite, Owl, Lark, Jay, calls and meeting notes", "own": "Wren"}
	for _, u := range uses {
		if want[u.Model] != strings.Join(u.For, ", ") || u.Optional {
			t.Errorf("%+v", u)
		}
	}
	if uses = (Profiles{}).Models(); len(uses) != 3 || uses[2].Model != "gpt-6.1-terra" || !uses[2].Optional {
		t.Errorf("%+v", uses)
	}
}

func TestTraceProjection(t *testing.T) {
	if in := stepInput("search_context", []byte(`{"kind":"people","query":"Pat First"}`)); in["query"] != "" {
		t.Fatal("contact in trace")
	}
	in := stepInput("memory_search", []byte(`{"query":"token=example","scope":"global","body":"private note"}`))
	if in["query"] != "Hidden" || in["body"] != "" || in["scope"] != "global" {
		t.Fatal("unsafe argument projection")
	}
	out := stepResult("search_context", `{"results":[{"excerpt":"private content"}],"next":3}`, false, false)
	if out["results"] != "1" || out["next"] != "3" {
		t.Fatal("missing search counts")
	}
	if (turn.Step{Kind: "tool", Name: "memory_read", Output: map[string]string{"note": "cached"}}).Valid() {
		t.Fatal("allowed injected memory body")
	}
}

func TestScopedRecallProtocol(t *testing.T) {
	const ref = "046467dd-c16a-4c5d-9660-1b8066946222"
	const memory = "synthetic direct train preference"
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, History: []turn.Line{{Author: "owner", Body: "What seat?"}},
		Memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"preference"}},
		Recall: func(q turn.MemoryQuery) (turn.MemoryPage, error) {
			item := turn.MemoryItem{Ref: ref, Scope: "global"}
			if q.Ref == ref || q.Query == "train" {
				item.Body = memory
			} else {
				t.Fatal(q)
			}
			return turn.MemoryPage{Status: "ok", Items: []turn.MemoryItem{item}}, nil
		},
	}
	p, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil || strings.Contains(p.Instruction+p.Text+string(p.Tools), memory) {
		t.Fatal("notes must be read on demand", err)
	}
	for _, c := range []Call{
		{"memory_search", []byte(`{"scope":"global","category":"","query":"train","offset":0}`)},
		{"memory_read", []byte(`{"ref":"` + ref + `"}`)},
	} {
		if got, err := p.Call(c, 1); err != nil || !strings.Contains(got, memory) {
			t.Fatal(c.Tool, got, err)
		}
	}
	a := p.Answer()
	if a.Metrics.MemorySearches != 1 || a.Metrics.MemoryReads != 1 {
		t.Fatalf("%+v", a)
	}
	var callsSeen []turn.Step
	for _, step := range a.Steps {
		if step.Kind == "tool" {
			callsSeen = append(callsSeen, step)
		}
	}
	if len(callsSeen) != 2 || callsSeen[0].Input["query"] != "train" || callsSeen[0].Output["matches"] != "1" || !strings.HasSuffix(callsSeen[0].Output["match 1"], turn.NoteMark+ref) || callsSeen[1].Input["ref"] != ref {
		t.Fatal("missing trace details")
	}
	saved, err := json.Marshal(callsSeen)
	if err != nil || strings.Contains(string(saved), memory) {
		t.Fatal("trace retained note body")
	}
}

func TestTraceMCPDetails(t *testing.T) {
	input := stepInput("call_mcp_tool", []byte(`{"account":"work","tool":"list_events","arguments":"{\"pageSize\":15,\"token\":\"hidden-value\",\"query\":\"person@example.org\"}"}`))
	if input["tool"] != "list_events" || input["account"] != "work" || input["hidden fields"] != "1" || input["arguments"] != `{"pageSize":15,"query":"Hidden"}` {
		t.Fatal(input)
	}
	out := stepResult("inspect_mcp_tool", `{"name":"list_events","mode":"allow","read":true,"schema":{"type":"object","properties":{"pageSize":{"type":"integer"}},"required":["pageSize"]}}`, false, false)
	if out["parameters"] != "pageSize (integer)" || out["required"] != "pageSize" || out["name"] != "list_events" {
		t.Fatal(out)
	}
	out = stepResult("call_mcp_tool", `{"events":[{"summary":"Planning","description":"confidential","url":"https://hidden.invalid","body":"hidden","attendees":["person@example.org"]}]}`, false, false)
	if out["match 1"] != `{"summary":"Planning"}` || !(turn.Step{Kind: "tool", Name: "call_mcp_tool", Input: input, Output: out}).Valid() {
		t.Fatal(out)
	}
}

// Private work sees no owner files, apart from the one picture it describes.
func TestPrivatePictureScope(t *testing.T) {
	image := &turn.Attachment{Name: "Call picture", JPEG: []byte("jpeg")}
	for name, tc := range map[string]struct {
		request turn.Request
		ok      bool
	}{
		"describe":     {turn.Request{Role: turn.Owl, File: image}, true},
		"investigator": {turn.Request{Role: turn.Kite, File: image}, false},
		"with memory":  {turn.Request{Role: turn.Owl, File: image, Memory: &turn.MemoryScope{}}, false},
		"document":     {turn.Request{Role: turn.Owl, File: &turn.Attachment{Name: "Notes", Text: "text"}}, false},
	} {
		tc.request.Private = true
		tc.request.History = []turn.Line{{Author: "owner", Body: "{}"}}
		if _, err := validatedTranscript(tc.request, nil); (err == nil) != tc.ok {
			t.Error(name, err)
		}
	}
}
