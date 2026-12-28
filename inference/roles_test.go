package inference

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestRoleProfiles(t *testing.T) {
	for _, tc := range []struct {
		role              turn.Role
		hard, interactive bool
		effort            string
	}{
		{turn.Pip, false, true, "low"},
		{turn.Pip, true, true, "high"},
		{turn.Robin, true, true, "high"},
		{turn.Pip, false, false, "low"},
		{turn.Robin, false, true, "medium"},
		{turn.Robin, false, false, "medium"},
		{turn.Wren, false, false, "low"},
		{turn.Owl, false, false, "low"},
		{turn.Kite, false, false, "medium"},
		{turn.Kite, true, false, "high"},
		{turn.Lark, false, false, "medium"},
	} {
		r := turn.Request{Role: tc.role, Difficult: tc.hard, Interactive: tc.interactive}
		model := "gpt-6.3-astra"
		if tc.role == turn.Wren {
			model = "gpt-6.2-sol"
		}
		if got := (Profiles{}).TurnProfile(r); got.Model != model || got.Effort != tc.effort {
			t.Errorf("%+v got %+v", tc, got)
		}
	}
}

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
	for _, bad := range []Profiles{{"chat": {}}, {"look-up": {Model: "own"}}, {"pip": {Model: "not a model"}}, {"robin": {Effort: "off"}}, {"owl": {Effort: "always"}}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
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

func TestScopedCapabilities(t *testing.T) {
	for _, tc := range []struct {
		s                session
		expected, absent string
	}{
		{session{role: turn.Wren, memory: &turn.MemoryScope{Books: []string{"global"}}}, "memory_search", "start_worker"},
		{session{role: turn.Kite, private: true, memory: &turn.MemoryScope{Refs: []string{"revision"}}}, "memory_read", "memory_search"},
		{session{role: turn.Kite, stage: turn.Investigate, memory: &turn.MemoryScope{Books: []string{"global"}}}, "search_evidence", "create_task"},
		{session{role: turn.Owl, private: true}, "", "dynamicTools"},
		{session{role: turn.Lark, private: true}, "", "dynamicTools"},
	} {
		tc.s.trace = &Trace{}
		if tc.s.memory != nil {
			tc.s.recall = func(turn.MemoryQuery) (turn.MemoryPage, error) { panic("unexpected prefetch") }
		}
		if _, err := tc.s.threadParams("synthetic"); err != nil {
			t.Fatal(err)
		}
		offered := tc.s.trace.Offered
		if tc.expected == "" && len(offered) > 0 || tc.expected != "" && !slices.Contains(offered, tc.expected) || slices.Contains(offered, tc.absent) {
			t.Errorf("unexpected capabilities for %s: check %q or %q", tc.s.role, tc.expected, tc.absent)
		}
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

func TestOpenedPictureReachesModel(t *testing.T) {
	const ref = "046467dd-c16a-4c5d-9660-1b8066946222"
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Context: true, History: []turn.Line{{Author: "owner", Body: "What did the label say?"}},
		Lookup: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			if q.Source != "context/open" || q.Query != ref {
				return turn.SnapshotPage{}, nil
			}
			return turn.SnapshotPage{Hits: []turn.ContextHit{{Ref: ref, Kind: "pictures", Excerpt: "A router.", JPEG: []byte("jpeg bytes")}}}, nil
		}}
	p, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	text, err := p.Call(Call{"read_context", []byte(`{"ref":"` + ref + `"}`)}, 1)
	if err != nil || !strings.Contains(text, "A router.") || strings.Contains(text, "jpeg") ||
		!slices.Equal(p.Images, []string{jpegURL([]byte("jpeg bytes"))}) {
		t.Fatal("wrong picture result", text, p.Images, err)
	}
	if _, err := p.Call(Call{"search_context", []byte(`{"kind":"pictures","query":"label"}`)}, 1); err != nil || len(p.Images) != 0 {
		t.Fatal("kept an earlier picture", err)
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
