package inference

import (
	"slices"
	"testing"

	"waddleby.local/waddleby/turn"
)

func TestReadBrowser(t *testing.T) {
	const known, other = "55555555-1111-1111-1111-111111111111", "66666666-1111-1111-1111-111111111111"
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Browsed: true, History: []turn.Line{
		{Author: "workspace", Body: `{"currentTopic":"Main Chat","initiative":"Balanced","browser":{"available":false,"sessions":[{"id":"` + known + `"}]}}`}, {Author: "owner", Body: "Which one was cheapest?"}}}
	var asked []string
	r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		asked = append(asked, q.Source+" "+q.Query)
		return turn.SnapshotPage{Total: 1, Entities: []turn.SnapshotItem{{ID: q.Query, State: "Seven deals"}}}, nil
	}
	var trace Trace
	if _, err := Replay(t.Context(), r, Options{Trace: &trace}, []Call{
		{Tool: "read_browser", Args: []byte(`{"id":"` + known + `"}`)}, {Tool: "read_browser", Args: []byte(`{"id":"` + other + `"}`)}}); err != nil {
		t.Fatal(err)
	}
	// Only a session that this conversation lists can be read.
	if !slices.Equal(asked, []string{"browser " + known}) || len(trace.Rejected) != 1 {
		t.Fatal(asked, trace.Rejected)
	}
}
