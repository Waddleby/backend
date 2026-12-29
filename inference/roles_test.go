package inference

import (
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
