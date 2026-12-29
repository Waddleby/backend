package inference

import (
	"slices"
	"testing"

	"waddleby.local/waddleby/turn"
)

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

// Two kinds of work can share a role or a setting and still need different
// models. A setting that an owner has saved must keep its earlier effect.
func TestModelForEachKindOfWork(t *testing.T) {
	call := turn.Request{Role: turn.Pip, Interactive: true, Difficult: true, Call: true}
	topicCall := call
	topicCall.Role = turn.Robin
	meeting := turn.Request{Role: turn.Pip, Interactive: true, Difficult: true, File: &turn.Attachment{Meeting: true}}
	attached := meeting
	attached.Call = true
	conflict := turn.Request{Role: turn.Kite, Connector: true, Stage: turn.Investigate, Difficult: true}
	writer := turn.Request{Role: turn.Kite, Team: turn.Writer, Difficult: true}
	quick := turn.Request{Role: turn.Pip, Quick: true, Call: true}
	review := turn.Request{Role: turn.Robin, Review: true, Difficult: true}
	for _, tc := range []struct {
		name          string
		own           Profiles
		request       turn.Request
		model, effort string
	}{
		{"call", nil, call, sol, "medium"},
		{"call from a topic", nil, topicCall, sol, "medium"},
		{"call ignores Pip", Profiles{"pip": {"other", "max"}}, call, sol, "medium"},
		{"call without Sol", Profiles(nil).WithEarlierCallModel(), call, astra, "high"},
		{"lookup in a call", nil, quick, "gpt-6.1-terra", "low"},
		{"chat", nil, turn.Request{Role: turn.Pip, Interactive: true}, astra, "low"},
		{"meeting notes", nil, meeting, astra, "high"},
		{"meeting notes in a call", nil, attached, astra, "high"},
		{"long review", nil, review, astra, "high"},
		{"long review, own model", Profiles{"robin": {"other", "medium"}}, review, "other", "high"},
		{"sorting", nil, turn.Request{Role: turn.Wren}, sol, "medium"},
		{"sorting, own model", Profiles{"wren": {Model: astra}}, turn.Request{Role: turn.Wren}, astra, "medium"},
		{"browser", nil, turn.Request{Role: turn.Jay}, sol, "medium"},
		{"browser, account model", Profiles{"jay": {Model: "default"}}, turn.Request{Role: turn.Jay}, astra, "medium"},
		{"ordinary check", nil, turn.Request{Role: turn.Kite, Stage: turn.Investigate}, astra, "medium"},

		{"conflict", nil, conflict, astra, "low"},
		{"conflict, all auto", Profiles{"kite": {"auto", "auto"}, "kite-complex": {"auto", "auto"}}, conflict, astra, "low"},
		{"conflict, own effort", Profiles{"kite-complex": {Effort: "max"}}, conflict, astra, "max"},
		{"conflict, own complex model", Profiles{"kite-complex": {Model: "deep"}}, conflict, "deep", "high"},
		{"conflict, own Kite model", Profiles{"kite": {Model: "plain"}}, conflict, "plain", "high"},
		{"conflict, own Kite effort", Profiles{"kite": {Effort: "high"}}, conflict, astra, "high"},
		{"conflict, off", Profiles{"kite": {Model: "plain"}, "kite-complex": {Effort: "off"}}, conflict, "plain", "medium"},
		{"report", nil, writer, astra, "high"},
		{"report, own effort", Profiles{"kite-complex": {Effort: "low"}}, writer, astra, "low"},
		{"report, own Kite model", Profiles{"kite": {"plain", "low"}}, writer, "plain", "high"},
		{"report, off", Profiles{"kite-complex": {Effort: "off"}}, writer, astra, "medium"},
	} {
		if got := tc.own.TurnProfile(tc.request); got != (Preference{tc.model, tc.effort}) {
			t.Errorf("%s: got %s %s, want %s %s", tc.name, got.Model, got.Effort, tc.model, tc.effort)
		}
	}
}

// An owner must see every model that some work needs before that work fails.
func TestModelsNameEveryKindOfWork(t *testing.T) {
	need := map[string]ModelUse{}
	for _, use := range (Profiles{"robin": {Model: sol}, "pip": {Model: sol}}).Models() {
		for _, work := range use.For {
			need[work] = use
		}
	}
	for work, model := range map[string]string{"calls": sol, "meeting notes": astra, "contradictory evidence": astra, "long project reviews": sol} {
		if need[work].Model != model {
			t.Errorf("%s: %+v", work, need[work])
		}
	}
	if only := (Profiles{"wren": {Model: astra}, "jay": {Model: astra}}).Models(); !slices.ContainsFunc(only, func(u ModelUse) bool { return u.Model == sol && u.Optional }) {
		t.Error("calls can do without Sol", only)
	}
}
