package chat

import (
	"testing"
	"time"
)

// A snapshot left out by mistake would leave old data on screen.
func TestOmitWorkspace(t *testing.T) {
	read := func(known string, change func(*Workspace)) Page {
		t.Helper()
		w := &Workspace{Version: 7, Topics: []WorkTopic{{ID: "trip", Title: "Trip"}}, Connections: []Connection{{ID: "google"}}}
		if change != nil {
			change(w)
		}
		p := Page{Workspace: w}
		if err := p.OmitWorkspace(known); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := read("", nil)
	if first.Workspace == nil || first.WorkspaceUpdate != nil || first.WorkspaceTag == "" {
		t.Fatalf("a client without a tag needs the snapshot: %+v", first)
	}
	now := time.Now()
	same := read(first.WorkspaceTag, func(w *Workspace) { w.Version, w.Connections[0].LastRead = 9, &now })
	if u := same.WorkspaceUpdate; same.Workspace != nil || u == nil || u.Version != 9 || len(u.Connections) != 1 || u.Connections[0].LastRead == nil {
		t.Fatalf("a read of an account sends the snapshot again: %+v", same)
	}
	// Expiry changes the content without a new version.
	if p := read(first.WorkspaceTag, func(w *Workspace) { w.Topics = nil }); p.Workspace == nil || p.WorkspaceUpdate != nil || p.WorkspaceTag == first.WorkspaceTag {
		t.Fatalf("changed content was left out: %+v", p)
	}
}
