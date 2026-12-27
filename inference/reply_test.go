package inference

import (
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestTranscriptBounds(t *testing.T) {
	owner := turn.Line{Author: "owner", Body: "hello"}
	full := slices.Repeat([]turn.Line{owner}, 33)
	if _, err := transcript(full, 16<<10); err != nil {
		t.Fatal("valid full history rejected", err)
	}
	for _, bad := range [][]turn.Line{
		nil, append(full, owner), {{Author: "memory", Body: `["I live in Zurich"]`}, owner}, {{Author: "owner", Body: " "}}, {{Author: "owner", Body: "x\x00y"}}, {{Author: "owner", Body: "\xff"}},
		{{Author: "assistant", Body: "oops"}}, {{Author: "system", Body: "bad"}, {Author: "owner", Body: "ok"}},
		{{Author: "owner", Body: strings.Repeat("a", 16<<10+1)}},
		{{Author: "assistant", Body: strings.Repeat("a", 64<<10)}, {Author: "owner", Body: "a"}},
	} {
		if _, err := transcript(bad, 16<<10); err == nil {
			t.Errorf("accepted invalid transcript with %d lines", len(bad))
		}
	}
}

func TestAttachmentScope(t *testing.T) {
	file := &turn.Attachment{Name: "room.jpg", JPEG: []byte{255, 216, 255}}
	r := turn.Request{File: file, Connector: true, History: []turn.Line{{Author: "owner", Body: "read"}}}
	if _, err := NewPlanSession(t.Context(), r, Options{}, nil); err == nil || !strings.Contains(err.Error(), "attachment") {
		t.Fatal("leaked image", err)
	}
	largest := turn.Attachment{Name: "1.jpg", JPEG: make([]byte, 384<<10)}
	r = turn.Request{Role: turn.Pip, Interactive: true, History: r.History}
	for _, c := range []struct {
		name string
		more []turn.Attachment
		ok   bool
	}{
		{"six images", slices.Repeat([]turn.Attachment{largest}, 5), true},
		{"seven images", slices.Repeat([]turn.Attachment{largest}, 6), false},
		{"document", []turn.Attachment{{Name: "a.txt", Text: "text"}}, false},
		{"oversized", []turn.Attachment{{Name: "a.jpg", JPEG: make([]byte, 384<<10+1)}}, false},
	} {
		first := largest
		first.More = c.more
		r.File = &first
		if _, err := NewPlanSession(t.Context(), r, Options{}, nil); (err == nil) != c.ok {
			t.Error(c.name, err)
		}
	}
}

func research(t *testing.T) (*PlanSession, turn.Request) {
	t.Helper()
	r := turn.Request{Role: turn.Kite, Research: true, History: []turn.Line{{Author: "owner", Body: "Trains"}}}
	s, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}

func TestResearchSites(t *testing.T) {
	var reported, queries []string
	r := turn.Request{Role: turn.Kite, Research: true, History: []turn.Line{{Author: "owner", Body: "Trains"}},
		Search: func(q []string) { queries = append(queries, q...) }, Visit: func(host string) { reported = append(reported, host) }}
	s, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{
		`{"type":"search","query":"weather","url":"https://candidate.test"}`,
		`{"type":"search","queries":["weather","Tokyo weather","春の天気"]}`,
		`{"type":"openPage","url":"https://Rail.test/path?q=private"}`,
		`{"type":"findInPage","url":"https://rail.test/times","pattern":"private"}`,
		`{"type":"openPage","url":"https://name@restricted.test"}`,
		`{"type":"openPage","url":"http://127.0.0.1"}`,
		`{"type":"findInPage","url":"https://weather.test/day"}`,
	} {
		if err := s.Web("web", []byte(action)); err != nil {
			t.Fatal(err)
		}
	}
	a := s.Answer()
	if err := s.Validate("Train\nhttps://citation.test/train"); err != nil || !slices.Equal(queries, []string{"weather", "Tokyo weather", "春の天気"}) || !slices.Equal(a.Queries, queries) || !slices.Equal(reported, []string{"rail.test", "weather.test"}) || !slices.Equal(reported, a.Sites) {
		t.Fatal(err, reported, a.Sites)
	}
	var names []string
	for _, step := range a.Steps {
		if !step.Valid() {
			t.Fatal("unexpected trace label", step)
		}
		if step.Kind == "web" {
			names = append(names, step.Name)
		}
	}
	if !slices.Equal(names, []string{"web_search", "web_search", "open_page", "find_in_page", "open_page", "open_page", "find_in_page"}) {
		t.Fatal(names)
	}
}

func TestResearchIsolation(t *testing.T) {
	for _, tc := range []struct {
		search bool
		body   string
		ok     bool
	}{
		{true, "Train\nhttps://example.org/train", true},
		{false, "NO_UPDATE", true},
		{false, "Train\nhttps://example.org/train", false},
		{true, "Train", false},
		{true, "Train\nhttps://a@b.com", false},
	} {
		s, _ := research(t)
		if len(s.Tools) != 0 {
			t.Fatal("private tools in public research")
		}
		if tc.search {
			if err := s.Web("web", []byte(`{"type":"search","query":"trains"}`)); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Validate(tc.body); (err == nil) != tc.ok {
			t.Fatalf("%s: %v", tc.body, err)
		}
	}
	_, r := research(t)
	r.Research = false
	s, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Web("web", []byte(`{"type":"search","query":"trains"}`)) == nil {
		t.Fatal("searched outside research")
	}
}

// Untrusted conversation text must never become part of the fixed base.
// Owner guidance cannot cross into scheduled work or shared role prompts.
func TestBaseInstructionScope(t *testing.T) {
	const owner = "fixture text belonging to the owner"
	for _, tc := range []struct {
		name    string
		request turn.Request
		want    string
	}{
		{"chat", turn.Request{Role: turn.Pip, Interactive: true, Tools: true}, "chat"},
		{"topic file", turn.Request{Role: turn.Robin, Interactive: true, Tools: true, File: &turn.Attachment{Text: owner}}, "chat"},
		{"router", turn.Request{Role: turn.Wren, Connector: true, Stage: turn.Route}, "classifier"},
		{"scheduled", turn.Request{Role: turn.Robin}, ""},
		{"private", turn.Request{Role: turn.Kite, Private: true}, "analysis"},
		{"review", turn.Request{Role: turn.Robin, Review: true}, "analysis"},
		{"investigate", turn.Request{Role: turn.Kite, Connector: true, Stage: turn.Investigate}, "analysis"},
		{"handoff", turn.Request{Role: turn.Pip, Interactive: true, Callback: "wake_parent"}, ""},
		{"public", turn.Request{Role: turn.Kite, Research: true}, ""},
	} {
		tc.request.History = []turn.Line{{Author: "owner", Body: owner}}
		s := newSession(tc.request, Options{})
		p, err := s.threadParams(owner)
		if err != nil {
			t.Fatal(tc.name, err)
		}
		base, _ := p["baseInstructions"].(string)
		got := ""
		switch {
		case base != "" && base == chatBase:
			got = "chat"
		case base != "" && base == analysisBase:
			got = "analysis"
		case base != "":
			got = "classifier"
		}
		if got != tc.want || strings.Contains(base, owner) {
			t.Errorf("%s: unexpected base instruction scope %q", tc.name, got)
		}
		wantTools := tc.request.Tools || tc.request.Stage == turn.Investigate
		if s.metrics.ContextBytes != len(owner) || s.metrics.InstructionBytes == 0 || (s.metrics.ToolBytes > 0) != wantTools {
			t.Errorf("%s: invalid prompt metrics %+v", tc.name, s.metrics)
		}
	}
}
