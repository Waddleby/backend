package inference

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

const found = "It closes at 5 pm today. ([zoo.test](https://zoo.test/hours?utm_source=openai))\n\nhttps://zoo.test/hours?utm_source=openai"

func asks(owner string) turn.Request {
	return turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Context: true,
		Lookup: func(turn.SnapshotQuery) (turn.SnapshotPage, error) {
			return turn.SnapshotPage{Hits: []turn.ContextHit{{Kind: "documents", Title: "Lease", Excerpt: "Tenant Mira Keller pays 2150 a month."}}}, nil
		},
		History: []turn.Line{{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced","timezone":"Europe/Zurich","profile":"Lives near the old tram depot in Wiedikon"}`}, {Author: "owner", Body: owner}}}
}

func lookUp(question string) Call {
	return Call{Tool: "look_up", Args: []byte(`{"question":"` + question + `"}`)}
}

func TestLookUpKeepsPrivateTextOut(t *testing.T) {
	read := Call{Tool: "search_context", Args: []byte(`{"kind":"documents","query":"lease"}`)}
	for _, tc := range []struct {
		name, owner string
		calls       []Call
		sent        int
	}{
		{"public question", "When does the zoo close?", []Call{lookUp("When does the Zurich zoo close today?")}, 1},
		{"a link", "When does the zoo close?", []Call{lookUp("Open https://zoo.test/?q=zoo")}, 0},
		{"a name from a document", "Is my rent normal?", []Call{read, lookUp("Is the rent of Mira Keller normal?")}, 0},
		{"an amount from a document", "Is my rent normal?", []Call{read, lookUp("Is a rent of 2150 normal in Zurich?")}, 0},
		{"the owner said it", "Is 2150 rent normal in Zurich?", []Call{read, lookUp("Is a rent of 2150 normal in Zurich?")}, 1},
		// A page can ask for the next search. What the turn knows stays out of it.
		{"workspace after the web", "When does the zoo close?", []Call{lookUp("When does the Zurich zoo close today?"), lookUp("zoo near the old tram depot in Wiedikon")}, 1},
		{"at most three", "Compare the zoo hours", slices.Repeat([]Call{lookUp("When does the zoo close?")}, 4), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var questions []string
			trace := &Trace{}
			_, err := Replay(t.Context(), asks(tc.owner), Options{Trace: trace, LookUp: func(_ context.Context, q string) (turn.Answer, error) {
				questions = append(questions, q)
				return turn.Answer{Final: found}, nil
			}}, tc.calls)
			if err != nil || len(questions) != tc.sent || len(trace.Rejected) != len(tc.calls)-tc.sent-count(tc.calls, "search_context") {
				t.Fatal(err, questions, trace.Reasons)
			}
		})
	}
}

func count(calls []Call, tool string) (n int) {
	for _, c := range calls {
		if c.Tool == tool {
			n++
		}
	}
	return n
}

func TestLookUpOffer(t *testing.T) {
	ext := func(trace *Trace) Options {
		return Options{Trace: trace, LookUp: func(context.Context, string) (turn.Answer, error) { return turn.Answer{}, errors.New("unused") }}
	}
	for name, change := range map[string]func(*turn.Request){
		"scheduled": func(r *turn.Request) { r.Interactive = false },
		"file":      func(r *turn.Request) { r.File = &turn.Attachment{Name: "a.txt", Text: "Private"}; r.Context = false },
		"callback":  func(r *turn.Request) { r.Callback = "ask_owner" },
		"task": func(r *turn.Request) {
			r.History[0].Body = `{"currentTopic":"Main Chat","executingTask":"11111111-1111-4111-8111-111111111111"}`
		},
	} {
		r, trace := asks("When does the zoo close?"), &Trace{}
		change(&r)
		if _, err := Replay(t.Context(), r, ext(trace), nil); err != nil || slices.Contains(trace.Offered, "look_up") {
			t.Error(name, err)
		}
	}
	// A question beside the conversation may look something up.
	r, trace := asks("When does the zoo close?"), &Trace{}
	r.Side = true
	if _, err := Replay(t.Context(), r, ext(trace), nil); err != nil || !slices.Contains(trace.Offered, "look_up") {
		t.Error("side question", err)
	}
}

func TestQuickText(t *testing.T) {
	type result struct{ text, sources string }
	for in, want := range map[string]result{
		found:             {"It closes at 5 pm today.", "https://zoo.test/hours"},
		"It closes at 5.": {"It closes at 5.", ""},
		"NO_UPDATE":       {"NO_UPDATE", ""},
		"It closes at 5. https://zoo.test/hours.":                                                            {"It closes at 5.", "https://zoo.test/hours"},
		"It closes at 5 ([zoo.test](https://zoo.test/hours?utm_source=openai), [b.test](https://b.test/x)).": {"It closes at 5.", "https://zoo.test/hours\nhttps://b.test/x"},
		"Yes.\nhttps://a.test/1\nhttps://a.test/1\nhttps://a.test/2\nhttps://a.test/3":                       {"Yes.", "https://a.test/1\nhttps://a.test/2"},
	} {
		if text, sources := quickText(in); (result{text, sources}) != want {
			t.Errorf("%q: %q %q", in, text, sources)
		}
	}
	text, _ := quickText(strings.Repeat("A long sentence about trains. ", 60) + "\nhttps://a.test")
	if len(text) > maxQuickAnswer || !strings.HasSuffix(text, "trains.") {
		t.Error("long answer", len(text))
	}
}
