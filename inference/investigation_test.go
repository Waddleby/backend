package inference

import (
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

// Background stages can read evidence. They never write.
func TestInvestigationReadsOnly(t *testing.T) {
	r := turn.Request{Role: turn.Wren, Connector: true, Stage: turn.Route, History: []turn.Line{{Author: "owner", Body: "Compare studio dates"}}}
	route, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil || len(route.Tools) != 0 {
		t.Fatal("routing needs no tools", err)
	}
	r.Role, r.Stage = turn.Kite, turn.Investigate
	r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
		if q.Source != "google" || q.Query != "Studio" || q.Offset != 0 {
			t.Fatal(q)
		}
		return turn.SnapshotPage{Entities: []turn.SnapshotItem{{Citation: "e_34", State: "Studio on Wednesday"}}}, nil
	}
	s, err := NewPlanSession(t.Context(), r, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Call(Call{"search_evidence", []byte(`{"source":"google","query":"Studio","offset":0}`)}, 1)
	if err != nil || !strings.Contains(got, "e_34") || s.Answer().Metrics.Reads != 1 {
		t.Fatal(got, err)
	}
	if _, err := s.Call(Call{"connector_write", []byte(`{"integration":"google","operation":"create_email","destination":"x@example.org","title":"Changed","detail":"Do it"}`)}, 1); err == nil || len(s.Answer().Proposals) > 0 {
		t.Fatal("background stage requested a write")
	}
}
