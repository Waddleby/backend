package chat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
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
	cards := map[string]string{} // The newest question card of each topic.
	// Everything that can carry an old message into a prompt.
	talk := func(topic string) string {
		t.Helper()
		j := f.send(topic, "The harbour hotel is out because of the stairs.")
		j.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Harbour plan", Detail: "Harbour hotel ruled out"}}
		f.complete(j, "Noted, no harbour hotel.")
		// What a conversation leaves behind outside its messages.
		exec(`INSERT INTO project_changes(topic_id,message_id,label,detail,affected,reason,effects) VALUES($1,$2,'Harbour hotel','Ruled out','{}','Stairs','{}')`, topic, j.id)
		note := newID()
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := appendMessage(ctx, tx, topic, note, "Ask about the harbour view", nil, nil); err != nil {
				return err
			}
			if err := linkMessage(ctx, tx, j.id, topic, note); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO chat_topic_notes(note_id,source_id,topic_id) VALUES($1,$2,$3)", note, j.id, topic); err != nil {
				return err
			}
			m, err := readMemory(ctx, tx, topic)
			if err != nil {
				return err
			}
			return m.apply(ctx, tx, MemoryChange{ChatID: topic, Version: m.Version, Action: "add", ID: newID(), Body: "Avoids stairs " + note, origin: "suggestion", sources: []string{j.id}})
		}); err != nil {
			t.Fatal(err)
		}
		var answer string
		if err := s.db.QueryRow(ctx, "SELECT id::text FROM messages WHERE reply_to=$1", j.id).Scan(&answer); err != nil {
			t.Fatal(err)
		}
		cards[topic] = answer
		exec(`INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev) VALUES($1,$2,'{"tool":"ask_feedback","detail":"Is another harbour hotel fine?"}',0)`, topic, answer)
		exec(`WITH l AS (INSERT INTO shortlists(topic_id,title,category,basis,observed_at,message_id) VALUES($1,'Harbour hotels '||$3::text,'lodging','night',now(),$2) RETURNING id)
 INSERT INTO shortlist_options(list_id,label) SELECT id,'Harbour House' FROM l`, topic, answer, note)
		exec(`INSERT INTO browser_runs(topic_id,message_id,title,goal,state,created_at,step) VALUES($1,$2,'Harbour hotel rooms','Read the page','done',clock_timestamp(),'Done'),($1,$2,'Harbour hotel stairs','Read the page','queued',clock_timestamp(),'Starting')`, topic, answer)
		exec(`INSERT INTO chat_booking_dates(topic_id,booking_key,label,confirmed,updated_at) VALUES($1,'chat:'||$2::text,'Harbour hotel','2030-01-01',clock_timestamp())`, topic, note)
		ended := newID()
		if err := s.OpenCall(ctx, LiveCall{ID: ended, Topic: topic, Session: "ended"}); err != nil {
			t.Fatal(err)
		}
		if err := s.CloseCall(ctx, ended); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveCall(ctx, CallRecord{ID: ended, ChatID: f.chat, TopicID: topic, Seconds: 1, Turns: []CallTurn{{Owner: true, Text: "No harbour hotel"}}}); err != nil {
			t.Fatal(err)
		}
		// A follow-up and a recurring task held back during quiet hours, waiting for the next brief.
		exec(`WITH plan AS (INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor)
  SELECT gen_random_uuid(),$1,kind,'Check the hotels',cadence,'UTC',now() FROM (VALUES('followup','once'),('recurring','daily')) v(kind,cadence) RETURNING id),
 run AS (INSERT INTO chat_schedule_runs(schedule_id,scheduled_for,detail,outcome) SELECT id,now(),'Check the hotels','deferred' FROM plan RETURNING id)
 INSERT INTO brief_items(source_id,kind,topic_id,body) SELECT id,'schedule',$1,'Still no harbour hotel' FROM run`, topic)
		exec(`INSERT INTO side_questions(id,panel,topic_id,question,answer,state) VALUES($1,$2,$2,'Which hotel?','Not the harbour one.','done')`, note, topic)
		exec(`INSERT INTO conversation_summaries(topic_id,from_seq,through_seq,covered,points)
 SELECT $1,e.seq,e.seq,summary_covers($1,e.seq,e.seq),'[{"text":"The harbour hotel is out.","date":"2030-01-01"}]' FROM chat_entries e WHERE message_id=$2
 ON CONFLICT(topic_id) DO UPDATE SET from_seq=excluded.from_seq,through_seq=excluded.through_seq,covered=excluded.covered,points=excluded.points`, topic, j.id)
		// A long reply that goes on beside the conversation.
		exec("UPDATE chat_entries SET conversation=message_id,moved_at=now() WHERE message_id=$1", f.send(topic, "Compare every harbour hotel").id)
		return j.id
	}
	paths := func(topic string) map[string]bool {
		t.Helper()
		seen := map[string]bool{}
		c := Command{CommandID: newID(), TopicID: topic, Body: "What did we rule out?", QuoteID: cards[topic]}
		if _, err := s.Send(ctx, c, ""); err != nil {
			t.Fatal(err)
		}
		j, err := s.claim(ctx)
		if err != nil || j == nil || j.id != c.CommandID {
			t.Fatal("no turn", err)
		}
		for _, l := range j.history {
			seen["prompt"] = seen["prompt"] || l.Author != "workspace" && strings.Contains(l.Body, "harbour")
			if l.Author == "workspace" {
				var view map[string]jsontext.Value
				if err := json.Unmarshal([]byte(l.Body), &view); err != nil {
					t.Fatal(err)
				}
				for _, part := range hiddenParts(promptSources) {
					seen[part] = strings.Contains(strings.ToLower(string(view[part])), "harbour")
				}
				seen["workspace"] = strings.Contains(strings.ToLower(l.Body), "harbour")
			}
		}
		side := Job{id: newID(), side: topic, topic: topic, seq: j.seq, owner: "And?", history: []line{{Author: "owner", Body: "And?"}}}
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return side.sideHistory(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
		seen["side panel"] = strings.Contains(fmt.Sprint(side.history), "harbour")
		s.Process(ctx, j, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			for _, kind := range hiddenParts(searchSources) {
				page, err := r.Lookup(turn.SnapshotQuery{Source: "context/" + kind, Query: "harbour"})
				if err != nil {
					t.Error(kind, err)
				}
				seen["search "+kind] = len(page.Hits) > 0
			}
			return turn.Answer{Final: "Checked."}, nil
		}, nil)
		var held bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM brief_items WHERE topic_id=$1 AND body LIKE '%harbour%')", topic).Scan(&held); err != nil {
			t.Fatal(err)
		}
		seen["held for the brief"] = held
		lines, err := recentLines(ctx, s.db, topic, time.Now(), time.Hour, 1<<62)
		if err != nil {
			t.Fatal(err)
		}
		seen["call opening"] = strings.Contains(fmt.Sprint(lines), "harbour")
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
	talk(trip)

	// Forgetting a reworded topic note reaches its own topic and no other.
	change(trip, MemoryChange{Action: "forget", ID: local})
	expect("forgotten in the topic", trip, false)
	if slices.ContainsFunc(book(trip).Notes, func(n Note) bool { return n.Origin == "suggestion" }) || len(book(home).Notes) == 0 {
		t.Fatal("suggestions from hidden messages stay, or others went")
	}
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
	aside := f.send("", "A harbour view would be nice")
	f.complete(aside, "Noted.")
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		m, err := readMemory(ctx, tx, f.chat)
		if err != nil {
			return err
		}
		return m.apply(ctx, tx, MemoryChange{ChatID: f.chat, Version: m.Version, Action: "add", ID: newID(), Body: "Likes a harbour view", origin: "suggestion", sources: []string{aside.id}})
	}); err != nil {
		t.Fatal(err)
	}
	change(home, MemoryChange{Action: "forget", ID: source})
	if slices.ContainsFunc(book("").Notes, func(n Note) bool { return n.Origin == "suggestion" }) {
		t.Fatal("a suggestion survived in Main Chat, which the note had reached")
	}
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

	// A profile form is one note. Clearing the owner's own words in it forgets
	// them, although the app sends an edit.
	change("", MemoryChange{Action: "add", ID: style, Body: "Written replies\nReply instructions: Mind my hearing loss.", Category: "communication"})
	talk(trip)
	change("", MemoryChange{Action: "edit", ID: style, Body: "Written replies\nWarmth: More."})
	expect("cleared instructions", trip, false)
	talk(trip)
	change("", MemoryChange{Action: "edit", ID: style, Body: "Written replies\nWarmth: Less."})
	change("", MemoryChange{Action: "forget", ID: style})
	expect("plain style choices", trip, true)

	// A call and a reply are under way while the owner forgets the note.
	call, plain := newID(), newID()
	change("", MemoryChange{Action: "add", ID: plain, Body: "I swim on Mondays"})
	change("", MemoryChange{Action: "add", ID: source, Body: "I collect lake maps"})
	if err := s.OpenCall(ctx, LiveCall{ID: call, Topic: trip, Session: "live"}); err != nil {
		t.Fatal(err)
	}
	say := func(lines ...CallLine) *Job {
		t.Helper()
		c := Command{CommandID: newID(), TopicID: trip, Body: "What about breakfast?", VoiceRequest: true, CallID: call, Heard: lines}
		if _, err := s.Send(ctx, c, ""); err != nil {
			t.Fatal(err)
		}
		j, err := s.NextJob(ctx, true)
		if err != nil || j == nil || j.id != c.CommandID {
			t.Fatal("no spoken turn", err)
		}
		return j
	}
	old := CallLine{From: Caller, Text: "The harbour hotel has stairs", At: time.Now()}
	reply := say(old)
	if !strings.Contains(fmt.Sprint(reply.history), old.Text) {
		t.Fatal("the call lost its transcript")
	}
	// Only messages here, and the note was not in the prompt. Nothing but the
	// boundary can stop this reply.
	bare := newID()
	f.do(WorkChange{CommandID: bare, Action: "create_topic", Title: "Weekend"}, nil)
	f.complete(f.send(bare, "The harbour hotel has stairs."), "Noted.")
	pending := f.send(bare, "Which hotel is out?")
	change("", MemoryChange{Action: "forget", ID: plain})
	f.restarts(pending, "The harbour hotel, because of the stairs.")
	f.restarts(reply, "Not the harbour hotel, because of the stairs.")
	change("", MemoryChange{Action: "forget", ID: source})
	next := say(old, CallLine{From: Caller, Text: "Somewhere by the lake", At: time.Now()})
	if text := fmt.Sprint(next.history); strings.Contains(text, "harbour") || !strings.Contains(text, "by the lake") {
		t.Fatal("the running call kept forgotten lines or lost new ones", text)
	}
	f.complete(next, "At eight.")
	if err := s.CloseCall(ctx, call); err != nil {
		t.Fatal(err)
	}
	recap := func(id, text string) bool {
		t.Helper()
		if err := s.SaveCall(ctx, CallRecord{ID: id, ChatID: f.chat, TopicID: trip, Seconds: 1, Turns: []CallTurn{{Owner: true, Text: text}}}); err != nil {
			t.Fatal(err)
		}
		var found bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM owner_evidence WHERE kind='calls' AND source=$1)", "call/"+id).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if recap(call, "The harbour hotel has stairs") {
		t.Fatal("the record of the call brings forgotten content back")
	}
	expect("forgotten during a call", trip, false)
	later := newID()
	if err := s.OpenCall(ctx, LiveCall{ID: later, Topic: trip, Session: "later"}); err != nil {
		t.Fatal(err)
	}
	if !recap(later, "Somewhere by the lake") {
		t.Fatal("a later call disappeared")
	}
	// The record of a call is always private. Its promises still count as
	// relationships of the project, unless the call spans a forgotten note.
	for id, want := range map[string]bool{later: true, call: false} {
		title := "Send the plan " + id
		var found bool
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if err := savePromises(ctx, tx, trip, id, "", []pendingPromise{{Title: title, Who: "owner", Kind: "Voice call", Due: time.Now().Add(24 * time.Hour)}}); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM knowledge_edges WHERE "topicId"=$1 AND object=$2)`, trip, title).Scan(&found)
		}); err != nil || found != want {
			t.Fatal("promise from a call among the relationships", found, want, err)
		}
	}

	// The question itself holds the fact, and the owner forgets the note while
	// Pip answers. The owner gets the answer. Nothing in it counts as new.
	forget := func(body string) {
		t.Helper()
		id := newID()
		change("", MemoryChange{Action: "add", ID: id, Body: body})
		change("", MemoryChange{Action: "forget", ID: id})
	}
	var answered string
	asked := f.send(bare, "Remind me why the harbour hotel is out, and remember it. The harbour clinic confirmed 2030-03-04.")
	forget("I row on Tuesdays")
	if err := s.finish(ctx, asked, "Because of the stairs."); !errors.Is(err, errNewInput) {
		t.Fatal("the first answer was not refused", err)
	}
	if err := s.withClock(ctx, "requeue", func(tx pgx.Tx) error { return asked.requeue(ctx, tx, nil) }); err != nil {
		t.Fatal(err)
	}
	again, err := s.claim(ctx)
	if err != nil || again == nil || again.id != asked.id {
		t.Fatal("the question was not asked again", err)
	}
	again.proposals = []agenttools.Proposal{
		{Tool: "save_document", Title: "Harbour hotel", Detail: "Out because of the harbour stairs"},
		{Tool: "save_memory", Section: "travel", Detail: "The harbour hotel has too many stairs"},
		{Tool: "record_booking", Title: "Harbour clinic", Source: "confirmation", Detail: "2030-03-04"},
		{Tool: "use_browser", Title: "Harbour hotels", Detail: "Find harbour hotels without stairs"},
	}
	f.complete(again, "The harbour hotel is out because of the stairs.")
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM messages WHERE reply_to=$1 AND body LIKE 'The harbour%'", asked.id).Scan(new(string)); err != nil {
		t.Fatal("the owner did not get the answer", err)
	}
	if m := book(bare); len(m.Notes) != 0 {
		t.Fatal("the answer saved the forgotten fact again", m.Notes)
	}
	if rows := f.history(bare); !strings.Contains(rows[len(rows)-1].Body, "I didn’t save this") || !strings.Contains(rows[len(rows)-1].Body, "Harbour clinic · 2030-03-04") {
		t.Fatal("the owner does not learn that nothing was saved", rows[len(rows)-1].Body)
	}
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM messages WHERE reply_to=$1 ORDER BY created_at LIMIT 1", asked.id).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	cards[bare] = answered
	expect("answered an old question", bare, false)
	// What that answer started reports later. The mark goes along.
	var run string
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM browser_runs WHERE topic_id=$1", bare).Scan(&run); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE browser_runs SET state='running',claimed_at=now() WHERE id=$1", run)
	if err := s.withClock(ctx, "test", func(tx pgx.Tx) error {
		return s.endBrowser(ctx, tx, run, bare, "done", "Two harbour hotels have a lift.")
	}); err != nil {
		t.Fatal(err)
	}
	expect("late reports", bare, false)

	// An approval from before settles afterwards. Pip learns only how it ended.
	mail := f.send(bare, "Write to the harbour hotel")
	f.complete(mail, "Please approve the mail.")
	forget("I ski in January")
	if done, err := s.ContinueReviews(ctx, bare, mail.id, []ToolApproval{{ID: newID(), Topic: bare, Origin: mail.id, Title: "Send mail to the harbour hotel", Label: "Gmail", Detail: "Harbour stairs", State: "completed"},
		{ID: newID(), Topic: bare, Origin: mail.id, Title: "Book the harbour hotel", Label: "Calendar", State: "pending"}}); err != nil || !done {
		t.Fatal("no follow-up", err)
	}
	ended, err := s.claim(ctx)
	if err != nil || ended == nil || ended.resume != mail.id {
		t.Fatal("no follow-up turn", err)
	}
	if text := strings.ToLower(fmt.Sprint(ended.history)); strings.Contains(text, "harbour") || strings.Contains(text, "gmail") || strings.Contains(text, "calendar") || !strings.Contains(text, "completed") {
		t.Fatal("the approval brought its subject back", text)
	}
	f.complete(ended, "One went through.")

	// A question card from before cannot be answered into a later prompt.
	talk(bare)
	forget("I bake on Fridays")
	var open int
	if err := s.db.QueryRow(ctx, "SELECT count(*) FROM chat_requests WHERE topic_id=$1 AND state='pending'", bare).Scan(&open); err != nil || open != 0 {
		t.Fatal("an old question stays open", open, err)
	}
	expect("old question", bare, false)

	// A note that the answer to an old question passes on must not reach a
	// document that Pip keeps up to date. Any other note does.
	for _, old := range []bool{true, false} {
		if _, err := s.Send(ctx, Command{CommandID: newID(), Body: "Tell the weekend about the harbour hotel"}, ""); err != nil {
			t.Fatal(err)
		}
		if old {
			forget("I sew on Sundays")
		}
		j, err := s.claim(ctx)
		if err != nil || j == nil || !j.main {
			t.Fatal("no turn in Main Chat", err)
		}
		if old {
			plan := f.send(bare, "Save the plan")
			plan.proposals = []agenttools.Proposal{{Tool: "save_document", Title: "Weekend plan", Detail: "Arrive on Friday"}}
			f.complete(plan, "Saved.")
			exec("UPDATE chat_documents SET following=true WHERE topic_id=$1 AND title='Weekend plan'", bare)
		}
		j.proposals = []agenttools.Proposal{{Tool: "forward_topic", Target: bare, Detail: fmt.Sprint("The harbour hotel has stairs, old: ", old)}}
		f.complete(j, "Passed on.")
		var queued bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM document_updates q JOIN chat_documents d ON d.id=q.document_id WHERE d.topic_id=$1 AND d.title='Weekend plan')`, bare).Scan(&queued); err != nil || queued == old {
			t.Fatal("document update from a passed on note", old, queued, err)
		}
	}

	// Pip learns that a correction is missing, never its text.
	change("", MemoryChange{Action: "add", ID: source, Body: "School starts at eight", Category: "home", Area: new("family")})
	change("", MemoryChange{Action: "edit", ID: source, Body: "School starts at nine"})
	if body, _ = corrected(""); !strings.Contains(body, `"correctedNotesMissing":{"areas":["family"]}`) || strings.Contains(body, "nine") {
		t.Fatal("Main Chat does not know about the corrected note of an area")
	}
	for i := range 3 {
		change(trip, MemoryChange{Action: "add", ID: newID(), Body: fmt.Sprint("Day ", i, strings.Repeat(" walk", 180))})
	}
	for _, n := range book(trip).Notes {
		if n.Origin == "owner" {
			change(trip, MemoryChange{Action: "edit", ID: n.ID, Body: n.Body + " slowly"})
		}
	}
	if body, notes = corrected(trip); len(notes) != 2 || !strings.Contains(body, `"correctedNotesMissing":{"notShown":1}`) {
		t.Fatal("a correction was left out silently", len(notes))
	}
}

