package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

// A call runs beside its chat. It knows the chat, the chat gets the recap, and
// every result reaches the caller for as long as the call lasts.
func TestCallContextDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	policy, err := NewSchedulePolicy("UTC", "00:00-23:59", true, false)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, policy, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE chat_automation SET paused=false,initiative='Balanced'"); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	call := newID()
	say := func(topic, call, words string, heard ...CallLine) *Job {
		t.Helper()
		c := Command{CommandID: newID(), TopicID: topic, Body: words, VoiceRequest: true, CallID: call, Heard: heard}
		if _, err := s.Send(ctx, c, ""); err != nil {
			t.Fatal(err)
		}
		// The slot that is kept for people also serves a caller.
		j, err := s.NextJob(ctx, true)
		if err != nil || j == nil || j.id != c.CommandID || j.call != call || !j.Interactive() {
			t.Fatal("spoken request did not start", err)
		}
		return j
	}
	seen := func(j *Job, text string) bool {
		for _, l := range j.history {
			if strings.Contains(l.Body, text) {
				return true
			}
		}
		return false
	}
	news := func(want ...string) []CallNews {
		t.Helper()
		list, err := s.CallNews(ctx, call)
		if err != nil || len(list) != len(want) {
			t.Fatalf("news %+v, want %q, %v", list, want, err)
		}
		for i, n := range list {
			if !strings.Contains(n.Body, want[i]) {
				t.Fatalf("news %+v, want %q", n, want[i])
			}
			if mine, err := s.Tell(ctx, n.Turn); err != nil || !mine {
				t.Fatal("news not claimed", err)
			}
			if again, err := s.Tell(ctx, n.Turn); err != nil || again {
				t.Fatal("told twice", err)
			}
		}
		return list
	}

	f.complete(f.send("", "The lantern walk starts at 18:30."), "Noted.")
	for id, want := range map[string]error{main: ErrConflict, "x": ErrWorkInvalid, call: nil} {
		if err := s.OpenCall(ctx, LiveCall{ID: id, Session: "live_1"}); !errors.Is(err, want) {
			t.Fatal("open", id, err)
		}
	}
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Hello", VoiceRequest: true, CallID: main}, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("a call took the place of the chat", err)
	}

	// The chat is busy with something typed. Neither waits for the other.
	typed := f.send("", "Compare three venues for dinner.")
	j := say("", call, "The second one", CallLine{Assistant, "Zurich or Bern?"}, CallLine{Caller, "The second one"})
	if !seen(j, "lantern walk") || !seen(j, `"transcript":[{"from":"you","text":"Zurich or Bern?"}`) {
		t.Fatal("the call lacks its context")
	}
	// Handing over the few words would lose the call around them.
	j.proposals = []agenttools.Proposal{{Tool: "route_topic", Target: newID()}}
	if err := s.finish(ctx, j, "Handed over."); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("handed over", err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "create_topic", Background: "research", Title: "Bern trip", Tasks: []string{"Choose a hotel"}, Detail: "Quiet hotels in Bern near the station"}}
	f.complete(j, "I am looking into hotels in Bern.")
	f.complete(typed, "The Rosegarten fits.")
	if n := news("looking into hotels"); n[0].Turn != j.id || n[0].Research != "" {
		t.Fatalf("%+v", n)
	}

	// The search starts at once, in fast mode, and its result arrives at night.
	search := func() *Job {
		t.Helper()
		j := f.run(t, time.Now(), true)
		if !j.called {
			t.Fatal("forgot the caller")
		}
		return j
	}
	job := search()
	bern := job.topic
	s.Process(ctx, job, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
		if !r.Call || !r.Research {
			t.Error("research of a caller has no priority")
		}
		return turn.Answer{Final: "Take the Lake Hotel.\nhttps://example.org/lake"}, nil
	}, nil)
	if n := news("Lake Hotel"); n[0].Research == "" {
		t.Fatalf("%+v", n)
	}

	// A correction replaces work that is still running. Only the new result counts.
	restart := func(words, brief string) {
		t.Helper()
		j := say("", call, words)
		j.proposals = []agenttools.Proposal{{Tool: "research_topic", Target: bern, Detail: brief}}
		for id := range j.scheduleRevs {
			j.proposals = append([]agenttools.Proposal{{Tool: "cancel_schedule", Target: id}}, j.proposals...)
		}
		f.complete(j, "Searching again.")
		news("Searching again")
	}
	restart("Search again, with breakfast", "Hotels in Bern with breakfast")
	old := search()
	restart("Only under 150 francs", "Hotels in Bern with breakfast under CHF 150")
	if err := s.finish(ctx, old, "Too expensive.\nhttps://example.org/old"); err == nil {
		t.Fatal("cancelled search was published")
	}
	job = search()
	f.complete(job, "The Garden Inn costs CHF 140.\nhttps://example.org/garden")
	news("Garden Inn")

	// A question that comes up meanwhile waits its turn. The finished answer
	// still arrives, and the next turn knows it.
	first := say("", call, "Is the inn a good deal?")
	next := Command{CommandID: newID(), Body: "And does it have parking?", VoiceRequest: true, CallID: call}
	if _, err := s.Send(ctx, next, ""); err != nil {
		t.Fatal(err)
	}
	f.complete(first, "Yes, CHF 140 is a good price.")
	news("a good price")
	if j, err = s.NextJob(ctx, true); err != nil || j == nil || j.id != next.CommandID || !seen(j, "a good price") {
		t.Fatal("the second question was lost", err)
	}
	f.complete(j, "It has six spaces.")
	news("six spaces")

	// The caller names the project loosely. Its reports are readable, and in
	// a call only.
	read := func(j *Job, name, section string) (turn.SnapshotPage, error) {
		t.Helper()
		var page turn.SnapshotPage
		var err error
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err = r.Lookup(turn.SnapshotQuery{Source: "context/project/" + section, Query: name})
			return turn.Answer{Final: "Read."}, nil
		}, nil)
		return page, err
	}
	page, err := read(say("", call, "What did you find out about the hotel?"), "Bern trip", turn.ResearchSection)
	if err != nil || len(page.Hits) != 1 || !strings.HasPrefix(page.Hits[0].Excerpt, "Newest report") || strings.Index(page.Hits[0].Excerpt, "Garden Inn") > strings.Index(page.Hits[0].Excerpt, "Lake Hotel") || !strings.Contains(page.Hits[0].Excerpt, "Lake Hotel") {
		t.Fatalf("reports %+v %v", page, err)
	}
	news("Read.")
	if page, err = read(say("", call, "And the other one?"), "trip", turn.ResearchSection); err != nil || len(page.Hits) != 0 {
		t.Fatalf("part of a title opened a project %+v %v", page, err)
	}
	news("Read.")
	if _, err = read(f.send("", "What did you find out about the Bern trip?"), "Bern trip", turn.ResearchSection); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("a typed question read another project", err)
	}
	if page, err = read(f.send("", "What did you find out about the hotel?"), "Bern trip", "progress"); err != nil || len(page.Hits) != 0 {
		t.Fatalf("a typed question opened a project it did not name %+v %v", page, err)
	}

	// Images the owner sent before come to the screen. The model learns when
	// and with which words, and names the card.
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 80, 60)), nil); err != nil {
		t.Fatal(err)
	}
	picture := newID()
	for _, preview := range []bool{false, true} {
		data, _ := json.Marshal(FilePart{ID: picture, ChatID: main, Topic: bern, Data: photo.Bytes(), Preview: preview})
		if _, err := s.FilePart(ctx, data, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Send(ctx, Command{CommandID: picture, TopicID: bern, Body: "This is the lobby", File: &FileSpec{Name: "lobby.jpg", Kind: "image", Size: photo.Len(), Digest: fmt.Sprintf("%x", sha256.Sum256(photo.Bytes()))}}, ""); err != nil {
		t.Fatal(err)
	}
	if j, err = s.claim(ctx); err != nil || j == nil {
		t.Fatal(err)
	}
	f.complete(j, "Nice lobby.")
	show := func(j *Job, source, term string) *widget.Widget {
		t.Helper()
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			page, err := r.Lookup(turn.SnapshotQuery{Source: source, Query: term})
			if err != nil {
				return turn.Answer{}, err
			}
			if len(page.Hits) != 1 || !strings.Contains(page.Hits[0].Excerpt, "“This is the lobby”") || !strings.Contains(page.Hits[0].Excerpt, "card-1") || strings.Contains(page.Hits[0].Excerpt, picture) {
				t.Errorf("images %+v", page)
			}
			return turn.Answer{Final: "On your screen.", Proposals: []agenttools.Proposal{{Tool: "show_card", Target: "card-1"}}}, nil
		}, nil)
		rows := f.history(j.topic)
		return rows[len(rows)-1].Widget
	}
	for _, card := range []*widget.Widget{
		show(say("", call, "Show me the pictures of the hotel"), "context/project/"+turn.ImagesSection, "Bern trip"),
		show(f.send(bern, "Show me the lobby again"), "context/images", "lobby"),
	} {
		if card == nil || len(card.Blocks) != 1 {
			t.Fatalf("card %+v", card)
		}
		if shown, ok := card.Blocks[0].(*widget.Pictures); !ok || len(shown.Items) != 1 || !strings.Contains(string(shown.Items[0].File), picture) || !strings.HasPrefix(shown.Items[0].Caption, "Sent ") {
			t.Fatalf("card %+v", card)
		}
	}
	news("On your screen.")

	// What is typed meanwhile does not see the call. Its recap follows.
	j = f.send("", "What did I plan?")
	if seen(j, "The second one") || seen(j, "Searching again") || !seen(j, "lantern walk") {
		t.Fatal("the call leaked into the chat")
	}
	f.complete(j, "The lantern walk.")
	late := say("", call, "Find a dinner table")
	if err := s.CloseCall(ctx, call); err != nil {
		t.Fatal(err)
	}
	record := CallRecord{ID: call, ChatID: main, Seconds: 40, Turns: []CallTurn{{Owner: true, Start: 100, Text: "The second one"}}}
	if err := s.SaveCall(ctx, record); err != nil {
		t.Fatal(err)
	}
	f.complete(late, "The Anker has a table at seven.")
	j = f.send("", "And tonight?")
	if seen(j, "Searching again") || !seen(j, "The Anker has a table") || !seen(j, `"recentCalls"`) {
		t.Fatal("the chat needs the recap and the late answer, nothing else")
	}
	f.complete(j, "Seven at the Anker.")

	// A call from a topic posts there. It still knows Main Chat, and only our
	// own agent does.
	second := newID()
	j = say(bern, second, "When is the walk?")
	if j.topic != bern || !seen(j, `"mainChat":[`) || !seen(j, "lantern walk") {
		t.Fatal("the topic call does not know Main Chat")
	}
	f.complete(j, "At 18:30.")
	if p, err := s.CheckCall(ctx, main, bern); err != nil || strings.Contains(p.Recent, "lantern") {
		t.Fatal("Main Chat reached the voice provider", err)
	}
	record.ID, record.TopicID = second, bern
	if err := s.SaveCall(ctx, record); err != nil {
		t.Fatal(err)
	}
	if rows := f.history(bern); rows[len(rows)-1].ID != second || rows[len(rows)-1].Call == nil {
		t.Fatal("the recap is not in the topic")
	}

	// Nobody waits any more, so quiet hours apply again.
	j = say(bern, second, "Look for a museum")
	j.proposals = []agenttools.Proposal{{Tool: "research_topic", Detail: "Museums in Bern open on Monday"}}
	f.complete(j, "On it.")
	job = search()
	f.complete(job, "The Paul Klee centre is closed on Monday.\nhttps://example.org/klee")
	if rows := f.history(bern); strings.Contains(rows[len(rows)-1].Body, "Klee") {
		t.Fatal("a result woke someone who had hung up")
	}
}
