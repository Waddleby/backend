package chat

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/telemetry"
	"waddleby.local/waddleby/turn"
)

// Research, private work and tasks send the browsing agent as well.
func TestBrowserHelpDatabase(t *testing.T) {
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
	b := &scriptedBrowser{}
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(query, err)
		}
	}
	text := func(query string, args ...any) (v string) {
		t.Helper()
		if err := db.QueryRow(ctx, query, args...).Scan(&v); err != nil {
			t.Fatal(query, err)
		}
		return v
	}
	run := func(jobs int, alone bool, summary, report string) {
		t.Helper()
		r, err := s.claimBrowser(ctx, jobs)
		if err != nil || r == nil {
			t.Fatal("no browser job was claimed", err)
		}
		s.browse(ctx, b, r, func(_ context.Context, q turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
			if q.Alone != alone {
				t.Error("alone", q.Alone)
			}
			if v, err := q.Act(turn.BrowserAction{Action: "open", URL: "https://www.lago.example/"}); err != nil || v.Problem != "" {
				t.Error("open", v, err)
			}
			if alone {
				// Without the owner there is nothing to confirm and nobody to ask.
				for _, action := range []string{"form", turn.AskFact} {
					if v, err := q.Act(turn.BrowserAction{Action: action, Ref: "e4", Text: "How many people?"}); err != nil || v.Problem == "" {
						t.Error("research could", action, v, err)
					}
				}
			}
			return turn.Answer{Final: turn.BrowserResult{Outcome: "done", Summary: summary, Text: report}.Encode()}, nil
		})
	}
	sql("INSERT INTO browser_service(seen_at) VALUES(now())")

	// Research waits for the report. The conversation doesn't get it.
	before := len(f.history(""))
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	var sites []string
	research := &Job{id: newID(), topic: main, research: true}
	go func() {
		out, err := s.askBrowser(ctx, research, turn.BrowserTask{Title: "Prices in June", Goal: "Price of a double room at Lake Hotel on 12 June"}, func(host string) { sites = append(sites, host) })
		got <- answer{out, err}
	}()
	waitUntil := func(query string) {
		t.Helper()
		for range 100 {
			var ok bool
			if err := db.QueryRow(ctx, query).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("timed out", query)
	}
	waitUntil("SELECT EXISTS(SELECT FROM browser_runs WHERE asker='research' AND state='queued')")
	run(3, true, "CHF 240.", "A double room costs CHF 240 on 12 June.")
	if a := <-got; a.err != nil || !strings.Contains(a.text, "CHF 240 on 12 June") || !slices.Equal(sites, []string{"lago.example"}) {
		t.Fatal("research", a, sites)
	}
	if len(f.history("")) != before || slices.ContainsFunc(f.snapshot().Work, func(w WorkItem) bool { return w.Kind == "browser" }) {
		t.Fatal("research put its browser job into the conversation or the task list")
	}
	// A stopped research turn takes its job with it.
	stopped, cancel := context.WithCancel(ctx)
	go func() {
		_, err := s.askBrowser(stopped, research, turn.BrowserTask{Title: "Another", Goal: "Another price"}, nil)
		got <- answer{err: err}
	}()
	waitUntil("SELECT EXISTS(SELECT FROM browser_runs WHERE title='Another' AND state='queued')")
	cancel()
	if a := <-got; !errors.Is(a.err, context.Canceled) || text("SELECT state FROM browser_runs WHERE title='Another'") != "stopped" {
		t.Fatal("left a job behind", a.err)
	}
	// The same if its process is gone.
	sql("INSERT INTO browser_runs(topic_id,title,goal,step,asker,asker_id,wanted_at) VALUES($1,'Lost','Lost','Starting','research',$2,now()-interval '5 minutes')", main, newID())
	if err := s.settleBrowser(ctx, b); err != nil || text("SELECT state FROM browser_runs WHERE title='Lost'") != "stopped" {
		t.Fatal("kept a job that nobody waits for", err)
	}

	// The owner's job goes first, and helpers leave the last place free.
	for _, title := range []string{"Help 1", "Help 2"} {
		sql("INSERT INTO browser_runs(topic_id,title,goal,step,created_at,asker,asker_id,wanted_at) VALUES($1,$2,'x','Starting',now()-interval '1 minute','research',$3,now())", main, title, newID())
	}
	j := f.send("", "Find a table at Lago.")
	j.proposals = []agenttools.Proposal{{Tool: "use_browser", Title: "Table at Lago", Detail: "Find a table at Lago."}}
	f.complete(j, "On it.")
	first, err := s.claimBrowser(ctx, 2)
	if err != nil || first == nil || first.title != "Table at Lago" || first.alone() {
		t.Fatal("the owner waits behind research", first, err)
	}
	sql("UPDATE browser_runs SET state='stopped',claimed_at=NULL WHERE id=$1", first.id)
	if r, err := s.claimBrowser(ctx, 2); err != nil || r == nil || r.title != "Help 1" {
		t.Fatal("help", r, err)
	}
	if r, err := s.claimBrowser(ctx, 2); err != nil || r != nil {
		t.Fatal("research took the last place", r, err)
	}
	sql("UPDATE browser_runs SET state='stopped',claimed_at=NULL WHERE state IN ('queued','running')")

	// Private work pauses and resumes with the report.
	worker := text("INSERT INTO agent_jobs(job_key,topic_id,kind,objective,state,claimed_at) VALUES('worker:help',$1,'worker','Can the booking be cancelled?','running',now()) RETURNING id::text", main)
	private := &Job{id: worker, topic: main, private: &privateJob{kind: "worker", objective: "Can the booking be cancelled?"},
		history: []turn.Line{{Body: `{"evidence":"Booking 48213377 for Nora Keller at Lake Hotel, CHF 9,400"}`}}}
	decide := func(text string) (state string, err error) {
		t.Helper()
		err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			var e error
			state, _, e = private.workerResult(ctx, tx, text)
			return e
		})
		return state, err
	}
	for _, goal := range []string{"Terms for booking 48213377", "Can Nora Keller cancel at Lake Hotel"} {
		if state, err := decide(`{"action":"use_browser","title":"Terms","detail":"` + goal + `"}`); err != nil || state != "queued" {
			t.Fatal("private goal", state, err)
		}
	}
	if n := text("SELECT count(*)::text FROM browser_runs WHERE asker='worker'"); n != "0" {
		t.Fatal("private details reached the browser", n)
	}
	if !strings.Contains(text("SELECT body FROM agent_signals WHERE job_id=$1 ORDER BY revision DESC LIMIT 1", worker), "private details") {
		t.Fatal("the worker doesn't learn why")
	}
	if state, err := decide(`{"action":"use_browser","title":"Cancellation rules","detail":"Until when can a room be cancelled for free on lago.example?"}`); err != nil || state != "waiting" {
		t.Fatal("public goal", state, err)
	}
	sql("UPDATE agent_jobs SET state='waiting',claimed_at=NULL WHERE id=$1", worker)
	run(3, true, "Free until noon.", "Free cancellation until noon on the day before.")
	if text("SELECT state FROM agent_jobs WHERE id=$1", worker) != "queued" || !strings.Contains(text("SELECT body FROM agent_signals WHERE job_id=$1 ORDER BY revision DESC LIMIT 1", worker), "until noon on the day before") {
		t.Fatal("the worker did not get the report")
	}
	sql("UPDATE agent_jobs SET state='cancelled' WHERE id=$1", worker)

	// A task sleeps and continues with the reports of all its jobs.
	task := newID()
	f.do(WorkChange{Action: "create_task", CommandID: task, Title: "Compare two hotels for June"}, nil)
	items := f.snapshot().Work
	start := items[slices.IndexFunc(items, func(w WorkItem) bool { return w.ID == task })].Actions.Start
	f.do(WorkChange{Action: start.Action, Target: start.Target, Rev: start.Rev}, nil)
	j, err = s.claim(ctx)
	if err != nil || j == nil || j.task != task {
		t.Fatal("task turn", j, err)
	}
	j.proposals = []agenttools.Proposal{{Tool: "use_browser", Title: "Lake Hotel", Detail: "Price at Lake Hotel in June"}, {Tool: "use_browser", Title: "Hill Hotel", Detail: "Price at Hill Hotel in June"},
		{Tool: "settle_task", State: "done", Status: "Compared"}}
	f.complete(j, "I’ll check both sites.")
	if state := text("SELECT state FROM chat_tasks WHERE id=$1", task); state != "waiting" {
		t.Fatal("the task didn't wait for its pages", state)
	}
	left := text("SELECT turns_left::text FROM chat_tasks WHERE id=$1", task)
	count := len(f.history(""))
	run(3, false, "CHF 240.", "Lake Hotel costs CHF 240.")
	if j, err = s.claim(ctx); err != nil || j != nil {
		t.Fatal("went on before the second page", j, err)
	}
	run(3, false, "CHF 180.", "Hill Hotel costs CHF 180.")
	if j, err = s.claim(ctx); err != nil || j == nil || j.task != task || !strings.Contains(j.owner, "CHF 240") || !strings.Contains(j.owner, "CHF 180") {
		t.Fatal("the task did not continue with both reports", j, err)
	}
	if len(f.history("")) != count || text("SELECT turns_left::text FROM chat_tasks WHERE id=$1", task) != left {
		t.Fatal("reports of a task became messages, or used up a turn")
	}
	j.proposals = []agenttools.Proposal{{Tool: "settle_task", State: "done", Status: "Hill Hotel is cheaper"}}
	f.complete(j, "Hill Hotel is cheaper, CHF 180.")
}
