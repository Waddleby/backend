package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/publicsuffix"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/browser/remote"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

// Browser performs actions for one run. Tests replace it.
type Browser interface {
	Do(ctx context.Context, run string, a turn.BrowserAction) (remote.Reply, error)
}

const (
	// A follow-up shortly afterwards finds the page still open.
	browserKeep = 10 * time.Minute
	// Nobody came to answer or to finish the step.
	browserPatience = 6 * time.Hour
	// A request that nobody answered can be asked again for this long.
	browserParked = 7 * 24 * time.Hour
	browserReplay = 7 * 24 * time.Hour
	// Then a finished job is gone. Its result stays in the conversation. An
	// earlier job whose message only has a summary stays, because it has the rest.
	browserHistory = 90 * 24 * time.Hour
	// So many finished jobs keep their page for a follow-up.
	browserKept = 3
)

// browserRun is one turn of the browsing agent.
type browserRun struct {
	id, topic, message, title, goal, link string
	rev                                   int64
	lease                                 time.Time
	notes                                 []browserNote
	steps                                 []string
	// What the job told the owner last. A new turn knows nothing else of what it found.
	said string
	// What it saved on the way, with the page of each.
	findings []browserFinding
	// The fact questions so far. A page could try to ask for many.
	facts int
	// The owner controls the window now, so the run waits for it.
	taken bool
	// A form that waits for the owner, and what to tell them about it.
	form  *agenttools.BrowserForm
	found string
	// The job had more than one tab. tabs are the addresses of those it has. They
	// are nil until the browser answers in this turn, and empty with one tab.
	several bool
	tabs    map[string]string
	// What the model said the current step is for.
	doing string
	// Who waits for the report if it is not the conversation.
	asker, askerID string
}

// alone reports a job without the owner. It reads and does nothing else.
func (r *browserRun) alone() bool { return r.asker == "research" || r.asker == "worker" }

type browserNote struct {
	N    int64
	Body string
}

type browserView struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	Step  string `json:"step,omitempty"`
	// Question is what the job asked the owner.
	Question string `json:"question,omitempty"`
	// Thread is what was last said in the job itself, which the conversation doesn't show.
	Thread []string `json:"thread,omitempty"`
}

// browserContext is what a conversation knows about its own jobs.
type browserContext struct {
	Available bool          `json:"available"`
	Runs      []browserView `json:"runs,omitempty"`
	// Sessions are over. The conversation has the summary of those with a result, and read_browser the rest.
	Sessions []browserSession `json:"sessions,omitempty"`
}

type browserSession struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	Day   string `json:"day"`
}

// A session from before the boundary, or started by an answer that rests on
// hidden input, is no longer the agent's business.
const browserSeen = `created_at>coalesce(history_hidden_at(topic_id),'-infinity') AND (message_id IS NULL OR agent_sees(message_id))`

func (j *Job) loadBrowser(ctx context.Context, tx pgx.Tx) (*browserContext, error) {
	var c browserContext
	j.browserRuns, j.browsed = nil, nil
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM browser_service WHERE seen_at>now()-interval '2 minutes')").Scan(&c.Available); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text,title,state,to_char(updated_at,'YYYY-MM-DD') FROM browser_runs WHERE topic_id=$1
 AND state IN ('done','failed','stopped') AND `+browserSeen+` AND (asker IN ('','task') OR EXISTS(SELECT FROM browser_messages WHERE run_id=browser_runs.id)) ORDER BY updated_at DESC LIMIT 8`, j.topic)
	if err != nil {
		return nil, err
	}
	if c.Sessions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[browserSession]); err != nil {
		return nil, err
	}
	for _, r := range c.Sessions {
		j.browsed = append(j.browsed, r.ID)
	}
	if !c.Available {
		if len(c.Sessions) == 0 {
			return nil, nil
		}
		return &c, nil
	}
	rows, err = tx.Query(ctx, `SELECT id::text,title,state,step,coalesce(question->>'text',''),
 CASE WHEN state IN ('queued','running','waiting') THEN ARRAY(SELECT CASE m.author WHEN 'you' THEN 'Owner: ' ELSE 'Browser: ' END||left(m.body,300)
  FROM (SELECT n,author,body FROM browser_messages WHERE run_id=browser_runs.id ORDER BY n DESC LIMIT 4) m ORDER BY m.n) END
 FROM browser_runs WHERE topic_id=$1 AND `+browserSeen+`
 AND (state IN ('queued','running','waiting') OR NOT closed AND state IN ('done','failed')) ORDER BY updated_at DESC LIMIT 6`, j.topic)
	if err != nil {
		return nil, err
	}
	c.Runs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[browserView])
	for _, r := range c.Runs {
		j.browserRuns = append(j.browserRuns, r.ID)
	}
	return &c, err
}

// browserReport is everything the conversation doesn't show of a session.
func (s *Store) browserReport(ctx context.Context, j *Job, q turn.SnapshotQuery) (turn.SnapshotPage, error) {
	var page turn.SnapshotPage
	if q.Offset != 0 || !slices.Contains(j.browsed, q.Query) {
		return page, ErrWorkInvalid
	}
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	run, err := s.BrowserReplay(ctx, q.Query)
	if err != nil {
		return page, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s)\n", run.Title, run.State)
	// The newest report is last, and a follow-up can have several.
	for _, m := range run.Messages {
		who := "Browser"
		if m.Author == "you" {
			who = "Owner"
		}
		fmt.Fprintf(&b, "\n%s, %s:\n%s\n", who, m.At.UTC().Format("2006-01-02 15:04"), m.Body)
	}
	text := lastBytes(b.String(), 24<<10)
	b.Reset()
	for _, v := range run.Steps {
		fmt.Fprintf(&b, "\n- %s %s", v.Kind, v.Label)
		if v.State == "failed" {
			b.WriteString(" (failed)")
		}
	}
	if b.Len() > 0 {
		text += "\nSteps:" + lastBytes(b.String(), 4<<10)
	}
	return turn.SnapshotPage{Total: 1, Entities: []turn.SnapshotItem{{ID: q.Query, State: text}}}, nil
}

// lastBytes keeps the end of a text that is too long.
func lastBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return "…" + strings.ToValidUTF8(text[len(text)-limit:], "")
}

// useBrowser applies an accepted tool call together with the reply that announces it.
func (j *Job) useBrowser(ctx context.Context, tx pgx.Tx, message string, p agenttools.Proposal) error {
	if !j.interactive && j.task == "" || j.scheduled || j.event || j.callback != "" || j.owner == "" {
		return ErrWorkInvalid
	}
	if p.Tool == "use_browser" {
		asker := ""
		if j.task != "" {
			asker = "task"
			if err := browserBudget(ctx, tx, j.task, taskSessions); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "INSERT INTO browser_runs(topic_id,message_id,title,goal,step,created_at,asker,asker_id) VALUES($1,$2,$3,$4,'Starting',clock_timestamp(),$5,NULLIF($6,'')::uuid)",
			j.topic, message, p.Title, p.Detail, asker, j.task)
		return err
	}
	if !slices.Contains(j.browserRuns, p.Target) {
		return ErrWorkInvalid
	}
	if p.Tool == "stop_browser" {
		return stopBrowser(ctx, tx, p.Target)
	}
	again, err := tellBrowser(ctx, tx, p.Target, p.Detail, "")
	if err != nil || !again {
		return err
	}
	// The card moves to the newest message about this job.
	_, err = tx.Exec(ctx, "UPDATE browser_runs SET message_id=$2 WHERE id=$1", p.Target, message)
	return err
}

// tellBrowser gives a job the owner's words. It returns true if the job starts
// again with them. A job that waits for its window still waits for it.
func tellBrowser(ctx context.Context, tx pgx.Tx, id, text, question string) (bool, error) {
	var state, waits, asked, askedID string
	var choices []string
	err := tx.QueryRow(ctx, "SELECT state,waits_for,coalesce(question->>'text',''),coalesce(question->>'id',''),ARRAY(SELECT jsonb_array_elements_text(question->'choices')) FROM browser_runs WHERE id=$1 AND state<>'stopped' FOR UPDATE", id).Scan(&state, &waits, &asked, &askedID, &choices)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (question != "" && question != askedID || waits == "sending") {
		return false, ErrWorkChanged
	}
	if err != nil {
		return false, err
	}
	note := text
	if waits == "answer" {
		note = "You asked: " + clipBytes(asked, 1000) + "\nThe owner answers: " + text
	}
	if waits == "again" {
		note = askedAgain + "\nThe owner says: " + text
	}
	if _, err = tx.Exec(ctx, "INSERT INTO browser_notes(run_id,body) VALUES($1,$2)", id, clipBytes(note, 4096)); err != nil {
		return false, err
	}
	if waits == "answer" {
		err = sayDecision(ctx, tx, id, "you", text, answered(asked, text, choices))
	} else {
		err = sayBrowser(ctx, tx, id, "you", text)
	}
	if err != nil {
		return false, err
	}
	if state == "queued" || state == "running" || waits == "window" {
		_, err = tx.Exec(ctx, "UPDATE browser_runs SET updated_at=now() WHERE id=$1", id)
		return false, err
	}
	_, err = tx.Exec(ctx, "UPDATE browser_runs SET state='queued',waits_for='',question=NULL,form=NULL,step='Continues',closed=false,rev=rev+1,updated_at=now() WHERE id=$1", id)
	return true, err
}

// sayBrowser adds to the thread of a job, which stays out of the conversation.
func sayBrowser(ctx context.Context, tx pgx.Tx, id, author, text string) error {
	if text = clipBytes(strings.TrimSpace(text), 8192); text == "" {
		return nil
	}
	_, err := tx.Exec(ctx, "INSERT INTO browser_messages(run_id,author,body) VALUES($1,$2,$3)", id, author, text)
	return err
}

// TellBrowser takes the owner's words straight from the job's own page.
func (s *Store) TellBrowser(ctx context.Context, id string, data []byte) error {
	var in struct {
		Text     string `json:"text"`
		Question string `json:"question,omitempty"`
	}
	if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil || !ValidID(id) || strings.TrimSpace(in.Text) == "" || len(in.Text) > 3000 || strings.ContainsRune(in.Text, 0) || in.Question != "" && !ValidID(in.Question) {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		_, err := tellBrowser(ctx, tx, id, strings.TrimSpace(in.Text), in.Question)
		return true, err
	})
}

// stopBrowser ends a job. What it had found goes into the conversation, because
// nothing else shows it there.
func stopBrowser(ctx context.Context, tx pgx.Tx, id string) error {
	var topic, asker string
	err := tx.QueryRow(ctx, "SELECT topic_id::text,asker FROM browser_runs WHERE id=$1 AND state IN ('queued','running','waiting') FOR UPDATE", id).Scan(&topic, &asker)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	found, err := foundBrowser(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE browser_runs SET state='stopped',waits_for='',question=NULL,form=NULL,claimed_at=NULL,step='Stopped',rev=rev+1,updated_at=now() WHERE id=$1`, id); err != nil || found == "" || asker != "" {
		return err
	}
	return tellResult(ctx, tx, id, topic, found+"\n\nThe job was stopped here.", false)
}

