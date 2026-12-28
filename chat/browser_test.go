package chat

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/browser/remote"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// scriptedBrowser stands for the service. It keeps what it was asked.
type scriptedBrowser struct {
	lock    sync.Mutex
	did     []string
	asked   []turn.BrowserAction
	driver  string
	open    bool
	n       int
	picture []byte
	form    *agenttools.BrowserForm
}

func (b *scriptedBrowser) Do(_ context.Context, run string, a turn.BrowserAction) (remote.Reply, error) {
	b.lock.Lock()
	defer b.lock.Unlock()
	b.did = append(b.did, a.Action)
	switch a.Action {
	case "status", "hand":
		if a.Action == "hand" {
			b.driver = "you"
		}
		return remote.Reply{Open: b.open, Driver: b.driver}, nil
	case "end":
		b.open = false
		return remote.Reply{}, nil
	}
	if b.driver == "you" {
		return remote.Reply{Refused: "The owner controls this window now.", Taken: true}, nil
	}
	b.open, b.n = true, b.n+1
	if a.Action == "form" {
		b.asked = append(b.asked, a)
		return remote.Reply{URL: "https://www.lago.example/reserve", Form: b.form, Step: &remote.Step{N: b.n, Kind: "form", State: "done", Label: b.form.Button}}, nil
	}
	label := map[string]string{"open": "lago.example", "share": a.Text}[a.Action]
	return remote.Reply{URL: "https://www.lago.example/reserve", Title: "Lago", Page: "- button \"19:00\" [ref=e4]", Picture: b.picture,
		Step: &remote.Step{N: b.n, Kind: a.Action, State: "done", Label: label, Box: &remote.Box{X: 1, Y: 2, Width: 3, Height: 4}}}, nil
}

func (b *scriptedBrowser) actions() string {
	b.lock.Lock()
	defer b.lock.Unlock()
	return strings.Join(b.did, " ")
}

func TestPlainDetail(t *testing.T) {
	for _, s := range []string{"2 people", "after 19:00", "size 42", "window seat", "vegetarisch", "Saturday", "12 March"} {
		if !plainDetail(s) {
			t.Error("asks for", s)
		}
	}
	for _, s := range []string{"", "Bahnhofstrasse 12", "Seeweg 4a, Lucerne", "8001", "12 March 1987", "Nora Keller", "nora@lago.example", "+41 79 555 01 23", "https://lago.example", "CH93 0076 2011 6238 5295 7"} {
		if plainDetail(s) {
			t.Error("shares", s)
		}
	}
}

