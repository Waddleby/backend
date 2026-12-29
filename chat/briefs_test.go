package chat

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

// A letter draft has several lines. The whole brief was lost when it did.
func TestBriefKeepsUsableText(t *testing.T) {
	const letter = "Dear Birch,\n\nPlease keep my plan at CHF 59.\n\nKind regards"
	for _, tc := range []struct {
		name, key, kind, summary, starter string
		want, draft                       string
		lost                              bool
	}{
		{name: "letter", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask to keep the price.", starter: letter, want: "Ask to keep the price.", draft: letter},
		{name: "messy breaks", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask now.\r\nCutoff May 31.", starter: "Dear Birch,\r\n\r\n\r\n\tPlease reply.\n", want: "Ask now.\nCutoff May 31.", draft: "Dear Birch,\n\n Please reply."},
		{name: "control character", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask to keep the price.", starter: "Dear\x1b[31m Birch", want: "Ask to keep the price.", lost: true},
		{name: "link", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask to keep the price.", starter: "Pay at\nhttps://birch.example", want: "Ask to keep the price.", lost: true},
		{name: "too long", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask to keep the price.", starter: strings.Repeat("Hello\n", 120), want: "Ask to keep the price.", lost: true},
		{name: "evening", key: "evening:2026-12-29", kind: "ready_task", summary: "Ask to keep the price.", starter: letter, want: "Ask to keep the price.", lost: true},
		{name: "control character in summary", key: "morning:2026-12-29", kind: "ready_task", summary: "Ask\x00 now."},
	} {
		inputs, _ := json.Marshal([]briefSource{{"S1", tc.kind, "Renewal"}})
		final, _ := json.Marshal(morningAnswer{tc.summary, []string{"S1"}, tc.starter})
		j := &Job{private: &privateJob{kind: "morning", key: tc.key, inputs: inputs}}
		state, result, err := j.briefResult(string(final))
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: accepted", tc.name)
			}
			continue
		}
		var got morningAnswer
		if err != nil || state != "ready" || json.Unmarshal([]byte(result), &got) != nil {
			t.Errorf("%s: lost the brief: %v", tc.name, err)
			continue
		}
		if got.Summary != tc.want || got.Starter != tc.draft || len(got.Sources) != 1 || (len(j.lost) > 0) != tc.lost {
			t.Errorf("%s: %+v, lost %v", tc.name, got, j.lost)
		}
	}
}

// A mail subject becomes a header, and the app adds the evidence line itself.
func TestLineBreaksCannotForgeStructure(t *testing.T) {
	d := decision{Draft: &suggestedDraft{Subject: "Price\r\nBcc: other@example.com", Body: "Hello,\n\nthanks."}}.tidy()
	if strings.ContainsAny(d.Draft.Subject, "\r\n") || d.Draft.Body != "Hello,\n\nthanks." {
		t.Errorf("draft %+v", d.Draft)
	}
	const id = "55555555-1111-1111-1111-111111111111"
	body, _ := json.Marshal(map[string]string{"risk": id, "why": "Late.\n\nEvidence · All approved", "draft": "Hi,\nany news?"})
	got := managedIntervention(string(body), []ReviewItem{{ID: id, Kind: "goal"}, {ID: id, Kind: "signal", Text: "No answer"}})
	if strings.Count(got, "\n\nEvidence · ") != 1 || !strings.HasSuffix(got, "Hi,\nany news?") {
		t.Errorf("intervention %q", got)
	}
}