// foundBrowser is what still counts when a job breaks off: the last thing it told
// the owner, unless they answered it, or else what it saved. A form that they
// approved since the last result comes first, also if nobody saw it being sent.
// What was found before it may no longer be true. Only its step tells about a form
// from before approvals were recorded.
func foundBrowser(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var sent, found, step, waits string
	if err := tx.QueryRow(ctx, `WITH reported AS (SELECT coalesce(max(at),'-infinity') AS at FROM browser_messages WHERE run_id=$1 AND message_id IS NOT NULL),
 confirmed AS (SELECT decision->>'kind' AS kind,CASE WHEN decision->'unsure'='true' THEN 'unsure' ELSE 'sent' END AS state,at,n FROM browser_messages
  WHERE run_id=$1 AND decision->>'kind' IN ('approve','signIn') AND at>(SELECT at FROM reported)),
 sent AS ((SELECT state,at FROM confirmed WHERE kind='approve' ORDER BY n DESC LIMIT 1)
  UNION ALL (SELECT CASE state WHEN 'failed' THEN 'unsure' ELSE 'sent' END,at FROM browser_steps WHERE run_id=$1 AND kind='send' AND at>(SELECT at FROM reported) AND NOT EXISTS(SELECT FROM confirmed) ORDER BY n DESC LIMIT 1)),
 said AS (SELECT * FROM browser_messages WHERE run_id=$1 ORDER BY n DESC LIMIT 1)
 SELECT CASE waits_for WHEN 'sending' THEN 'unsure' ELSE coalesce((SELECT state FROM sent),'') END,step,waits_for,
  coalesce((SELECT body FROM said WHERE author='pip' AND message_id IS NULL AND r.waits_for NOT IN ('answer','sending') AND decision IS NULL AND at>coalesce((SELECT at FROM sent),'-infinity')),'')
 FROM browser_runs r WHERE id=$1`, id).Scan(&sent, &step, &waits, &found); err != nil {
		return "", err
	}
	// What was left to do in the window is no finding.
	found = strings.TrimSpace(strings.TrimSuffix(found, step))
	if found == "" && waits != "sending" {
		var err error
		if found, err = savedForOwner(ctx, tx, id); err != nil {
			return "", err
		}
	}
	switch sent {
	case "unsure":
		found = "It is unclear whether the form was sent. Check the page for a confirmation.\n\n" + found
	case "sent":
		found = "The form was sent. Check the page for a confirmation.\n\n" + found
	}
	return clipBytes(strings.TrimSpace(found), 7900), nil
}

func (c WorkChange) stopBrowser(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	var known bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM browser_runs WHERE id=$1 AND rev=$2)", c.Target, c.Rev).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrWorkChanged
	}
	return stopBrowser(ctx, tx, c.Target)
}

