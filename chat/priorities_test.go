package chat

import (
	"encoding/json/v2"
	"testing"
	"time"
)

func TestPriorityBoundary(t *testing.T) {
	now := time.Date(2027, 1, 6, 9, 0, 0, 0, time.UTC)
	var offers []Opportunity
	for _, kind := range []string{"opening", "meeting", "reply", "followup", "overlap", "conflict"} {
		offers = append(offers, suggestion(kind, "main", kind, kind, "fact", "reason", "source", "draft"))
	}
	offers = append(offers, suggestion("task", "another", "hidden", "Private project", "", "", "", ""))
	groups := groupsForDay(offers, now)
	if len(groups) != 2 || len(groups[0].rows) != 6 {
		t.Fatal("lost candidate or mixed scopes")
	}
	g := groups[0]
	raw, _ := json.Marshal(g.evidence)
	j := privateJob{inputs: raw}
	for _, bad := range []string{`{}`, `{"choices":[{"source":"S8","priority":4}]}`, `{"choices":[{"source":"S2","priority":1},{"source":"S2","priority":5}]}`, `{"choices":[{"source":"S3","priority":5,"tool":"send"}]}`} {
		if _, _, err := j.priorityResult(bad); err == nil {
			t.Fatal("invalid recommendation accepted")
		}
	}
	for i, v := range g.rows {
		if v.Kind != "conflict" {
			continue
		}
		_, data, e := j.priorityResult(`{"choices":[{"source":"` + g.evidence[i].ID + `","priority":5}]}`)
		if e != nil {
			t.Fatal(e)
		}
		picked := g.selectRows(data)
		if len(picked) != 1 || picked[0].Kind != "conflict" {
			t.Fatal("fixed order overrode recommendation")
		}
	}
	if len(g.selectRows(`{"choices":[]}`)) != 0 {
		t.Fatal("ignored abstention")
	}
	offers[0].Evidence = "The remaining window shrank by a minute"
	if groupsForDay(offers, now.Add(time.Minute))[0].key != g.key {
		t.Fatal("moving clock invalidated opening")
	}
	offers[0].dismissed = 1
	if groupsForDay(offers, now)[0].key != g.key {
		t.Fatal("unrelated feedback invalidated active result")
	}
}
