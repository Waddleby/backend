package t3code

import (
	"strings"
	"testing"
	"time"
)

func TestOrigin(t *testing.T) {
	for address, want := range map[string]string{
		"https://Studio.example/mcp": "https://studio.example", "https://studio.example/": "https://studio.example", "http://127.0.0.1:3773/mcp": "http://127.0.0.1:3773",
		"http://studio.lan:3773": "", "https://studio.example/other": "", "https://user@studio.example": "", "https://studio.example/mcp?x=1": "", "ftp://studio.example": "", "": "",
	} {
		if got := Origin(address); got != want {
			t.Errorf("%q: %q", address, got)
		}
	}
}

func TestModelName(t *testing.T) {
	for id, want := range map[string]string{"claude-opus-5-6": "Claude Opus 5.6", "claude-haiku-5-5-20260901": "Claude Haiku 5.5", "claude-opus-5-6[1m]": "Claude Opus 5.6", "gpt-5.5": "GPT-5.5", "kimi-k3": "kimi-k3", "claude-next": "claude-next", "": ""} {
		if got := modelName(id); got != want {
			t.Errorf("%q: %q", id, got)
		}
	}
}

func TestCardIsPlainAndBounded(t *testing.T) {
	state := "open"
	r := Row{ID: "mcp:1", Title: "Fix\u202e it\n now", Status: "completed", Run: "r1", Model: "gpt-5.5",
		Pulls: []pull{{Number: 1, URL: "javascript:alert(1)"}, {Number: 2, URL: "https://github.com/a/b/pull/2", State: &state}}}
	done := time.Date(2031, 5, 3, 10, 30, 0, 5, time.UTC)
	card := r.Card("t3code_0123456789abcdef", "studio", "north-app", []Run{{ID: "r1", Requested: done.Add(-time.Hour), Completed: &done}}, strings.Repeat("ä", 900))
	if !card.Valid() || card.Title != "Fix it now" || card.PullRequest.Number != 2 || len([]rune(card.Said)) != 400 || card.State != "finished" || card.Until == nil {
		t.Fatalf("%+v", card)
	}
	// Times of an older run say nothing about this one.
	if card = r.Card("t3code_0123456789abcdef", "studio", "north-app", []Run{{ID: "r0", Requested: done}}, ""); card.Since != nil {
		t.Fatal(card.Since)
	}
	for want, row := range map[string]Row{
		"question": {Waiting: true, Questions: []string{"q"}, Status: "running"}, "approval": {Waiting: true, Status: "running"}, "working": {Background: []any{1}, Status: "completed"},
		"stopped": {Status: "interrupted"}, "failed": {Status: "failed"}, "idle": {Status: "rolled_back"},
	} {
		if got := row.State(); got != want {
			t.Errorf("%s: %s", want, got)
		}
	}
}