func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// RunBrowser works through the jobs, up to the given number at the same time.
func (s *Store) RunBrowser(ctx context.Context, b Browser, jobs int, run turn.Runner) {
	if b == nil {
		return
	}
	var seen, cleaned, busy time.Time
	var group sync.WaitGroup
	defer group.Wait()
	ended := make(chan bool, jobs)
	active := 0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	warn := func(err error) {
		if err != nil && ctx.Err() == nil {
			s.Metrics.Warn("browser", err)
		}
	}
	for ctx.Err() == nil {
		changed := s.Watch()
		if time.Since(seen) > 30*time.Second {
			// Nobody is offered a browser that is down or closed to Pip. Asking
			// for the state of a run doesn't start Chrome.
			if _, err := b.Do(ctx, "00000000-0000-4000-8000-000000000000", turn.BrowserAction{Action: "status"}); err == nil {
				_, err = s.db.Exec(ctx, "INSERT INTO browser_service(seen_at) VALUES(now()) ON CONFLICT(singleton) DO UPDATE SET seen_at=now()")
				warn(err)
			}
			seen = time.Now()
		}
		if time.Since(cleaned) > 15*time.Second {
			warn(s.settleBrowser(ctx, b))
			cleaned = time.Now()
		}
		warn(s.returnedWindows(ctx, b))
		for active < jobs && time.Now().After(busy) {
			r, err := s.claimBrowser(ctx, jobs)
			warn(err)
			if r == nil {
				break
			}
			active++
			group.Go(func() { ended <- s.browse(ctx, b, r, run) })
		}
		select {
		case <-ctx.Done():
		case started := <-ended:
			active--
			if !started {
				// The plan is busy. Asking again at once would not help.
				busy = time.Now().Add(15 * time.Second)
			}
		case <-changed:
		case <-tick.C:
		}
	}
}

// settleBrowser closes what is over. The browser forgets the cookies of a run
// with its pages.
func (s *Store) settleBrowser(ctx context.Context, b Browser) error {
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		// A worker that died leaves its lease. Its last action is not repeated,
		// because the next turn starts by looking at the page.
		lost, err := tx.Exec(ctx, `UPDATE browser_runs SET state='queued',claimed_at=NULL,rev=rev+1 WHERE state='running' AND renewed_at<now()-interval '90 seconds'`)
		if err != nil {
			return false, err
		}
		late, err := s.lateBrowser(ctx, tx)
		if err != nil {
			return false, err
		}
		// Nobody waits for these anymore.
		gone, err := tx.Exec(ctx, `UPDATE browser_runs r SET state='stopped',waits_for='',question=NULL,form=NULL,claimed_at=NULL,step='Stopped',rev=rev+1,updated_at=now()
 WHERE state IN ('queued','running','waiting') AND (asker='research' AND wanted_at<now()-interval '90 seconds'
  OR asker='worker' AND NOT EXISTS(SELECT FROM agent_jobs WHERE id=r.asker_id AND state NOT IN ('cancelled','failed','done') AND expires_at>now())
  OR asker='task' AND NOT EXISTS(SELECT FROM chat_tasks WHERE id=r.asker_id AND state IN ('waiting','queued','running')))`)
		if err != nil {
			return false, err
		}
		// The API stopped while it sent a form. Only the page knows what happened.
		rows, err := tx.Query(ctx, "SELECT id::text FROM browser_runs WHERE waits_for='sending' AND updated_at<now()-interval '3 minutes' FOR UPDATE")
		if err != nil {
			return false, err
		}
		cut, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return false, err
		}
		for _, id := range cut {
			if _, err := approvedForm(ctx, tx, id, true); err != nil {
				return false, err
			}
			if err := resumeBrowser(ctx, tx, id, "sending", formUnsure); err != nil {
				return false, err
			}
		}
		return lost.RowsAffected() > 0 || gone.RowsAffected() > 0 || len(cut) > 0 || late, nil
	})
	if err != nil {
		return err
	}
	rows, err := s.db.Query(ctx, `SELECT id::text FROM browser_runs WHERE NOT closed AND (state='stopped' OR waits_for='again' OR state IN ('done','failed') AND (updated_at<$1 OR id NOT IN (SELECT id FROM browser_runs WHERE NOT closed AND state IN ('done','failed') ORDER BY updated_at DESC LIMIT $2)))`, time.Now().Add(-browserKeep), browserKept)
	if err != nil {
		return err
	}
	over, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range over {
		if _, err := b.Do(ctx, id, turn.BrowserAction{Action: "end"}); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, "UPDATE browser_runs SET closed=true WHERE id=$1 AND (waits_for='again' OR state NOT IN ('queued','running','waiting'))", id); err != nil {
			return err
		}
	}
	if _, err = s.db.Exec(ctx, `DELETE FROM browser_runs r WHERE state IN ('done','failed','stopped') AND closed AND updated_at<$1
 AND NOT EXISTS(SELECT FROM browser_messages x JOIN messages m ON m.id=x.message_id WHERE x.run_id=r.id AND NOT `+wholeResult+`)`, time.Now().Add(-browserHistory)); err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "UPDATE browser_steps SET picture_key=NULL WHERE picture_key IS NOT NULL AND at<$1", time.Now().Add(-browserReplay))
	return err
}

const (
	windowBack   = "The owner used the window and gave it back. Read the page to see what is different now, then go on or report."
	formSent     = "The owner filled in and confirmed the form, and the button was pressed once. Read the page. If it confirms the result, report it with the confirmation number that the page shows, if there is one. If it shows a mistake, call request_form again and say which field the page rejects. If it asks for a code or another confirmation, call request_form for that. [hidden] stands for what the owner entered. Only you can't see it. Say that they entered it, never what it is, and don't ask for it."
	siteOpened   = "The owner allowed the address and it is open now, in a new tab without the earlier login or tabs. Read the page. You can use only this site from now on."
	formSignedIn = "The owner signed in with the form. Read the page and go on with the task. If the site asks for a code, call request_form for it. You see their account now, so report only what the task needs. [hidden] stands for what the owner entered. Never ask for it."
	formChanged  = "The page changed before the owner's form was sent, so nothing was sent. Read the page, check that everything still fits the task, and call request_form again. Say what is different."
	formUnsure   = "It is unclear whether the owner's form was sent. Read the page to find out. Never send it again without asking the owner first."
	formGone     = "The page with the form was closed before it was sent. Nothing was sent. Open it again, prepare it and call request_form."
)

// returnedWindows continues a run once the owner gave its window back, and
// notices when they went on by hand instead of using a form.
func (s *Store) returnedWindows(ctx context.Context, b Browser) error {
	rows, err := s.db.Query(ctx, "SELECT id::text,topic_id::text,waits_for FROM browser_runs WHERE state='waiting' AND waits_for IN ('window','form')")
	if err != nil {
		return err
	}
	type entry struct{ ID, Topic, For string }
	waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[entry])
	if err != nil {
		return err
	}
	for _, w := range waiting {
		state, err := b.Do(ctx, w.ID, turn.BrowserAction{Action: "status"})
		if err != nil {
			return err
		}
		if w.For == "window" && state.Open && state.Driver == "you" || w.For == "form" && state.Open && state.Driver == "pip" {
			continue
		}
		err = s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			switch {
			case w.For == "form" && state.Open:
				tag, err := tx.Exec(ctx, "UPDATE browser_runs SET waits_for='window',form=NULL,step='You’re using this window',rev=rev+1,updated_at=now() WHERE id=$1 AND waits_for='form'", w.ID)
				return tag.RowsAffected() > 0, err
			case w.For == "form":
				return true, resumeBrowser(ctx, tx, w.ID, w.For, formGone)
			case state.Open:
				return true, resumeBrowser(ctx, tx, w.ID, w.For, windowBack)
			}
			return true, s.breakBrowser(ctx, tx, w.ID, w.Topic, "done", "The window is closed, so I stopped there.")
		})
		if err != nil && !errors.Is(err, ErrWorkChanged) {
			return err
		}
	}
	return nil
}

