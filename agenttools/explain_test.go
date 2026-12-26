package agenttools

import (
	"strings"
	"testing"
)

func TestExplain(t *testing.T) {
	for _, tc := range []struct{ tool, args, want string }{
		{"schedule_reminder", `[]`, "must be a JSON object"},
		{"schedule_reminder", `{"detail":"Call"}`, "at is missing"},
		{"schedule_reminder", `{"detail":"Call","at":"2h","when":"now"}`, "when does not exist here. Available are at, detail, target."},
		{"schedule_reminder", `{"detail":"` + strings.Repeat("x", 241) + `","at":"2h"}`, "detail has 241 characters. At most 240"},
		{"schedule_reminder", `{"detail":5,"at":"2h"}`, "detail must be a string"},
		{"schedule_reminder", `{"detail":"Call","at":"2h","target":"Japan"}`, "target must be an ID exactly as listed, not a title"},
		{"ask_feedback", `{"detail":"Which?","choices":["One"]}`, "choices has 1 entries. Allowed are 2 to 6"},
		{"ask_feedback", `{"detail":"Which?","choices":[]}`, "choices is empty"},
		{"create_topic", `{"title":"Trip","background":"later"}`, "background must be one of none, ask, research, followup"},
		{"create_topic", `{"title":"Trip","background":"none","detail":"More"}`, "background none takes no detail"},
		{"create_topic", `{"title":"Trip","background":"research"}`, "background research needs detail"},
		{"set_attention", `{"detail":"x","attention":{"mode":"hours","days":["mon"],"start":"16:00","end":"08:30"}}`, "start must be before attention.end"},
		{"set_attention", `{"detail":"x","attention":{"mode":"hours","area":"work","days":["mon"],"start":"08:30","end":"16:00"}}`, "area does not belong to mode hours, which takes only days, start, end"},
		{"set_attention", `{"detail":"x","attention":{"mode":"work"}}`, "area needs one lower-case area"},
		{"set_attention", `{"detail":"x","attention":{"mode":"hours","days":["monday"],"start":"08:30","end":"16:00"}}`, "attention.days[0] must be one of"},
		{"capture_record", `{"record":{"kind":"ticket","title":"Rail","state":"paid","quotes":["Rail ticket"]}}`, "paid needs the amount"},
		{"capture_record", `{"record":{"kind":"ticket","title":"Rail","state":"confirmed","quotes":["Rail ticket"],"currency":"CHF"}}`, "currency needs total, paid or refunded"},
		{"capture_record", `{"record":{"kind":"ticket","title":"Rail","state":"confirmed","quotes":["Rail ticket"],"facts":[{"label":"seat"}]}}`, "record.facts[0].value is missing"},
	} {
		if _, err := Parse(tc.tool, []byte(tc.args)); err == nil {
			t.Errorf("%s accepted %s", tc.tool, tc.args)
		}
		if got := Explain(tc.tool, []byte(tc.args)); !strings.Contains(got, tc.want) {
			t.Errorf("%s %s\n got %q\nwant %q", tc.tool, tc.args, got, tc.want)
		}
	}
	// A value can hold private text. A made-up field name can too.
	for _, args := range []string{`{"detail":"x","at":"2h","target":"SECRET"}`, `{"detail":"x","at":"2h","my SECRET plan":"y"}`, `{"detail":"x","attention":{"mode":"SECRET"}}`} {
		tool := "schedule_reminder"
		if strings.Contains(args, "attention") {
			tool = "set_attention"
		}
		if got := Explain(tool, []byte(args)); got == "" || strings.Contains(got, "SECRET") {
			t.Error("repeated a value or said nothing", got)
		}
	}
	if got := Explain("schedule_reminder", []byte(`{"detail":"Call","at":"2h"}`)); got != "" {
		t.Error("explained a valid call", got)
	}
}

func TestCiteProblem(t *testing.T) {
	const text = "Rail ticket LS-902 for Bern. Total CHF 190.50 paid."
	r := Record{Kind: "ticket", Title: "Rail ticket", State: "confirmed", Quotes: []string{"Rail ticket LS-902 for Bern"}}
	if got := r.CiteProblem(text); got != "" {
		t.Fatal(got)
	}
	r.Quotes = append(r.Quotes, "Total CHF 190")
	if got := r.CiteProblem(text); !strings.Contains(got, "quotes[1] is not in the source") {
		t.Error(got)
	}
	r.Quotes = r.Quotes[:1]
	r.Facts = []RecordFact{{"total", "CHF 190.50"}}
	if got := r.CiteProblem(text); !strings.Contains(got, "facts[0].value does not appear in any of your quotes") {
		t.Error(got)
	}
}
