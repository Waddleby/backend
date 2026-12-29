package chat

import (
	"context"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

// The live web search cites inside the text and adds a tracking parameter. A
// report that uses such an address must still reach the owner, checked.
func TestTeamReportSources(t *testing.T) {
	const found = "It opens on Sunday. ([zoo.test](https://zoo.test/hours?utm_source=openai#sunday)) ([wiki](https://wiki.test/Zoo_(Bern)?utm_source=openai)).\n\nhttps://zoo.test/tickets?utm_source=openai"
	for _, c := range []struct{ name, source, want string }{
		{"cited in the text", "https://zoo.test/hours?utm_source=openai#sunday", "Go on Sunday.\nhttps://zoo.test/hours#sunday"},
		{"listed at the end", "https://zoo.test/tickets", "Go on Sunday.\nhttps://zoo.test/tickets"},
		{"in a list, with brackets", "- https://wiki.test/Zoo_(Bern)\n- https://zoo.test/tickets?utm_source=openai", "Go on Sunday.\nhttps://wiki.test/Zoo_(Bern)\nhttps://zoo.test/tickets"},
		{"found by nobody", "https://other.test/hours", "The searches are done, but"},
		{"disguised as known", "https://zoo.test/tickets?utm_source=openai@other.test", "The searches are done, but"},
		{"corrected once", "https://other.test/guide", "Go on Sunday.\nhttps://zoo.test/tickets"},
	} {
		t.Run(c.name, func(t *testing.T) {
			checked := false
			run := func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
				switch r.Team {
				case turn.Lead:
					if strings.Contains(r.History[0].Body, `"round":1`) {
						return turn.Answer{Final: `{"depth":"deep","questions":["When does it open?","What does it cost?"]}`}, nil
					}
					return turn.Answer{Final: `{"depth":"deep","questions":[]}`}, nil
				case turn.Writer:
					if c.name == "corrected once" && strings.Contains(r.History[0].Body, `"unknown":["https://other.test/guide"]`) {
						return turn.Answer{Final: "Go on Sunday.\nhttps://zoo.test/tickets"}, nil
					}
					return turn.Answer{Final: "Go on Sunday.\n" + c.source}, nil
				case turn.Check:
					checked = true
					return turn.Answer{Final: `{"unsupported":[]}`}, nil
				}
				return turn.Answer{Final: found}, nil
			}
			j := &Job{research: true, team: true}
			a, err := j.researchTeam(t.Context(), turn.Request{History: []line{{Author: "owner", Body: "Visit the zoo"}}}, run, func(_ string, st teamState) (teamState, error) {
				for i := range st.Questions {
					if st.Questions[i].body != "" {
						st.Questions[i].Report = "saved"
					}
				}
				return st, nil
			})
			if err != nil || !strings.HasPrefix(a.Final, c.want) || checked != strings.HasPrefix(c.want, "Go") {
				t.Fatalf("checked %v, %v: %s", checked, err, a.Final)
			}
			// The owner gets the notes as a document, not as the message.
			if checked == strings.Contains(j.notes, "It opens on Sunday.") || strings.Contains(a.Final, "It opens on Sunday.") {
				t.Fatalf("notes %q: %s", j.notes, a.Final)
			}
		})
	}
}