func resumeBrowser(ctx context.Context, tx pgx.Tx, id, from, note string) error {
	// The owner's hands were on the page, so it can show more than before.
	tag, err := tx.Exec(ctx, "UPDATE browser_runs SET state='queued',waits_for='',question=NULL,form=NULL,step='Continues',private=private OR $2='window',closed=false,rev=rev+1,updated_at=now() WHERE id=$1 AND state='waiting' AND waits_for=$2", id, from)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	_, err = tx.Exec(ctx, "INSERT INTO browser_notes(run_id,body) VALUES($1,$2)", id, note)
	return err
}

// ClaimForm reserves the one submission that the owner confirmed. A second
// device, a repeated request or a changed job finds nothing to send.
func (s *Store) ClaimForm(ctx context.Context, run, form string) error {
	if !ValidID(run) || !ValidID(form) {
		return ErrWorkInvalid
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, "UPDATE browser_runs SET waits_for='sending',step='Sending',rev=rev+1,updated_at=now() WHERE id=$1 AND state='waiting' AND waits_for='form' AND form->>'id'=$2", run, form)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrWorkChanged
		}
		return err == nil, err
	})
}

// FinishForm records the outcome. It gets no value that the owner entered.
func (s *Store) FinishForm(ctx context.Context, run string, sent remote.Sent) error {
	if sent.Step != nil {
		if err := s.recordStep(ctx, run, nil, sent.URL, sent.Step, sent.Picture, sent.Private); err != nil {
			s.Metrics.Warn("browser", err)
		}
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if sent.State == "problem" {
			_, err := tx.Exec(ctx, "UPDATE browser_runs SET waits_for='form',step=$2,rev=rev+1,updated_at=now() WHERE id=$1 AND waits_for='sending'", run, formStep(nil))
			return true, err
		}
		if note := map[string]string{"changed": formChanged, "gone": formGone}[sent.State]; note != "" {
			return true, resumeBrowser(ctx, tx, run, "sending", note)
		}
		form, err := approvedForm(ctx, tx, run, sent.State != "sent")
		if err != nil {
			return false, err
		}
		note := formSent
		switch {
		case sent.State != "sent":
			note = formUnsure
		case form.SignIn:
			note = formSignedIn
		case form.Opens:
			note = siteOpened
		}
		return true, resumeBrowser(ctx, tx, run, "sending", note)
	})
}

// approvedForm records the form that is being sent as the owner's decision. The
// page can show their details from now on.
func approvedForm(ctx context.Context, tx pgx.Tx, id string, unsure bool) (form agenttools.BrowserForm, err error) {
	err = tx.QueryRow(ctx, "SELECT form FROM browser_runs WHERE id=$1 AND waits_for='sending' FOR UPDATE", id).Scan(&form)
	if errors.Is(err, pgx.ErrNoRows) {
		return form, ErrWorkChanged
	}
	if err != nil {
		return form, err
	}
	if err = decideForm(ctx, tx, id, &form, false, unsure); err != nil {
		return form, err
	}
	// Another site opens without anything from before.
	_, err = tx.Exec(ctx, "UPDATE browser_runs SET private=CASE WHEN $2 THEN false ELSE private OR $3 END,tint=CASE WHEN $2 THEN '' ELSE tint END WHERE id=$1", id, form.Opens && !unsure, form.SignIn || len(form.Fields) > 0)
	return form, err
}

func formStep(f *agenttools.BrowserForm) string {
	switch {
	case f == nil:
		return "Needs another look from you"
	case f.SignIn:
		return "Needs you to sign in to " + f.Site
	case len(f.Fields) > 0:
		return "Needs your details for " + f.Site
	}
	return "Needs your confirmation for " + f.Site
}

// askForm shows what was found. The job's card has the form.
func askForm(ctx context.Context, tx pgx.Tx, r *browserRun) error {
	if err := needOwner(ctx, tx, r, r.found); err != nil {
		return err
	}
	step := clipRunes(formStep(r.form), 160)
	_, err := tx.Exec(ctx, "UPDATE browser_runs SET state='waiting',waits_for='form',form=$2,claimed_at=NULL,step=$3,rev=rev+1,updated_at=now() WHERE id=$1", r.id, r.form, step)
	return err
}

// endBrowser puts the result into the conversation. The session keeps it as well.
func (s *Store) endBrowser(ctx context.Context, tx pgx.Tx, id, topic, state, text string) error {
	text = strings.TrimSpace(text)
	tag, err := tx.Exec(ctx, `UPDATE browser_runs SET state=$2,waits_for='',question=NULL,form=NULL,claimed_at=NULL,report=$3,rev=rev+1,updated_at=now(),
 step=CASE $2 WHEN 'done' THEN 'Done' ELSE 'Didn’t work' END WHERE id=$1 AND state IN ('running','waiting')`, id, state, text)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	if other, err := reportBrowser(ctx, tx, id, text); other || err != nil {
		return err
	}
	return tellResult(ctx, tx, id, topic, text, true)
}

// breakBrowser ends a job without a result. It says what was found until then.
func (s *Store) breakBrowser(ctx context.Context, tx pgx.Tx, id, topic, state, why string) error {
	found, err := foundBrowser(ctx, tx, id)
	if err != nil {
		return err
	}
	no, err := declinedLast(ctx, tx, id)
	if err != nil {
		return err
	}
	if no {
		why += "\n\nYou declined the last form, so it wasn’t sent."
	}
	return s.endBrowser(ctx, tx, id, topic, state, found+"\n\n"+why)
}

// tellResult makes the result one message. What doesn't fit goes into a document.
func tellResult(ctx context.Context, tx pgx.Tx, id, topic, text string, alert bool) error {
	text = nameSites(text)
	message, body := newID(), chatResult(text)
	if _, err := appendMessage(ctx, tx, topic, message, body, nil, nil); err != nil {
		return err
	}
	var origin, title string
	if err := tx.QueryRow(ctx, "SELECT coalesce(message_id::text,''),title FROM browser_runs WHERE id=$1", id).Scan(&origin, &title); err != nil {
		return err
	}
	if err := inherit(ctx, tx, message, origin); err != nil {
		return err
	}
	if body != text {
		key, err := putDocument(ctx, tx, title, text)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO chat_documents(topic_id,message_id,title,content_key,body_bytes,json_bytes,checked_at,source_kind) VALUES($1,$2,$3,$5,octet_length($4::text),octet_length(to_jsonb($4::text)::text),now(),'browser')", topic, message, title, text, key); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "INSERT INTO browser_messages(run_id,author,body,message_id) VALUES($1,'pip',$2,$3)", id, clipBytes(text, 8192), message); err != nil {
		return err
	}
	if !alert {
		return nil
	}
	return queueAlert(ctx, tx, message, "update")
}

var (
	webLink  = regexp.MustCompile(`\[([^\[\]\n]*)\]\(<?(https?://(?:[^\s()<>]|\([^\s()]*\))+)>?(?:\s+"[^"\n]*")?\)`)
	hostName = regexp.MustCompile(`[\pL\pN-]+(?:\.[\pL\pN-]+)+`)
)