// Declining a guess is not forgetting a fact. It must hide nothing, not come
// back from the same messages, and leave a separate way to hide the source.
func TestDeclinedSuggestionDatabase(t *testing.T) {
	f := investigationFixture{projectFixture(disposable(t))}
	s, ctx := f.store, f.ctx
	if _, err := s.db.Exec(ctx, "UPDATE attention_settings SET learn=true"); err != nil {
		t.Fatal(err)
	}
	trip := newID()
	f.do(WorkChange{CommandID: trip, Action: "create_topic", Title: "Lisbon"}, nil)
	const said = "I like small hotels with a garden"
	f.complete(f.send(trip, said), "Noted.")
	notes := func() []Note {
		t.Helper()
		m, err := readMemory(ctx, s.db, trip)
		if err != nil {
			t.Fatal(err)
		}
		return m.Notes
	}
	// The review of a finished topic reads every message again.
	review := func() []Note {
		t.Helper()
		if err := s.withClock(ctx, "test", func(tx pgx.Tx) error {
			_, err := queueDream(ctx, tx, trip, time.Now(), closingReview)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		owl := f.private("reflection")
		f.perform(owl, turn.Owl, func(r turn.Request, _ <-chan turn.Update) turn.Answer {
			var in struct{ Evidence []reflectionSource }
			if err := json.Unmarshal([]byte(r.History[0].Body), &in, json.MatchCaseInsensitiveNames(true)); err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(in.Evidence, func(e reflectionSource) bool { return e.Text == said })
			if at < 0 {
				t.Fatal("the review lost the message", in.Evidence)
			}
			return turn.Answer{Final: `{"candidates":[{"kind":"preference","fact":"Prefers small hotels with a garden","quote":"` + said + `","category":"lodging","sources":["` + in.Evidence[at].ID + `"]}]}`}
		})
		f.assertJob(owl.id, "done")
		return notes()
	}
	change := func(n Note, action string, want error) {
		t.Helper()
		m, err := readMemory(ctx, s.db, trip)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: trip, ID: n.ID, Version: m.Version, Action: action})
		if _, err := s.ChangeMemory(ctx, data); !errors.Is(err, want) {
			t.Fatal(action, err)
		}
	}
	visible := func() bool {
		t.Helper()
		j := f.send(trip, "Which hotels?")
		f.complete(j, "Small ones.")
		var material bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM summary_material WHERE topic_id=$1 AND body=$2)", trip, said).Scan(&material); err != nil {
			t.Fatal(err)
		}
		inPrompt := slices.ContainsFunc(j.history, func(l line) bool { return l.Body == said })
		if inPrompt != material {
			t.Fatal("prompt and summary disagree", inPrompt, material)
		}
		return inPrompt
	}
	first := review()
	if len(first) != 1 || first[0].Origin != "suggestion" {
		t.Fatal("no suggestion to decline", first)
	}
	change(first[0], "forget", nil) // What an older app sends.
	if len(notes()) != 0 || !visible() {
		t.Fatal("declining a guess hid the conversation")
	}
	if again := review(); len(again) != 0 {
		t.Fatal("a declined suggestion came back from the same message", again)
	}
	suggest := func() Note {
		t.Helper()
		if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			m, err := readMemory(ctx, tx, trip)
			if err != nil {
				return err
			}
			return m.apply(ctx, tx, MemoryChange{ChatID: trip, Version: m.Version, Action: "add", ID: newID(), Body: "Likes gardens", origin: "suggestion", sources: []string{newID()}})
		}); err != nil {
			t.Fatal(err)
		}
		return notes()[0]
	}
	change(suggest(), "decline", nil)
	if len(notes()) != 0 || !visible() {
		t.Fatal("the decline action hid the conversation")
	}
	n := suggest()
	data, _ := json.Marshal(MemoryChange{ChatID: f.chat, TopicID: trip, ID: n.ID, Version: n.Revision, Action: "edit", Body: n.Body})
	if _, err := s.ChangeMemory(ctx, data); err != nil {
		t.Fatal(err)
	}
	change(n, "decline", ErrMemoryStale)
	if len(notes()) != 1 {
		t.Fatal("declined a note that another device had confirmed")
	}
	change(n, "forget", nil)
	if visible() {
		t.Fatal("forgetting a confirmed note kept the conversation")
	}
	f.complete(f.send(trip, said), "Noted.")
	change(suggest(), "forget_source", nil)
	if visible() {
		t.Fatal("the owner could not hide what a suggestion came from")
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
	send("e1c1070e-d20f-4fda-a5ee-e76939e3ab60", "Remember that I LIVE IN BERN")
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
			if strings.Contains(l.Body, "Remember that") {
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

// An old habit must neither change a note nor reach Pip, who could only promise
// to forget something.
func TestTypedMemoryCommandsDatabase(t *testing.T) {
	f := disposable(t)
	f.wish(t, "I prefer direct trains")
	for body, want := range map[string]string{
		"/remember I like tea": "refused", "/private I like tea": "refused",
		"/correct direct => slow trains": "Memory", "/forget trains": "Memory", "/forget": "Memory", "Forget that I prefer direct trains.": "Memory", "please forget that trip": "Memory",
		"Forget that I said anything?": "queued", "Don't forget that I need a seat": "queued", "/forgetful people": "queued", "Remember that I like tea": "Saved",
	} {
		c := Command{CommandID: newID(), Body: body}
		_, err := f.store.Send(f.ctx, c, "")
		if want == "refused" {
			if !errors.Is(err, ErrWorkInvalid) {
				t.Errorf("%q: %v", body, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(body, err)
		}
		var state string
		var command bool
		if err := f.store.db.QueryRow(f.ctx, "SELECT state,memory_command FROM chat_entries WHERE message_id=$1", c.CommandID).Scan(&state, &command); err != nil {
			t.Fatal(err)
		}
		if want == "queued" {
			if state != "queued" || command {
				t.Errorf("%q did not go to Pip", body)
			}
			continue
		}
		rows := f.history(f.chat)
		if last := rows[len(rows)-1]; state != "completed" || !command || !strings.Contains(last.Body, want) {
			t.Errorf("%q: %s, %q", body, state, last.Body)
		}
	}
	c := Command{CommandID: newID(), Body: "/forget trains", File: &FileSpec{Kind: "image"}}
	if _, err := f.store.Send(f.ctx, c, ""); !errors.Is(err, ErrWorkInvalid) {
		t.Error("a command with a picture went to Pip", err)
	}
	m, err := readMemory(f.ctx, f.store.db, f.chat)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"I prefer direct trains", "I like tea"} {
		if !slices.ContainsFunc(m.Notes, func(n Note) bool { return n.Body == body && !n.Disputed }) {
			t.Error("lost or paused", body)
		}
	}
}
