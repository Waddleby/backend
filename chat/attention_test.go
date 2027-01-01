package chat

import (
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
)

// One message can change several notification settings. Each is saved, and a
// second change of the same one cannot undo the first.
func TestSeveralSettingsDatabase(t *testing.T) {
	f := disposable(t)
	const text = "Quiet hours 22:30 to 06:30, 20 minutes before meetings, and Nora Vey and Timo Brandt are always important."
	edit := func(a agenttools.AttentionEdit) agenttools.Proposal {
		return agenttools.Proposal{Tool: "set_attention", Detail: text, Attention: &a}
	}
	all := []agenttools.Proposal{
		edit(agenttools.AttentionEdit{Mode: "quiet", Start: "22:30", End: "06:30"}),
		edit(agenttools.AttentionEdit{Mode: "meeting", Minutes: 20}),
		edit(agenttools.AttentionEdit{Mode: "priority", Person: "Nora Vey"}),
		edit(agenttools.AttentionEdit{Mode: "priority", Person: "Timo Brandt"}),
	}
	j := f.send("", text)
	j.proposals = all
	f.complete(j, "All four are set.")
	var got string
	if err := f.store.db.QueryRow(f.ctx, `SELECT quiet_start||' '||quiet_end||' '||lead_minutes||' '||(SELECT string_agg(subject,',' ORDER BY subject) FROM adaptations WHERE kind='priority' AND positive) FROM attention_settings`).Scan(&got); err != nil || !strings.HasPrefix(got, "22:30") || !strings.HasSuffix(got, "20 nora vey,timo brandt") {
		t.Fatal("not every setting was saved", got, err)
	}

	// The same subject twice, in any spelling, and a list beyond the limit.
	if again := edit(agenttools.AttentionEdit{Mode: "normal", Person: "nora vey"}); !again.Conflicts(all) {
		t.Error("one person got two rules in one turn")
	}
	account := func(n int) agenttools.Proposal {
		return edit(agenttools.AttentionEdit{Mode: "account", Account: "mcp_" + strings.Repeat("a", n+1), Area: "work"})
	}
	var accounts []agenttools.Proposal
	for n := range agenttools.AttentionLimit {
		if p := account(n); p.Conflicts(accounts) || p.Full(accounts) {
			t.Fatal("refused account", n)
		}
		accounts = append(accounts, account(n))
	}
	if !account(0).Conflicts(accounts) || !agenttools.TooMany(append(accounts, account(20))) {
		t.Error("no limit for settings")
	}
	if other := (agenttools.Proposal{Tool: "create_task", Title: "Pack"}); other.Full(accounts) || agenttools.TooMany(append(accounts, other)) {
		t.Error("settings used up the other actions")
	}
}