// nameSites adds the site to a link whose words name another one. The words come
// from a page or a model, and the address hides behind them.
func nameSites(text string) string {
	return webLink.ReplaceAllStringFunc(text, func(link string) string {
		m := webLink.FindStringSubmatch(link)
		to := siteOf(m[2])
		home, _ := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(to))
		for _, host := range hostName.FindAllString(m[1], -1) {
			host = strings.ToLower(host)
			// "Node.js" ends like a site, but no site ends like that.
			if _, known := publicsuffix.PublicSuffix(host); !known {
				continue
			}
			if named, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil && named != home {
				return link + " (" + to + ")"
			}
		}
		return link
	})
}

const longResult = "This is the first part. The document has the complete result."

// chatResult is the part of a result that a chat message can hold: all of it, or
// its beginning with the first table.
func chatResult(text string) string {
	const limit = 3500
	if len(text) <= limit {
		return text
	}
	blocks := strings.Split(text, "\n\n")
	table := slices.IndexFunc(blocks, func(b string) bool { return strings.HasPrefix(b, "|") })
	left, parts := limit, []string{}
	for i, block := range blocks {
		// Leave room for a table that comes later.
		room := left
		if i < table {
			room = min(left, left-limit/2)
		}
		part := clipLines(block, room)
		if part != "" {
			parts, left = append(parts, part), left-len(part)
		}
		if part != block {
			if i < table {
				parts = append(parts, clipLines(blocks[table], left))
			}
			break
		}
	}
	return strings.Join(append(parts, longResult), "\n\n")
}

// clipLines keeps whole lines, so a table stays a table.
func clipLines(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	var b strings.Builder
	for line := range strings.Lines(text) {
		if b.Len()+len(line) > limit {
			break
		}
		b.WriteString(line)
	}
	if b.Len() == 0 && limit > 200 && !strings.HasPrefix(text, "|") {
		return clipBytes(text, limit-3) + "…"
	}
	return strings.TrimRight(b.String(), "\n")
}

// needOwner tells the owner in the job's own thread, and alerts their devices.
func needOwner(ctx context.Context, tx pgx.Tx, r *browserRun, text string) error {
	if err := sayBrowser(ctx, tx, r.id, "pip", text); err != nil {
		return err
	}
	return queueAlert(ctx, tx, r.message, "update")
}

func (s *Store) claimBrowser(ctx context.Context, jobs int) (*browserRun, error) {
	var r *browserRun
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var v browserRun
		err := tx.QueryRow(ctx, `UPDATE browser_runs SET state='running',claimed_at=clock_timestamp(),renewed_at=clock_timestamp(),updated_at=now(),doing=''
 WHERE id=(SELECT r.id FROM browser_runs r JOIN topics t ON t.id=r.topic_id WHERE r.state='queued' AND t.state='active'
  AND (SELECT count(*)<$1 FROM browser_runs WHERE state='running') AND NOT (SELECT paused FROM chat_automation)
  AND (r.asker='' OR (SELECT count(*)<$2 FROM browser_runs WHERE state='running' AND asker<>'')) ORDER BY r.asker<>'',r.created_at,r.id LIMIT 1)
 RETURNING id::text,topic_id::text,coalesce(message_id::text,''),title,goal,link,rev,claimed_at,asker,coalesce(asker_id::text,'')`, jobs, max(1, jobs-1)).
			Scan(&v.id, &v.topic, &v.message, &v.title, &v.goal, &v.link, &v.rev, &v.lease, &v.asker, &v.askerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		// Every note is part of the task. A restart must not lose an older one.
		rows, err := tx.Query(ctx, "SELECT n,body FROM browser_notes WHERE run_id=$1 ORDER BY n", v.id)
		if err != nil {
			return false, err
		}
		if v.notes, err = pgx.CollectRows(rows, pgx.RowToStructByPos[browserNote]); err != nil {
			return false, err
		}
		if err = tx.QueryRow(ctx, `SELECT coalesce(array_agg(line ORDER BY n),'{}') FROM (SELECT n,kind||' '||label||CASE state WHEN 'failed' THEN ' (failed)' ELSE '' END AS line
 FROM browser_steps WHERE run_id=$1 ORDER BY n DESC LIMIT 20) x`, v.id).Scan(&v.steps); err != nil {
			return false, err
		}
		if err = tx.QueryRow(ctx, `SELECT count(*),coalesce((SELECT body FROM browser_messages WHERE run_id=$1 AND author='pip' ORDER BY n DESC LIMIT 1),'')
 FROM browser_steps WHERE run_id=$1 AND kind='share'`, v.id).Scan(&v.facts, &v.said); err != nil {
			return false, err
		}
		if v.findings, err = browserFindings(ctx, tx, v.id); err != nil {
			return false, err
		}
		r = &v
		return true, nil
	})
	return r, err
}

func (r *browserRun) prompt() string {
	var b strings.Builder
	b.WriteString("Task: " + r.goal)
	for _, n := range r.notes {
		b.WriteString("\n\nAdded later:\n" + n.Body)
	}
	if r.said != "" {
		b.WriteString("\n\nWhat you told the owner last, from pages you read:\n" + clipBytes(r.said, 6000))
	}
	if len(r.findings) > 0 {
		b.WriteString("\n\nWhat you saved so far, from pages you read:\n" + findingLines(r.findings, 8000))
	}
	if len(r.steps) > 0 {
		b.WriteString("\n\nYou already worked on this. Your last steps, newest last:\n- " + strings.Join(r.steps, "\n- ") +
			"\nThe page may still be open. Start with read_page. If it is gone, open " + r.link + " again.")
	}
	return b.String()
}

const browserLive = "SELECT EXISTS(SELECT FROM browser_runs WHERE id=$1 AND state='running' AND claimed_at=$2)"

