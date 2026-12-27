package chat

import (
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
)

// Both accounts have the same resource. A search says which one it came from.
func checkLinkedAccounts(f workspaceFixture) {
	g := investigationFixture{f}
	accounts := []connector.Account{
		{ID: "google_aaaaaaaaaaaaaaaa", Label: "Studio", User: "work@example.org"},
		{ID: "google_bbbbbbbbbbbbbbbb", Label: "Personal", User: "personal@example.org"},
	}
	accounts[0].Context = connector.AccountContext{Area: "work", People: []string{"Jo Lee"}, Projects: []string{"Exhibit"}}
	accounts[1].Context = connector.AccountContext{Area: "personal"}
	for i := range accounts {
		accounts[i].Resources = []connector.Resource{{ID: "mail:same", State: "commonterm", Version: "one"}, {ID: "calendar:same", Version: "two", State: "2030-05-06T19:00:00Z – 2030-05-06T20:00:00Z busy · " + []string{"Studio review", "Private lunch"}[i]}}
		g.publish(accounts[i])
	}
	checkScopedAgenda(f, accounts)
	var connected int
	for _, c := range f.snapshot().Connections {
		if (c.ID == accounts[0].ID || c.ID == accounts[1].ID) && c.Status == "online" {
			connected++
		}
	}
	if connected != 2 {
		f.t.Fatal("missing linked accounts in the client")
	}
	j := f.send("", "Look for the venue.")
	results, err := j.searchAccounts(turn.SnapshotQuery{Source: "google", Query: "commonterm"})
	if err != nil || len(results.Entities) != 2 || results.Entities[0].Integration == results.Entities[1].Integration {
		f.t.Fatal("missing or ambiguous search result", err)
	}
	named, err := j.searchAccounts(turn.SnapshotQuery{Source: "google", Query: "Studio commonterm"})
	if err != nil || len(named.Entities) != 1 || named.Entities[0].Integration != accounts[0].ID {
		f.t.Fatal("account label lost", err)
	}
	f.complete(j, "Found it.")
}
