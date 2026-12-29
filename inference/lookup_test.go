package inference

import (
	"context"
	"slices"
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