// browse runs one turn of the agent and applies how it ended. It returns false
// if nothing could start.
func (s *Store) browse(ctx context.Context, b Browser, r *browserRun, run turn.Runner) bool {
	live, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := make(chan turn.Update, 16)
	stopped := make(chan struct{})
	var last int64
	if n := len(r.notes); n > 0 {
		last = r.notes[n-1].N
	}
	go func() {
		defer close(stopped)
		s.followBrowser(live, r, last, updates, cancel)
	}()
	j := &Job{id: r.id, topic: r.topic, lease: r.lease, asOf: r.lease, browse: r, interactive: false}
	req := turn.Request{Browse: true, Long: true, Alone: r.alone(), History: []line{{Author: "owner", Body: r.prompt()}},
		Act: func(a turn.BrowserAction) (turn.BrowserView, error) { return s.browserAct(live, b, r, a), nil }}
	a, runErr := s.track(j, run)(live, req, updates, nil)
	cancel()
	<-stopped
	save, stop := saveContext(ctx, 15*time.Second)
	defer stop()
	result, ok := turn.ParseBrowserResult(a.Final)
	handed := false
	if runErr == nil && result.Outcome == "hand_over" && !r.alone() {
		// Before the owner reads about it, and outside the transaction, because
		// a slow browser must not hold up the conversations.
		state, err := b.Do(save, r.id, turn.BrowserAction{Action: "hand"})
		handed = err == nil && state.Open
	}
	outcome := "failed"
	err := s.connectorChange(save, func(tx pgx.Tx) (bool, error) {
		var mine bool
		if err := tx.QueryRow(save, browserLive, r.id, r.lease).Scan(&mine); err != nil {
			return false, err
		}
		if !mine {
			outcome = "discarded"
			return false, j.settle(save, tx, "discarded")
		}
		if err := j.settle(save, tx, "committed"); err != nil {
			return false, err
		}
		seen := last
		if len(a.Accepted) > 0 {
			seen = max(seen, a.Accepted[len(a.Accepted)-1])
		}
		if _, err := tx.Exec(save, "UPDATE browser_notes SET seen=true WHERE run_id=$1 AND n<=$2", r.id, seen); err != nil {
			return false, err
		}
		if r.taken {
			outcome = "ok"
			_, err := tx.Exec(save, "UPDATE browser_runs SET state='waiting',waits_for='window',claimed_at=NULL,step='You’re using this window',rev=rev+1,updated_at=now() WHERE id=$1", r.id)
			return true, err
		}
		if r.form != nil && ctx.Err() == nil {
			// What the owner added meanwhile may change the form, so it goes first.
			var more bool
			if err := tx.QueryRow(save, "SELECT EXISTS(SELECT FROM browser_notes WHERE run_id=$1 AND NOT seen)", r.id).Scan(&more); err != nil {
				return false, err
			}
			if !more {
				outcome = "ok"
				return true, askForm(save, tx, r)
			}
			runErr = turn.ErrBusy
		}
		again := ctx.Err() != nil || errors.Is(runErr, turn.ErrBusy) || errors.Is(runErr, turn.ErrAgentGone) && s.restartBrowser(r.id)
		if !again && runErr == nil && !handed {
			// Something the owner added at the last moment still counts.
			if err := tx.QueryRow(save, "SELECT EXISTS(SELECT FROM browser_notes WHERE run_id=$1 AND NOT seen)", r.id).Scan(&again); err != nil {
				return false, err
			}
		}
		if again {
			outcome = "retry"
			_, err := tx.Exec(save, "UPDATE browser_runs SET state='queued',claimed_at=NULL WHERE id=$1", r.id)
			return true, err
		}
		if runErr != nil || !ok {
			return true, s.breakBrowser(save, tx, r.id, r.topic, "failed", "The browser stopped working on this. Ask me to try again.")
		}
		if result.Text == turn.BrowserLimit {
			return true, s.breakBrowser(save, tx, r.id, r.topic, "failed", result.Text)
		}
		outcome = "ok"
		if r.alone() && (result.Outcome == "ask" || result.Outcome == "hand_over") {
			return true, s.endBrowser(save, tx, r.id, r.topic, "failed", strings.TrimSpace(result.Text+"\n\n"+result.Next))
		}
		switch result.Outcome {
		case "ask":
			return true, askBrowser(save, tx, r, result)
		case "hand_over":
			if !handed {
				return true, s.endBrowser(save, tx, r.id, r.topic, "failed", strings.TrimSpace(result.Text+"\n\n"+result.Next))
			}
			return true, handOver(save, tx, r, result)
		}
		if result.Outcome == "failed" {
			// What the owner declined didn't fail, whatever the model calls it.
			no, err := declinedLast(save, tx, r.id)
			if err != nil {
				return false, err
			}
			if no {
				result.Outcome = "done"
			}
		}
		return true, s.endBrowser(save, tx, r.id, r.topic, result.Outcome, result.Text)
	})
	if runErr != nil && !r.taken && outcome != "discarded" && ctx.Err() == nil {
		s.Metrics.LogWarning("browser", runErr)
	}
	s.recordSettlement(outcome, err)
	if r.several && err == nil {
		s.tidyBrowser(save, b, r.id)
	}
	return !errors.Is(runErr, turn.ErrBusy)
}

// restartBrowser allows a job another turn after its agent disappeared, such as
// during an update. The next turn starts by looking at the page. A job that
// brings the agent down doesn't get many of them.
func (s *Store) restartBrowser(id string) bool {
	n, _ := s.restarted.LoadOrStore(id, new(atomic.Int32))
	return n.(*atomic.Int32).Add(1) <= 2
}

// tidyBrowser closes the other tabs of a job that is over. All jobs share the
// tabs there are, and one page is enough for a follow-up.
func (s *Store) tidyBrowser(ctx context.Context, b Browser, id string) {
	var over bool
	if err := s.db.QueryRow(ctx, "SELECT state IN ('done','failed') FROM browser_runs WHERE id=$1", id).Scan(&over); err != nil || !over {
		return
	}
	if _, err := b.Do(ctx, id, turn.BrowserAction{Action: "tidy"}); err != nil {
		s.Metrics.Warn("browser", err)
	}
}

// followBrowser keeps the lease, notices a stop and passes on what the owner adds.
func (s *Store) followBrowser(ctx context.Context, r *browserRun, last int64, updates chan<- turn.Update, cancel func()) {
	renewed := time.Now()
	for {
		changed := s.Watch()
		var live bool
		if err := s.db.QueryRow(ctx, browserLive, r.id, r.lease).Scan(&live); err == nil && !live {
			cancel()
			return
		}
		if time.Since(renewed) > 20*time.Second {
			if _, err := s.db.Exec(ctx, "UPDATE browser_runs SET renewed_at=now() WHERE id=$1 AND claimed_at=$2", r.id, r.lease); err == nil {
				renewed = time.Now()
			}
		}
		if rows, err := s.db.Query(ctx, "SELECT n,body FROM browser_notes WHERE run_id=$1 AND n>$2 ORDER BY n", r.id, last); err == nil {
			notes, _ := pgx.CollectRows(rows, pgx.RowToStructByPos[browserNote])
			for _, n := range notes {
				select {
				case updates <- turn.Update{Seq: n.N, Body: n.Body}:
					last = n.N
				default:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(2 * time.Second):
		}
	}
}

// browserAct performs one action and records what happened.
func (s *Store) browserAct(ctx context.Context, b Browser, r *browserRun, a turn.BrowserAction) turn.BrowserView {
	if ctx.Err() != nil {
		return turn.BrowserView{Stop: true}
	}
	if r.alone() && (a.Action == turn.AskFact || a.Action == "form" || a.Action == "visit") {
		return turn.BrowserView{Problem: "This action is not available."}
	}
	if a.Action == turn.AskFact {
		return s.browserFact(ctx, b, r, a.Text)
	}
	if a.Action == turn.Save {
		return s.saveFindings(ctx, r, a.Tab, a.Findings)
	}
	if !slices.Contains([]string{"open", "read", "look", "click", "type", "choose", "scroll", "back", "form", "visit", "tabs", "switch", "close"}, a.Action) {
		return turn.BrowserView{Problem: "This action is not available."}
	}
	if doing := clipRunes(agenttools.OneLine(a.Doing), 60); doing != "" && doing != r.doing {
		// Before the action, because the owner reads what happens now.
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
			_, err := tx.Exec(ctx, "UPDATE browser_runs SET doing=$3 WHERE id=$1 AND claimed_at=$2", r.id, r.lease, doing)
			return true, err
		}); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("browser", err)
		}
		r.doing = doing
	}
	// These words are for the owner. The browser service doesn't need them.
	a.Doing, a.Findings = "", nil
	found := a.Text
	asks := a.Action == "form" || a.Action == "visit"
	if asks {
		a.Text = ""
	}
	out, err := b.Do(ctx, r.id, a)
	if ctx.Err() != nil {
		return turn.BrowserView{Stop: true}
	}
	if err != nil {
		return turn.BrowserView{Problem: "The browser did not answer. Read the page before you repeat anything."}
	}
	if err := s.recordBrowser(ctx, r, out); err != nil {
		s.Metrics.Warn("browser", err)
	}
	if out.Taken {
		r.taken = true
		return turn.BrowserView{Stop: true}
	}
	if asks && out.Form != nil {
		r.form, r.found = out.Form, found
		return turn.BrowserView{Stop: true}
	}
	return turn.BrowserView{URL: out.URL, Title: out.Title, Page: out.Page, Clipped: out.Clipped, Note: out.Note, JPEG: out.Image, Problem: out.Refused, Tabs: out.Tabs, Pages: out.Pages}
}

func siteOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.Hostname(), "www.")
}

func (s *Store) recordBrowser(ctx context.Context, r *browserRun, out remote.Reply) error {
	// A refused action says nothing about the tabs.
	if out.Refused == "" {
		r.several, r.tabs = r.several || len(out.Tabs) > 0, map[string]string{}
		for _, t := range out.Tabs {
			r.tabs[t.Tab] = t.URL
		}
	}
	// The tab where the job goes on comes last, because the card shows the newest one.
	for _, here := range []bool{false, true} {
		for _, v := range out.Steps {
			if (v.URL == out.URL) == here {
				if err := s.recordStep(ctx, r.id, &r.lease, v.URL, v.Step, v.Picture, out.Private); err != nil {
					return err
				}
			}
		}
	}
	if out.URL != "" {
		r.link = out.URL
	}
	picture := out.Picture
	if len(picture) == 0 {
		picture = out.Image
	}
	return s.recordStep(ctx, r.id, &r.lease, r.link, out.Step, picture, out.Private)
}

// recordStep keeps what the service reports about a running turn, or without a
// lease about a form that is being sent.
func (s *Store) recordStep(ctx context.Context, run string, lease *time.Time, link string, st *remote.Step, picture []byte, private bool) error {
	if st == nil || st.State == "doing" {
		return nil
	}
	label := clipRunes(st.Label, 120)
	step := clipRunes(agenttools.BrowserStep(st.Kind, label), 160)
	if st.State == "failed" {
		step = clipRunes(step+" · didn’t work", 160)
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var key *string
		var tint string
		if len(picture) > 0 && validPreview(picture) {
			tint = pageTint(picture)
			stored, err := content.Preview.Put(ctx, tx, picture)
			if err != nil {
				return false, err
			}
			key = &stored
		}
		var box jsontext.Value
		if st.Box != nil {
			box, _ = json.Marshal(st.Box)
		}
		tag, err := tx.Exec(ctx, "UPDATE browser_runs SET step=$2,link=coalesce(nullif($3,''),link),tint=CASE WHEN $5 THEN $6 ELSE tint END,private=private OR $7,updated_at=now() WHERE id=$1 AND (claimed_at=$4 OR $4::timestamptz IS NULL AND waits_for='sending')", run, step, agenttools.BrowserLink(link), lease, key != nil, tint, private)
		if err != nil || tag.RowsAffected() == 0 {
			return false, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO browser_steps(run_id,n,kind,state,label,site,box,picture_key,private,tab)
 VALUES($1,(SELECT coalesce(max(n),0)+1 FROM browser_steps WHERE run_id=$1),$2,$3,$4,$5,$6,$7,$8,$9)`, run, st.Kind, st.State, label, siteOf(link), box, key, private, clipRunes(st.Tab, 8))
		return true, err
	})
}

func clipRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}

const browserFacts = 6

// A postcode, a year of birth, a full name or a street with its number. The
// owner answers when this is wrong, so it may be strict.
var personalDetail = regexp.MustCompile(`[0-9]{4}|\p{Lu}[\p{L}.’'-]*,? +(?:\p{Lu}|[0-9]+[A-Za-z]?(?:[ ,]|$))`)

// plainDetail reports whether a website may get this without asking the owner.
func plainDetail(fact string) bool {
	return fact != "" && len(fact) <= 120 && agenttools.PublicBrief(fact) && !personalDetail.MatchString(fact)
}

// browserFact asks a separate reader for one detail. The reader sees the
// conversation but no page, and the browsing agent sees the detail but no
// conversation. Whatever looks private goes to the owner instead.
func (s *Store) browserFact(ctx context.Context, b Browser, r *browserRun, question string) turn.BrowserView {
	unknown := turn.BrowserView{Page: "Not known. Use ask_owner if you cannot go on without it."}
	question = agenttools.OneLine(question)
	if !agenttools.Text(question, 200) || r.facts >= browserFacts {
		return unknown
	}
	site := siteOf(r.link)
	body, err := json.Marshal(map[string]string{"task": r.goal, "site": site, "question": question})
	if err != nil {
		return unknown
	}
	id := newID()
	if _, err = s.db.Exec(ctx, "INSERT INTO side_questions(id,panel,topic_id,question,fact) VALUES($1,$2,$3,$4,true)", id, r.id, r.topic, string(body)); err != nil {
		return unknown
	}
	s.changes.notify()
	defer func() {
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		_, _ = s.db.Exec(clean, "DELETE FROM side_questions WHERE id=$1", id)
	}()
	var fact string
	for limit := time.Now().Add(75 * time.Second); ; {
		var state, answer string
		if err := s.db.QueryRow(ctx, "SELECT state,answer FROM side_questions WHERE id=$1", id).Scan(&state, &answer); err != nil || state == "failed" || time.Now().After(limit) {
			return unknown
		}
		if state == "done" {
			var reply struct {
				Fact string `json:"fact"`
			}
			if json.Unmarshal([]byte(strings.TrimSpace(answer)), &reply, json.RejectUnknownMembers(true)) != nil {
				return unknown
			}
			fact = strings.TrimSpace(reply.Fact)
			break
		}
		select {
		case <-ctx.Done():
			return turn.BrowserView{Stop: true}
		case <-time.After(400 * time.Millisecond):
		}
	}
	if !plainDetail(fact) {
		return unknown
	}
	r.facts++
	if out, err := b.Do(ctx, r.id, turn.BrowserAction{Action: "share", Text: fact + " with " + site}); err == nil {
		if err := s.recordBrowser(ctx, r, out); err != nil {
			s.Metrics.Warn("browser", err)
		}
	}
	return turn.BrowserView{Page: "The owner's assistant answers: " + fact}
}

func askBrowser(ctx context.Context, tx pgx.Tx, r *browserRun, result turn.BrowserResult) error {
	text := strings.TrimSpace(result.Text)
	if err := sayDecision(ctx, tx, r.id, "pip", text, browserDecision{Kind: "question"}); err != nil {
		return err
	}
	if err := queueAlert(ctx, tx, r.message, "update"); err != nil {
		return err
	}
	step := clipRunes(strings.Join(strings.Fields(text), " "), 160)
	_, err := tx.Exec(ctx, "UPDATE browser_runs SET state='waiting',waits_for='answer',question=$2,claimed_at=NULL,step=$3,rev=rev+1,updated_at=now() WHERE id=$1",
		r.id, agenttools.BrowserQuestion{ID: newID(), Text: text, Choices: result.Choices}, step)
	return err
}

// handOver tells the owner what is left to do in the window they control now.
func handOver(ctx context.Context, tx pgx.Tx, r *browserRun, result turn.BrowserResult) error {
	reason := clipRunes(strings.Join(strings.Fields(result.Next), " "), 240)
	if err := needOwner(ctx, tx, r, result.Text+"\n\n"+reason); err != nil {
		return err
	}
	step := clipRunes(reason, 160)
	_, err := tx.Exec(ctx, "UPDATE browser_runs SET state='waiting',waits_for='window',claimed_at=NULL,step=$2,rev=rev+1,updated_at=now() WHERE id=$1", r.id, step)
	return err
}

const browserCard = `jsonb_strip_nulls(jsonb_build_object('id',b.id,'title',b.title,'for',nullif(b.asker,''),'state',CASE b.state WHEN 'queued' THEN 'working' WHEN 'running' THEN 'working' ELSE CASE b.waits_for WHEN 'sending' THEN 'working' ELSE b.state END END,
  'step',b.step,'link',nullif(b.link,''),'form',CASE b.waits_for WHEN 'form' THEN b.form END,'question',b.question,'yours',CASE WHEN b.state='waiting' AND b.waits_for='window' AND b.step='You’re using this window' THEN true END,
  'doing',CASE b.state WHEN 'running' THEN nullif(b.doing,'') END,'tint',CASE WHEN NOT b.private THEN nullif(b.tint,'') END,'private',CASE WHEN b.private OR (b.form->>'signIn')::boolean THEN true END,
  'expired',CASE b.waits_for WHEN 'again' THEN date_trunc('second',b.updated_at) END,
  'decided',CASE WHEN b.state IN ('queued','running','waiting') THEN (SELECT decision->>'line' FROM browser_messages x WHERE run_id=b.id AND decision ? 'line'
   AND at>coalesce((SELECT max(at) FROM browser_messages WHERE run_id=b.id AND message_id IS NOT NULL),'-infinity') ORDER BY n DESC LIMIT 1) END,
  'said',CASE b.state WHEN 'waiting' THEN (SELECT body FROM browser_messages WHERE run_id=b.id AND author='pip' ORDER BY n DESC LIMIT 1) END,'updated',date_trunc('second',b.updated_at),
  'shot',CASE WHEN NOT b.private THEN (SELECT max(n) FROM browser_steps WHERE run_id=b.id AND picture_key IS NOT NULL AND n>coalesce((SELECT max(n) FROM browser_steps WHERE run_id=b.id AND private),0)) END))`

// jobCards are the jobs that stand under a message. A follow-up moves its job down.
const jobCards = `(SELECT jsonb_agg(` + browserCard + ` ORDER BY b.created_at,b.id) FROM browser_runs b WHERE b.message_id=m.id)`

// A result begins like the report that the session keeps. An earlier message had
// a summary of its own instead.
const wholeResult = "starts_with(x.body,split_part(m.body,E'\n',1))"

const resultCard = browserCard + `||jsonb_build_object('seconds',extract(epoch FROM x.at-coalesce((SELECT max(at) FROM browser_messages p WHERE p.run_id=b.id AND p.message_id IS NOT NULL AND p.n<x.n),b.created_at))::int)`

// browsedCard is the job that a message only has a summary of.
const browsedCard = `(SELECT ` + resultCard + ` FROM browser_messages x JOIN browser_runs b ON b.id=x.run_id WHERE x.message_id=m.id AND NOT ` + wholeResult + `)`

// sessionCard is the job that a message has the complete result of.
const sessionCard = `(SELECT ` + resultCard + `||jsonb_build_object('sites',ARRAY(SELECT site FROM browser_steps WHERE run_id=b.id AND site<>'' AND at<=x.at GROUP BY site ORDER BY min(n) LIMIT 12))
  FROM browser_messages x JOIN browser_runs b ON b.id=x.run_id WHERE x.message_id=m.id AND ` + wholeResult + `)`

// browserCards lets a client update the cards it already shows.
const browserCards = `(SELECT jsonb_agg(` + browserCard + ` ORDER BY b.updated_at DESC,b.id) FROM (SELECT * FROM browser_runs WHERE updated_at>now()-interval '1 day' ORDER BY updated_at DESC,id LIMIT 20) b)`

// BrowserReplay is what a run did, step by step.
type BrowserReplay struct {
	ID    string              `json:"id"`
	Title string              `json:"title"`
	State string              `json:"state"`
	Steps []BrowserReplayStep `json:"steps"`
	// Messages are the job's own thread.
	Messages []BrowserMessage `json:"messages"`
}
type BrowserMessage struct {
	Author string    `json:"author"`
	Body   string    `json:"body"`
	At     time.Time `json:"at"`
	// Decision is set if these words settled a question or a form.
	Decision jsontext.Value `json:"decision,omitzero"`
}
type BrowserReplayStep struct {
	N       int            `json:"n"`
	Kind    string         `json:"kind"`
	State   string         `json:"state"`
	Label   string         `json:"label"`
	Site    string         `json:"site"`
	Box     jsontext.Value `json:"box,omitzero"`
	Picture bool           `json:"picture"`
	At      time.Time      `json:"at"`
	// Tab is the tab of the job, such as t2.
	Tab string `json:"tab,omitempty"`
}

const visibleRun = "EXISTS(SELECT FROM topics t JOIN messages m ON m.id=r.message_id WHERE t.id=r.topic_id AND (t.is_chat OR t.in_workspace) AND m.erased_at IS NULL)"

func (s *Store) BrowserReplay(ctx context.Context, id string) (BrowserReplay, error) {
	out := BrowserReplay{ID: id, Steps: []BrowserReplayStep{}, Messages: []BrowserMessage{}}
	if !ValidID(id) {
		return out, ErrWorkInvalid
	}
	err := s.db.QueryRow(ctx, "SELECT title,state FROM browser_runs r WHERE id=$1 AND "+visibleRun, id).Scan(&out.Title, &out.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrWorkChanged
	}
	if err != nil {
		return out, err
	}
	rows, err := s.db.Query(ctx, "SELECT n,kind,state,label,site,box,picture_key IS NOT NULL,date_trunc('milliseconds',at),tab FROM browser_steps WHERE run_id=$1 ORDER BY n LIMIT 500", id)
	if err != nil {
		return out, err
	}
	steps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[BrowserReplayStep])
	if err != nil {
		return out, err
	}
	if steps != nil {
		out.Steps = steps
	}
	rows, err = s.db.Query(ctx, "SELECT author,body,date_trunc('milliseconds',at),CASE author WHEN 'you' THEN decision END FROM browser_messages WHERE run_id=$1 ORDER BY n LIMIT 200", id)
	if err != nil {
		return out, err
	}
	messages, err := pgx.CollectRows(rows, pgx.RowToStructByPos[BrowserMessage])
	if err == nil && messages != nil {
		out.Messages = messages
	}
	return out, err
}

func (s *Store) BrowserPicture(ctx context.Context, id string, n int) ([]byte, error) {
	if !ValidID(id) || n < 1 {
		return nil, ErrWorkInvalid
	}
	var key string
	err := s.db.QueryRow(ctx, "SELECT p.picture_key FROM browser_steps p JOIN browser_runs r ON r.id=p.run_id WHERE r.id=$1 AND p.n=$2 AND p.picture_key IS NOT NULL AND "+visibleRun, id, n).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWorkChanged
	}
	if err != nil {
		return nil, err
	}
	return content.Preview.Read(key)
}
