package chat

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// A call runs beside its chat. It knows the chat, the chat gets the recap, and
// every result reaches the caller for as long as the call lasts.
func TestCallContextDatabase(t *testing.T) {
	ctx, db := disposableChat(t)
	policy := overnightPolicy()
	policy.connectorChecks = false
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
		// The agent picks the model and the retry of a call by these marks.
		_, err = s.track(j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !r.Spoken() {
				t.Error("not marked as spoken")
			}
			return turn.Answer{}, nil
		})(ctx, turn.Request{History: j.history, Interactive: j.interactive, Tools: true}, nil, nil)
		if err != nil {
			t.Fatal(err)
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
	web := newID()
	if err := s.OpenCall(ctx, LiveCall{ID: web, Session: "live_2", Ends: true}); err != nil {
		t.Fatal(err)
	}
	resumed := func(id, session string, ends bool) {
		t.Helper()
		open, err := s.OpenCalls(ctx)
		if err != nil || len(open) != 2 || !slices.ContainsFunc(open, func(c LiveCall) bool {
			return c.ID == id && c.Session == session && c.Ends == ends && !c.Started.IsZero()
		}) {
			t.Fatalf("a restart continues a call that must end, or the reverse: %+v %v", open, err)
		}
	}
	resumed(web, "live_2", true)
	if err := s.KeepCall(ctx, call, false); err != nil {
		t.Fatal(err)
	}
	resumed(call, "live_1", false)
	// Its device was removed, and the provider could not be reached yet.
	for range 2 {
		if err := s.KeepCall(ctx, call, true); err != nil {
			t.Fatal(err)
		}
	}
	resumed(call, "live_1", true)
	if err := s.CloseCall(ctx, web); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Hello", VoiceRequest: true, CallID: main}, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("a call took the place of the chat", err)
	}

	// The chat is busy with something typed. Neither waits for the other.
	typed := f.send("", "Compare three venues for dinner.")
	j := say("", call, "The second one", CallLine{From: Assistant, Text: "Zurich or Bern?"}, CallLine{From: Caller, Text: "The second one"})
	if !seen(j, "lantern walk") || !seen(j, `"transcript":[{"from":"you","text":"Zurich or Bern?"}`) {
		t.Fatal("the call lacks its context")
	}
	// Handing over the few words would lose the call around them.
	j.proposals = []agenttools.Proposal{{Tool: "route_topic", Target: newID()}}
	if err := s.finish(ctx, j, "Handed over."); !errors.Is(err, ErrWorkInvalid) {
		t.Fatal("handed over", err)
	}
	j.proposals = nil
	f.complete(j, "I am looking into hotels in Bern.")
	f.complete(typed, "The Rosegarten fits.")
	if n := news("looking into hotels"); n[0].Turn != j.id {
		t.Fatalf("%+v", n)
	}

	// What is typed meanwhile does not see the call. Its recap follows.
	j = f.send("", "What did I plan?")
	if seen(j, "The second one") || seen(j, "looking into hotels") || !seen(j, "lantern walk") {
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
	if seen(j, "looking into hotels") || !seen(j, "The Anker has a table") || !seen(j, `"recentCalls"`) {
		t.Fatal("the chat needs the recap and the late answer, nothing else")
	}
	f.complete(j, "Seven at the Anker.")

	// A call from a topic posts there. It still knows Main Chat, and only our
	// own agent does.
	bern, second := newID(), newID()
	f.do(WorkChange{CommandID: bern, Action: "create_topic", Title: "Bern trip"}, nil)
	j = say(bern, second, "When is the walk?")
	if j.topic != bern || !seen(j, `"mainChat":[`) || !seen(j, "lantern walk") {
		t.Fatal("the topic call does not know Main Chat")
	}
	f.complete(j, "At 18:30.")
	f.complete(f.send(bern, "Is the hotel quiet?"), "Yes.")
	f.complete(f.send(bern, "Without my history: is the rash contagious?"), "See a doctor.")
	if p, err := s.CheckCall(ctx, main, bern); err != nil || !strings.Contains(p.Recent, "hotel quiet") || strings.Contains(p.Recent, "lantern") || strings.Contains(p.Recent, "rash") || strings.Contains(p.Recent, "doctor") {
		t.Fatal("Main Chat or a private message reached the voice provider", p.Recent, err)
	}
	record.ID, record.TopicID = second, bern
	if err := s.SaveCall(ctx, record); err != nil {
		t.Fatal(err)
	}
	if rows := f.history(bern); rows[len(rows)-1].ID != second || rows[len(rows)-1].Call == nil {
		t.Fatal("the recap is not in the topic")
	}
}

// Deleting is final, so it must hit the right picture.
func TestCallPicturesDatabase(t *testing.T) {
	f := disposable(t)
	ctx, s := f.ctx, f.store
	call := newID()
	var img bytes.Buffer
	if err := jpeg.Encode(&img, image.NewGray(image.Rect(0, 0, 16, 16)), nil); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 3 {
		p := PictureUpload{ID: newID(), Start: i * 1000, Reason: "asked", ChatID: f.chat, Said: "This one.", JPEG: img.Bytes()}
		if state, err := s.SavePicture(ctx, call, p); err != nil || state != "stored" {
			t.Fatal(state, err)
		}
		ids = append(ids, p.ID)
	}
	expect := func(want ...string) {
		t.Helper()
		page, err := s.Pictures(ctx, call)
		var got []string
		for _, p := range page.Pictures {
			got = append(got, p.ID)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatal(got, want, err)
		}
	}
	expect(ids...)
	if err := s.DeletePictures(ctx, call, ids[1]); err != nil {
		t.Fatal(err)
	}
	expect(ids[0], ids[2])
	// A full store gives up its oldest picture first.
	s.SetPictureLimit(int64(img.Len()))
	if err := s.maintainPictures(ctx); err != nil {
		t.Fatal(err)
	}
	expect(ids[2])
}
