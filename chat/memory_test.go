package chat

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func TestExplicitRemember(t *testing.T) {
	for _, text := range []string{"remember when we met?", "Don't remember that", "Remember that train?", "She said: remember that X", "I live in Bern", "/remembered coffee"} {
		if _, ok := memoryRequest(text); ok {
			t.Fatalf("unexpected write for %q", text)
		}
	}
	for _, text := range []string{"Remember that Zürich", "Please remember that Zürich", "REMEMBER: Zürich", "/remember Zürich", "Merk dir: Zürich"} {
		if note, ok := memoryRequest(text); !ok || note != "Zürich" {
			t.Fatalf("missed %q", text)
		}
	}
	change := MemoryChange{ID: commandID, ChatID: commandID, Action: "add", Version: 1}
	for _, body := range []string{"", "  ", "a\x00b", strings.Repeat("🌞", 257)} {
		change.Body = body
		if change.valid() {
			t.Fatal("invalid note accepted")
		}
	}
}

func checkMemory(t *testing.T, ctx context.Context, s *Store, server *httptest.Server, chat string) {
	t.Helper()
	const savedID = "e1c1070e-d20f-4fda-a5ee-e76939e3ab57"
	const otherID = "e1c1070e-d20f-4fda-a5ee-e76939e3ab58"
	send := func(id, text string) {
		t.Helper()
		if _, err := s.Send(ctx, Command{CommandID: id, Body: text}, ""); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func() *MemorySnapshot {
		t.Helper()
		restarted := Store{db: s.db}
		p, err := restarted.History(ctx, Window{Forward: true, Cursor: 1 << 60, Limit: 5})
		if err != nil || p.Memory == nil {
			t.Fatal("missing memory", err)
		}
		return p.Memory
	}
	claim := func() *Job {
		t.Helper()
		j, err := s.claim(ctx)
		if err != nil || j == nil {
			t.Fatal("no turn", err)
		}
		return j
	}
	finish := func(j *Job, reply string) {
		t.Helper()
		if err := s.finish(ctx, j, reply); err != nil {
			t.Fatal(err)
		}
	}
	command := "Remember that I live in Bern"
	send("e1c1070e-d20f-4fda-a5ee-e76939e3ab59", "Earlier")
	send(savedID, command)
	send(savedID, command)
	send("e1c1070e-d20f-4fda-a5ee-e76939e3ab60", "/remember I LIVE IN BERN")
	latest, err := s.History(ctx, Window{Cursor: 1 << 62, Limit: 4})
	if err != nil || len(latest.Messages) != 4 || latest.Messages[1].MemoriesSaved != 1 || latest.Messages[3].MemoriesSaved != 0 {
		t.Fatal("remember retry or duplicate receipt", err)
	}
	m := snapshot()
	if len(m.Notes) != 1 || m.Version != 2 || m.Notes[0].SavedBy != latest.Messages[1].ID || m.Notes[0].Body != "I live in Bern" {
		t.Fatal(m)
	}
	before := claim()
	if before.history[0].Author == "memory" {
		t.Fatal("saw newer memory")
	}
	finish(before, "done")
	for i := range 17 {
		send(fmt.Sprintf("f1c1070e-d20f-4fda-a5ee-%012d", i), "Where?")
		j := claim()
		if strings.Contains(fmt.Sprint(j.history), "I live in Bern") || len(j.history) > 33 {
			t.Fatal("memory leaked into prompt", j.history)
		}
		for _, l := range j.history {
			if strings.Contains(l.Body, "Remember that") || strings.Contains(l.Body, "/remember") {
				t.Fatal("replayed a command")
			}
		}
		finish(j, "Bern")
	}
	edit := MemoryChange{ChatID: chat, ID: savedID, Version: 2, Action: "edit", Body: "I live in Zürich"}
	data, _ := json.Marshal(edit)
	peer := openFeed(t, server)
	conn := openFeed(t, server)
	req := `{"id":"` + commandID + `","method":"memory.change","params":` + string(data) + `}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(req)); err != nil {
		t.Fatal(err)
	}
	expectEvent(t, peer, "changed")
	_ = conn.CloseNow()
	r, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/chat/memory", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Waddleby-Contract", "v1")
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 64))
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	var p Page
	if res.StatusCode != 200 || json.Unmarshal(body, &p) != nil || p.Memory == nil || p.Memory.Version != 3 || p.Memory.Notes[0].SavedBy != "" || p.Memory.Notes[0].Body != edit.Body {
		t.Fatal(string(body))
	}
	mutate := func(c MemoryChange, want error) {
		t.Helper()
		b, _ := json.Marshal(c)
		_, err := s.ChangeMemory(ctx, b)
		if !errors.Is(err, want) {
			t.Fatal("mutation", c.Action, err, want)
		}
	}
	edit.Body = "Stale device"
	mutate(edit, ErrMemoryStale)
	send("e1c1070e-d20f-4fda-a5ee-e76939e3ab61", "Now?")
	j := claim()
	if !slices.Equal(withoutWorkspace(j.history), []line{{Author: "owner", Body: "Now?"}}) {
		t.Fatal("stale context", j.history)
	}
	forget := MemoryChange{ChatID: chat, ID: savedID, Action: "forget", Version: 3}
	mutate(forget, nil)
	mutate(forget, nil)
	finish(j, "Zürich")
	send(savedID, command)
	if m := snapshot(); len(m.Notes) != 0 || m.Version != 4 {
		t.Fatal("resurrected", m)
	}
	send(otherID, "What city?")
	j = claim()
	if !slices.Equal(withoutWorkspace(j.history), []line{{Author: "owner", Body: "What city?"}}) {
		t.Fatal("forgotten note leaked", j.history)
	}
	finish(j, "Unknown")
	add := MemoryChange{ChatID: chat, ID: savedID, Action: "add", Version: 4, Body: "Train"}
	mutate(add, nil)
	mutate(add, nil)
	add.Version = 5
	add.ID = otherID
	mutate(add, ErrMemoryDuplicate)
	add.Body = strings.Repeat("\x01", 1024)
	mutate(add, nil)
	add.Version = 6
	add.ID = commandID
	add.Body = strings.Repeat("\x02", 1024)
	mutate(add, ErrMemoryFull)
	first, second := newID(), newID()
	send(first, "Check my route")
	mutate(MemoryChange{ChatID: chat, ID: otherID, Action: "forget", Version: 6}, nil)
	send(second, "What should I pack?")
	mutate(MemoryChange{ChatID: chat, ID: savedID, Action: "forget", Version: 7}, nil)
	j = claim()
	if cursor, _ := s.prepare(ctx, j); j.id != first || cursor != j.seq {
		t.Fatal("second forget erased the earlier steering boundary")
	}
	finish(j, "Route checked")
	j = claim()
	if j.id != second {
		t.Fatal("expected a separate packing turn")
	}
	finish(j, "Bring a raincoat")
	mutate(MemoryChange{ChatID: chat, ID: savedID, Action: "add", Body: "Train", Version: 8}, nil)

}

func TestProfilePage(t *testing.T) {
	for _, tc := range []struct {
		note Note
		page string
	}{
		{Note{Origin: "owner", Category: "about"}, "account"},
		{Note{Origin: "owner", Category: "communication"}, "assistant"},
		{Note{Origin: "owner", Category: "identity"}, "assistant"},
		{Note{Origin: "suggestion", Category: "about"}, ""},
		{Note{Origin: "owner", Category: "communication", Area: "work"}, ""},
		{Note{Origin: "owner", Category: "identity", Disputed: true}, ""},
		{Note{Origin: "owner", Category: "core"}, ""},
	} {
		if tc.note.profilePage(true) != tc.page || tc.note.profilePage(false) != "" {
			t.Error("wrong profile destination", tc.note.Category)
		}
	}
}
