package chat

import (
	"bytes"
	"cmp"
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
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Rewording keeps a conversation. Forgetting, including a note reworded before,
// must stay complete on every path that can bring old messages back.
func TestForgettingDatabase(t *testing.T) {
	f := projectFixture(disposable(t))
	s, ctx := f.store, f.ctx
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	trip, home := newID(), newID()
	f.do(WorkChange{CommandID: trip, Action: "create_topic", Title: "Lisbon"}, nil)
	f.do(WorkChange{CommandID: home, Action: "create_topic", Title: "Balcony"}, nil)
	book := func(topic string) *MemorySnapshot {
		t.Helper()
		m, err := readMemory(ctx, s.db, cmp.Or(topic, f.chat))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	change := func(topic string, c MemoryChange) {
		t.Helper()
		c.ChatID, c.TopicID, c.Version = f.chat, topic, book(topic).Version
		data, _ := json.Marshal(c)
		if _, err := s.ChangeMemory(ctx, data); err != nil {
			t.Fatal(c.Action, err)
		}
	}
	// Everything that can carry an old message into a prompt.
	talk := func(topic string) string {
		t.Helper()
		j := f.send(topic, "The harbour hotel is out because of the stairs.")
		j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Harbour plan", Detail: "Harbour hotel ruled out"}}
		f.complete(j, "Noted, no harbour hotel.")
		exec(`INSERT INTO conversation_summaries(topic_id,from_seq,through_seq,covered,points)
 SELECT $1,e.seq,e.seq,summary_covers($1,e.seq,e.seq),'[{"text":"The harbour hotel is out.","date":"2030-01-01"}]' FROM chat_entries e WHERE message_id=$2
 ON CONFLICT(topic_id) DO UPDATE SET from_seq=excluded.from_seq,through_seq=excluded.through_seq,covered=excluded.covered,points=excluded.points`, topic, j.id)
		return j.id
	}
	paths := func(topic string) map[string]bool {
		t.Helper()
		seen := map[string]bool{}
		j := f.send(topic, "What did we rule out?")
		for _, l := range j.history {
			seen["prompt"] = seen["prompt"] || l.Author != "workspace" && strings.Contains(l.Body, "harbour")
			seen["workspace"] = seen["workspace"] || l.Author == "workspace" && strings.Contains(strings.ToLower(l.Body), "harbour")
		}
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			for _, kind := range []string{"conversation", "documents", "timeline"} {
				page, err := r.Lookup(turn.SnapshotQuery{Source: "context/" + kind, Query: "harbour"})
				if err != nil {
					t.Error(kind, err)
				}
				seen[kind] = len(page.Hits) > 0
			}
			return turn.Answer{Final: "Checked."}, nil
		}, nil)
		lines, err := recentLines(ctx, s.db, topic, time.Now(), time.Hour, 1<<62)
		if err != nil {
			t.Fatal(err)
		}
		seen["call"] = strings.Contains(fmt.Sprint(lines), "harbour")
		var review bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM dream_material WHERE topic_id=$1 AND body ILIKE '%harbour%')", topic).Scan(&review); err != nil {
			t.Fatal(err)
		}
		seen["review"] = review
		return seen
	}
	expect := func(what, topic string, want bool) {
		t.Helper()
		for path, got := range paths(topic) {
			if got != want {
				t.Errorf("%s: %s shows the conversation: %v", what, path, got)
			}
		}
	}
	corrected := func(topic string) (string, []profileEntry) {
		t.Helper()
		j := f.send(topic, "Where do I live?")
		var view struct {
			Corrected []profileEntry `json:"correctedNotes"`
		}
		if err := json.Unmarshal([]byte(j.history[0].Body), &view); err != nil {
			t.Fatal(err)
		}
		f.complete(j, "Checked.")
		return j.history[0].Body, view.Corrected
	}

	city, style, local := newID(), newID(), newID()
	change("", MemoryChange{Action: "add", ID: city, Body: "I live in Bern", Category: "home"})
	change("", MemoryChange{Action: "add", ID: style, Body: "Written replies\nLevel of detail: Detailed.", Category: "communication"})
	change(trip, MemoryChange{Action: "add", ID: local, Body: "We need two rooms", Category: "project"})
	before := talk(trip)
	talk(home)

	change("", MemoryChange{Action: "edit", ID: city, Body: "I live in Basel"})
	change("", MemoryChange{Action: "edit", ID: style, Body: "Written replies\nLevel of detail: Brief."})
	change("", MemoryChange{Action: "forget", ID: style})
	change(trip, MemoryChange{Action: "edit", ID: local, Body: "We need three rooms"})
	expect("reworded", trip, true)
	body, notes := corrected(trip)
	if len(notes) != 2 || notes[0].Text != "We need three rooms" || notes[1].Text != "I live in Basel" || notes[1].Corrected == "" || notes[1].Since != 1 || strings.Contains(body, "Bern") {
		t.Fatal("the prompt lacks the correction or repeats the old wording", notes)
	}
	if body, notes = corrected(home); len(notes) != 1 || strings.Contains(body, "three rooms") {
		t.Fatal("a topic note left its topic", notes)
	}
	// Owl never offers the old version from messages before the correction.
	after := talk(trip)
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		for source, want := range map[string]bool{before: true, after: false} {
			if old, err := correctedSince(ctx, tx, trip, "I live near the river in Bern", []string{source}); err != nil || old != want {
				return fmt.Errorf("outdated %v, want %v: %w", old, want, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A misquoted correction pauses its matches and keeps the conversation.
	talk(trip)
	if _, err := s.Send(ctx, Command{CommandID: newID(), TopicID: trip, Body: "/correct three => We need four rooms"}, ""); err != nil {
		t.Fatal(err)
	}
	if m := book(trip); !m.Notes[0].Disputed {
		t.Fatal("ambiguous note still in use")
	}
	expect("misquoted correction", trip, true)
	if _, err := s.Send(ctx, Command{CommandID: newID(), TopicID: trip, Body: "/forget three"}, ""); err != nil {
		t.Fatal(err)
	}
	expect("/forget of a paused note", trip, false)
	talk(trip)

	// Forgetting a reworded topic note reaches its own topic and no other.
	change(trip, MemoryChange{Action: "forget", ID: local})
	expect("forgotten in the topic", trip, false)
	expect("forgotten elsewhere", home, true)

	// A note derived from the old wording is gone after an edit. Forgetting the
	// note later still hides what the other notebook's conversations say.
	source, derived := newID(), newID()
	change(home, MemoryChange{Action: "add", ID: source, Body: "I prefer quiet harbours", Category: "travel"})
	change("", MemoryChange{Action: "add", ID: derived, Body: "I like quiet harbours", Category: "travel"})
	exec("UPDATE memory_records d SET sources=ARRAY[n.ref] FROM memory_records n WHERE d.id=$1 AND n.id=$2", derived, source)
	talk(trip)
	change(home, MemoryChange{Action: "edit", ID: source, Body: "I prefer quiet lakes"})
	if slices.ContainsFunc(book("").Notes, func(n Note) bool { return n.ID == derived }) {
		t.Fatal("a derived note kept the old wording")
	}
	expect("reworded source", trip, true)
	change(home, MemoryChange{Action: "forget", ID: source})
	expect("forgotten source", trip, false)
	expect("forgotten source", home, false)

	// Moving a note to another area is a privacy change, whatever its wording.
	exec(`UPDATE attention_settings SET areas=areas||'{"family":{}}'::jsonb`)
	talk(trip)
	change("", MemoryChange{Action: "edit", ID: city, Body: "I live in Chur", Area: new("family")})
	expect("moved to another area", trip, false)
	if _, notes = corrected(trip); len(notes) != 0 {
		t.Fatal("a note reached a topic outside its area", notes)
	}

	// The owner's own words in a style note are forgotten like any other, even
	// after an edit already removed them from the note.
	change("", MemoryChange{Action: "add", ID: style, Body: "Written replies\nReply instructions: Mind my hearing loss.", Category: "communication"})
	talk(trip)
	change("", MemoryChange{Action: "edit", ID: style, Body: "Written replies\nWarmth: More."})
	expect("reworded style", trip, true)
	change("", MemoryChange{Action: "forget", ID: style})
	expect("forgotten style", trip, false)

	// A misquoted /forget hides first and asks later. A later edit of another
	// note never brings anything back.
	change("", MemoryChange{Action: "add", ID: source, Body: "I collect harbour maps", Category: "general"})
	talk(trip)
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "/forget harbour"}, ""); err != nil {
		t.Fatal(err)
	}
	change("", MemoryChange{Action: "edit", ID: source, Body: "I collect lake maps"})
	expect("paused by /forget", trip, false)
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
	if lines := withoutWorkspace(j.history); len(lines) < 3 || lines[len(lines)-3].Body != "Where?" {
		t.Fatal("rewording a note lost the conversation", lines)
	}
	forget := MemoryChange{ChatID: chat, ID: savedID, Action: "forget", Version: 3}
	mutate(forget, nil)
	mutate(forget, nil)
	if err := s.finish(ctx, j, "Zürich"); !errors.Is(err, errNewInput) {
		t.Fatal("answered from a note forgotten meanwhile", err)
	}
	if err := s.finish(ctx, j, ""); err != nil {
		t.Fatal(err)
	}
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