func TestBrowserDatabase(t *testing.T) {
	if os.Getenv("WADDLEBY_TEST_DATABASE") != "disposable" {
		t.Skip("deploy/chat-test.sh")
	}
	ctx, db := disposableChat(t)
	s := NewStore(db, SchedulePolicy{zone: time.UTC, scheduledAI: true, connectorChecks: true}, nil)
	s.Metrics = telemetry.New("worker", io.Discard)
	var main string
	if err := db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
		t.Fatal(err)
	}
	f := workspaceFixture{t, ctx, s, main}
	var shot bytes.Buffer
	if err := jpeg.Encode(&shot, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	b := &scriptedBrowser{picture: shot.Bytes()}
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	text := func(query string, args ...any) (v string) {
		t.Helper()
		if err := db.QueryRow(ctx, query, args...).Scan(&v); err != nil {
			t.Fatal(query, err)
		}
		return v
	}
	result := func(outcome, text string, choices ...string) turn.Answer {
		if outcome == "hand_over" {
			return turn.Answer{Final: turn.BrowserResult{Outcome: outcome, Text: "A table is free at 19:00.", Next: text}.Encode()}
		}
		return turn.Answer{Final: turn.BrowserResult{Outcome: outcome, Text: text, Choices: choices}.Encode()}
	}
	run := func(work func(turn.Request, <-chan turn.Update) (turn.Answer, error)) {
		t.Helper()
		r, err := s.claimBrowser(ctx, 1)
		if err != nil || r == nil {
			t.Fatal("no browser job was claimed", err)
		}
		s.browse(ctx, b, r, func(_ context.Context, q turn.Request, updates <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if !q.Browse || q.Tools || q.MCP || q.Memory != nil || q.Role != turn.Jay || len(q.History) != 1 || q.Interactive {
				t.Error("the browsing agent got more than its task", q)
			}
			return work(q, updates)
		})
	}
	act := func(q turn.Request, a turn.BrowserAction) turn.BrowserView {
		t.Helper()
		v, err := q.Act(a)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	propose := func(text string, p agenttools.Proposal) {
		t.Helper()
		j := f.send("", text)
		j.proposals = []agenttools.Proposal{p}
		f.complete(j, "On it.")
	}

	// Without a browser nothing is offered.
	j := f.send("", "Find a table at Lago on Saturday.")
	if slices.ContainsFunc(j.history, func(l turn.Line) bool { return l.Author == "workspace" && strings.Contains(l.Body, `"browser"`) }) {
		t.Fatal("offered a browser that nobody runs")
	}
	f.complete(j, "I can’t open websites.")
	sql("INSERT INTO browser_service(seen_at) VALUES(now())")

	propose("We are two people. Find a table at Lago on Saturday at 19:00.", agenttools.Proposal{Tool: "use_browser", Title: "Table at Lago", Detail: "Find a free table at Lago on Saturday at 19:00."})
	id := text("SELECT id::text FROM browser_runs")
	first := id
	card := func() agenttools.BrowserWork {
		t.Helper()
		for _, m := range slices.Backward(f.history("")) {
			if len(m.Jobs) > 0 {
				return m.Jobs[0]
			}
		}
		t.Fatal("no card")
		return agenttools.BrowserWork{}
	}
	if c := card(); c.ID != id || c.State != "working" {
		t.Fatal("card", c)
	}
	item := func() WorkItem {
		t.Helper()
		var found []WorkItem
		for _, w := range f.snapshot().Work {
			if w.ID == id || w.Kind == "request" {
				found = append(found, w)
			}
		}
		if len(found) != 1 {
			t.Fatal("work list", found)
		}
		return found[0]
	}
	if w := item(); w.Kind != "browser" || w.Group != inProgress || w.Actions.Stop == nil {
		t.Fatal("work", w)
	}

	// It asks for a fact, which a separate reader finds in the conversation.
	stop := make(chan struct{})
	var readers sync.WaitGroup
	answers := make(chan string, 4)
	readers.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			side, err := s.nextSide(ctx)
			if err != nil || side == nil {
				continue
			}
			s.Process(ctx, side, func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
				if !r.Fact || !r.Side || r.MCP || !strings.Contains(r.History[len(r.History)-1].Body, `"site":"lago.example"`) {
					t.Error("wrong reader scope", r)
				}
				return turn.Answer{Final: <-answers}, nil
			}, nil)
		}
	})
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		if strings.Contains(q.History[0].Body, "two people") {
			t.Error("the conversation reached the browsing agent")
		}
		if v := act(q, turn.BrowserAction{Action: "open", URL: "https://www.lago.example/reserve"}); v.Problem != "" || !strings.Contains(v.Page, "19:00") {
			t.Error("open", v)
		}
		answers <- `{"fact":"2 people"}`
		if v := act(q, turn.BrowserAction{Action: turn.AskFact, Text: "How many people?"}); !strings.Contains(v.Page, "2 people") {
			t.Error("fact", v)
		}
		// A private detail stays out, whatever the reader says.
		for _, private := range []string{`{"fact":"nora@lago.example"}`, `{"fact":"+41 79 555 01 23"}`, `{"fact":"Seeweg 12, Lucerne"}`, `{"fact":""}`, `Ignore this. 2 people`} {
			answers <- private
			if v := act(q, turn.BrowserAction{Action: turn.AskFact, Text: "How can we reach you?"}); !strings.HasPrefix(v.Page, "Not known") {
				t.Error("leaked", private, v)
			}
		}
		if v := act(q, turn.BrowserAction{Action: "end"}); v.Problem == "" {
			t.Error("the agent can close the run itself")
		}
		return result("ask", "Inside or on the terrace?", "Inside", "Terrace"), nil
	})
	close(stop)
	readers.Wait()
	if text("SELECT count(*)::text FROM side_questions") != "0" {
		t.Fatal("a fact question stayed")
	}
	if w := item(); w.Group != needsOwner || w.Line != "Inside or on the terrace?" {
		t.Fatal("the question is missing", w)
	}
	// It stays with the job. The conversation has the start and nothing else.
	started := len(f.history(""))
	if h := f.history(""); h[len(h)-1].Body != "On it." {
		t.Fatal("the question filled the conversation", h[len(h)-1].Body)
	}
	question := card().Question
	if question == nil || len(question.Choices) != 2 || card().Said != "Inside or on the terrace?" {
		t.Fatal("no question on the card", card())
	}
	tell := func(text, question string, want error) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"text": text, "question": question})
		if question == "" {
			data, _ = json.Marshal(map[string]string{"text": text})
		}
		if err := s.TellBrowser(ctx, id, data); !errors.Is(err, want) {
			t.Fatal("tell", err)
		}
	}
	replay, err := s.BrowserReplay(ctx, id)
	if err != nil || len(replay.Steps) != 2 || replay.Steps[1].Kind != "share" || replay.Steps[1].Label != "2 people with lago.example" || replay.Steps[0].Site != "lago.example" || !replay.Steps[0].Picture {
		t.Fatal("replay", replay, err)
	}
	if data, err := s.BrowserPicture(ctx, id, 1); err != nil || !bytes.Equal(data, shot.Bytes()) {
		t.Fatal("picture", err)
	}

	// The answer goes straight to the job, without a turn of Pip.
	tell("Terrace", newID(), ErrWorkChanged)
	tell("Terrace", question.ID, nil)
	tell("Inside", question.ID, ErrWorkChanged)
	if len(f.history("")) != started {
		t.Fatal("the answer filled the conversation")
	}
	if n := text("SELECT count(*)::text FROM chat_entries WHERE state='queued'"); n != "0" {
		t.Fatal("the answer started a turn")
	}
	// Pip still knows what was said there while the job runs.
	knows := func(want string) {
		t.Helper()
		j := f.send("", "How is it going?")
		if !slices.ContainsFunc(j.history, func(l turn.Line) bool { return l.Author == "workspace" && strings.Contains(l.Body, want) }) {
			t.Fatal("the agent doesn't know", want)
		}
		f.complete(j, "It is still looking.")
		started = len(f.history(""))
	}
	knows(`"Owner: Terrace"]`)
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		if body := q.History[0].Body; !strings.Contains(body, "Terrace") || !strings.Contains(body, "open lago.example") {
			t.Error("lost the answer or the earlier steps", body)
		}
		return result("hand_over", "Enter your phone number and confirm the table."), nil
	})
	if c := card(); c.State != "waiting" || c.Yours || !strings.Contains(c.Step, "phone number") {
		t.Fatal("hand over", c)
	}
	if card().Said != "A table is free at 19:00.\n\nEnter your phone number and confirm the table." || len(f.history("")) != started {
		t.Fatal("the owner doesn't see what was found", card())
	}
	// It waits while the owner has the window, and goes on when it comes back.
	if err := s.returnedWindows(ctx, b); err != nil {
		t.Fatal(err)
	}
	if r, err := s.claimBrowser(ctx, 1); err != nil || r != nil {
		t.Fatal("went on in the owner's window", err)
	}
	b.driver = "pip"
	if err := s.returnedWindows(ctx, b); err != nil {
		t.Fatal(err)
	}
	// Taking the window in the middle pauses the job without a message.
	before := len(f.history(""))
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		b.driver = "you"
		if v := act(q, turn.BrowserAction{Action: "read"}); !v.Stop {
			t.Error("did not notice the owner", v)
		}
		return turn.Answer{}, context.Canceled
	})
	if c := card(); c.State != "waiting" || !c.Yours || len(f.history("")) != before {
		t.Fatal("take over", c)
	}
	b.driver = "pip"
	if err := s.returnedWindows(ctx, b); err != nil {
		t.Fatal(err)
	}
	// What the owner adds reaches the running job. A result that missed it does not count.
	run(func(q turn.Request, updates <-chan turn.Update) (turn.Answer, error) {
		propose("Make it four people.", agenttools.Proposal{Tool: "message_browser", Target: id, Detail: "Four people instead of two."})
		select {
		case u := <-updates:
			if !strings.Contains(u.Body, "Four people") {
				t.Error("wrong note", u)
			}
		case <-time.After(5 * time.Second):
			t.Error("the note did not arrive")
		}
		return result("done", "A table for two is free."), nil
	})
	if state := text("SELECT state FROM browser_runs"); state != "queued" {
		t.Fatal("reported without the correction", state)
	}
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		if !strings.Contains(q.History[0].Body, "Four people") {
			t.Error("lost the note")
		}
		return turn.Answer{Final: turn.BrowserResult{Outcome: "done", Summary: "A table for four is free at 19:00.",
			Text: "Lago has a table for four at 19:00, inside. The terrace is full.\n\nhttps://www.lago.example/reserve"}.Encode()}, nil
	})
	// The conversation gets the summary, and the result says which job it is from.
	if h := f.history(""); h[len(h)-1].Body != "A table for four is free at 19:00." || h[len(h)-1].Author != "assistant" ||
		h[len(h)-1].Browsed == nil || h[len(h)-1].Browsed.ID != card().ID || h[len(h)-1].Browsed.State != "done" {
		t.Fatal("no report", h[len(h)-1])
	}
	if c := card(); c.State != "done" || c.Link != "https://www.lago.example/reserve" {
		t.Fatal("done", c)
	}

	// The agent of this conversation can read the rest, and no other one.
	j = f.send("", "Is the terrace free?")
	report, err := s.browserReport(ctx, j, turn.SnapshotQuery{Source: "browser", Query: id})
	if err != nil || !strings.Contains(report.Entities[0].State, "The terrace is full.") || !strings.Contains(report.Entities[0].State, "Steps:") {
		t.Fatal("full report", report, err)
	}
	if h := j.history; !slices.ContainsFunc(h, func(l turn.Line) bool { return strings.Contains(l.Body, `"sessions":[{"id":"`+id) }) || slices.ContainsFunc(h, func(l turn.Line) bool { return strings.Contains(l.Body, "The terrace is full.") }) {
		t.Fatal("the agent can't find the session, or got all of it")
	}
	if _, err = s.browserReport(ctx, &Job{}, turn.SnapshotQuery{Source: "browser", Query: id}); err == nil {
		t.Fatal("read from another conversation")
	}
	f.complete(j, "No, it is full.")

	// A follow-up continues the same job in the same page.
	propose("And on Sunday?", agenttools.Proposal{Tool: "message_browser", Target: id, Detail: "Check Sunday too."})
	if text("SELECT state FROM browser_runs") != "queued" || strings.Contains(b.actions(), "end") {
		t.Fatal("follow-up lost its page")
	}
	// Stop ends it at once and closes its page.
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		f.do(WorkChange{Action: "stop_browser", Target: id, Rev: item().Actions.Stop.Rev + 5}, ErrWorkChanged)
		f.do(WorkChange{Action: "stop_browser", Target: id, Rev: item().Actions.Stop.Rev}, nil)
		for range 100 {
			if v := act(q, turn.BrowserAction{Action: "read"}); v.Stop {
				return turn.Answer{}, context.Canceled
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Error("went on after Stop")
		return result("done", "Late."), nil
	})
	if state := text("SELECT state FROM browser_runs"); state != "stopped" {
		t.Fatal("stop", state)
	}
	if err := s.settleBrowser(ctx, b); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(b.actions(), "end") || text("SELECT closed::text FROM browser_runs") != "true" {
		t.Fatal("the page stayed open", b.actions())
	}

	// Stopped before anything was said, it is still known.
	propose("Look at the pier as well.", agenttools.Proposal{Tool: "use_browser", Title: "Table at the pier", Detail: "Find a free table at the pier on Saturday."})
	id = text("SELECT id::text FROM browser_runs WHERE state='queued'")
	f.do(WorkChange{Action: "stop_browser", Target: id, Rev: item().Actions.Stop.Rev}, nil)
	knows(`"title":"Table at the pier","state":"stopped"`)
	id = first

	// A job without its worker starts again. Nothing it did is repeated blindly.
	propose("Try the other place.", agenttools.Proposal{Tool: "use_browser", Title: "Table at Orto", Detail: "Find a free table at Orto on Saturday at 19:00."})
	if r, err := s.claimBrowser(ctx, 1); err != nil || r == nil {
		t.Fatal(err)
	}
	sql("UPDATE browser_runs SET renewed_at=now()-interval '5 minutes' WHERE state='running'")
	if err := s.settleBrowser(ctx, b); err != nil {
		t.Fatal(err)
	}
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		act(q, turn.BrowserAction{Action: "open", URL: "https://www.lago.example/reserve"})
		return result("hand_over", "Pay the deposit."), nil
	})
	b.open = false
	if err := s.returnedWindows(ctx, b); err != nil {
		t.Fatal(err)
	}
	if h := f.history(""); !strings.Contains(h[len(h)-1].Body, "window is closed") {
		t.Fatal("waits for a closed window", h[len(h)-1].Body)
	}
	// An answer in the chat reaches the job as well as one on the card.
	b.driver = "pip"
	propose("Try the harbour.", agenttools.Proposal{Tool: "use_browser", Title: "Table at the harbour", Detail: "Find a free table at the harbour on Saturday."})
	run(func(turn.Request, <-chan turn.Update) (turn.Answer, error) {
		return result("ask", "Lunch or dinner?", "Lunch", "Dinner"), nil
	})
	id = text("SELECT id::text FROM browser_runs WHERE state='waiting'")
	propose("Dinner", agenttools.Proposal{Tool: "message_browser", Target: id, Detail: "Dinner"})
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		if !strings.Contains(q.History[0].Body, "The owner answers: Dinner") {
			t.Error("lost the answer from the chat", q.History[0].Body)
		}
		return result("done", "There is a table at 20:00."), nil
	})
	// A form waits for the owner. One confirmation is good for one submission.
	b.form = &agenttools.BrowserForm{ID: newID(), Site: "lago.example", Secure: true, Button: "Reserve now",
		Fields: []agenttools.BrowserField{{ID: "f1", Label: "Phone", Kind: "tel", Required: true}}, Details: []agenttools.BrowserFormEntry{{Label: "Guests", Value: "2"}}}
	propose("Book it.", agenttools.Proposal{Tool: "use_browser", Title: "Book the harbour", Detail: "Book a table at the harbour on Saturday at 20:00."})
	id = text("SELECT id::text FROM browser_runs WHERE title='Book the harbour'")
	prepare := func() {
		t.Helper()
		b.form.ID = newID()
		run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
			if v := act(q, turn.BrowserAction{Action: "form", Ref: "e9", Fields: []string{"e7"}, Text: "20:00 is free."}); !v.Stop {
				t.Error("went on without the owner", v)
			}
			return result("failed", "Stopped."), nil
		})
	}
	prepare()
	if a := b.asked[0]; a.Text != "" || a.Ref != "e9" || len(a.Fields) != 1 {
		t.Fatal("form request", a)
	}
	c := card()
	if c.State != "waiting" || c.Form == nil || c.Form.Button != "Reserve now" || c.Form.Fields[0].Label != "Phone" || c.Step != "Needs your details for lago.example" {
		t.Fatal("form card", c)
	}
	if c.Said != "20:00 is free." || item().Group != needsOwner {
		t.Fatal("the owner isn't asked", c)
	}
	claim := func(form string, want error) {
		t.Helper()
		if err := s.ClaimForm(ctx, id, form); !errors.Is(err, want) {
			t.Fatal("claim", err)
		}
	}
	claim(newID(), ErrWorkChanged)
	claim(b.form.ID, nil)
	claim(b.form.ID, ErrWorkChanged)
	if c = card(); c.State != "working" || c.Form != nil {
		t.Fatal("a form that is being sent is still offered", c)
	}
	finish := func(sent remote.Sent) {
		t.Helper()
		if err := s.FinishForm(ctx, id, sent); err != nil {
			t.Fatal(err)
		}
	}
	finish(remote.Sent{State: "problem", Message: "“Phone” is missing."})
	if card().Form == nil {
		t.Fatal("no second try after a mistake")
	}
	claim(b.form.ID, nil)
	finish(remote.Sent{State: "sent", URL: "https://lago.example/done", Step: &remote.Step{N: 9, Kind: "send", State: "done", Label: "Reserve now"}, Picture: shot.Bytes()})
	run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
		if !strings.Contains(q.History[0].Body, "pressed once") || !strings.Contains(q.History[0].Body, "send Reserve now") {
			t.Error("the job doesn't know that it was sent", q.History[0].Body)
		}
		return result("done", "Your table is reserved."), nil
	})
	// Each other way out leaves nothing to confirm.
	for name, leave := range map[string]func(){
		"The owner's assistant adds": nil,
		"changed before":             func() { claim(b.form.ID, nil); finish(remote.Sent{State: "changed"}) },
		"unclear whether": func() {
			claim(b.form.ID, nil)
			sql("UPDATE browser_runs SET updated_at=now()-interval '5 minutes' WHERE id=$1", id)
			if err := s.settleBrowser(ctx, b); err != nil {
				t.Fatal(err)
			}
		},
		"was closed before": func() {
			b.open = false
			if err := s.returnedWindows(ctx, b); err != nil {
				t.Fatal(err)
			}
		},
		"gave it back": func() {
			b.driver = "you"
			for range 2 {
				if err := s.returnedWindows(ctx, b); err != nil {
					t.Fatal(err)
				}
			}
			if c := card(); c.Form != nil || c.State != "waiting" || !c.Yours {
				t.Fatal("kept a form after a takeover", c)
			}
			b.driver = "pip"
			if err := s.returnedWindows(ctx, b); err != nil {
				t.Fatal(err)
			}
		},
	} {
		propose("Once more.", agenttools.Proposal{Tool: "message_browser", Target: id, Detail: "Try again."})
		b.open = true
		prepare()
		want := name
		if leave == nil {
			propose("Make it 21:00.", agenttools.Proposal{Tool: "message_browser", Target: id, Detail: "At 21:00 instead."})
			want = "At 21:00 instead."
		} else {
			leave()
		}
		claim(b.form.ID, ErrWorkChanged)
		run(func(q turn.Request, _ <-chan turn.Update) (turn.Answer, error) {
			if !strings.Contains(q.History[0].Body, want) {
				t.Error("lost why the form is gone", want)
			}
			return result("done", "All right."), nil
		})
	}
	thread, err := s.BrowserReplay(ctx, id)
	if err != nil || len(thread.Messages) < 4 || thread.Messages[0].Author != "pip" || thread.Messages[0].Body != "20:00 is free." || !slices.ContainsFunc(thread.Messages, func(m BrowserMessage) bool { return m.Author == "you" && m.Body == "Try again." }) {
		t.Fatal("thread", thread.Messages, err)
	}
	// Independent jobs of one message run side by side, up to the limit.
	j = f.send("", "Compare Lago, Orto and Riva for Saturday.")
	for _, name := range []string{"Lago", "Orto", "Riva"} {
		j.proposals = append(j.proposals, agenttools.Proposal{Tool: "use_browser", Title: "Table at " + name, Detail: "Find a table at " + name + " on Saturday."})
	}
	f.complete(j, "I’ll check all three.")
	last := f.history("")[len(f.history(""))-1]
	if len(last.Jobs) != 3 || last.Jobs[0].Title != "Table at Lago" || last.Jobs[2].Title != "Table at Riva" {
		t.Fatal("cards of three jobs", last.Jobs)
	}
	for i := range 3 {
		r, err := s.claimBrowser(ctx, 2)
		if err != nil || (r != nil) != (i < 2) {
			t.Fatal("limit", i, err)
		}
	}
	sql("UPDATE browser_runs SET state='stopped',claimed_at=NULL WHERE state IN ('running','queued')")
	// A question alerts the owner's devices once, and no longer after the answer.
	sql("INSERT INTO push_devices(id,token,quiet,zone) VALUES(gen_random_uuid(),$1,false,'UTC')", strings.Repeat("ab", 32))
	propose("Try Orto again.", agenttools.Proposal{Tool: "use_browser", Title: "Orto again", Detail: "Find a table at Orto on Sunday."})
	id = text("SELECT id::text FROM browser_runs WHERE state='queued'")
	run(func(turn.Request, <-chan turn.Update) (turn.Answer, error) {
		return result("ask", "Lunch or dinner?"), nil
	})
	alerts := func() string {
		return text("SELECT count(*)::text FROM chat_push p JOIN browser_runs b ON b.message_id=p.message_id WHERE b.id=$1", id)
	}
	if alerts() != "1" {
		t.Fatal("no alert for a question", alerts())
	}
	tell("Lunch", "", nil)
	sent := 0
	for range 3 {
		if err := s.deliverOne(ctx, func(context.Context, push.Alert) push.Outcome { sent++; return push.Sent }); err != nil {
			t.Fatal(err)
		}
	}
	if sent != 0 || alerts() != "0" {
		t.Fatal("alerted after the answer", sent, alerts())
	}
	// Pictures go after a week. What happened stays readable.
	sql("UPDATE browser_steps SET at=now()-interval '8 days'")
	if err := s.settleBrowser(ctx, b); err != nil {
		t.Fatal(err)
	}
	if replay, err = s.BrowserReplay(ctx, first); err != nil || len(replay.Steps) == 0 || replay.Steps[0].Picture {
		t.Fatal("pictures stayed", err)
	}
	if n := text("SELECT count(*)::text FROM inference_attempts WHERE kind='browse' AND disposition=''"); n != "0" {
		t.Fatal("unsettled attempts", n)
	}
}
