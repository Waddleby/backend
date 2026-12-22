package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// This harness is linked only into the disposable test image. The only
// delivery endpoint is the simulated exchange below. No push device exists.
type weekTrial struct {
	t       *testing.T
	ctx     context.Context
	db      *Store
	peer    *websocket.Conn
	api     *httptest.Server
	chat    string
	instant atomic.Int64
	worker  *bus.Bus
	scripts chan scriptTurn
	report  weekReport
}

type scriptTurn struct {
	reply string
	calls []inference.Call
}
type weekReport struct {
	Rounds         int        `json:"modelRounds"`
	EstimatedUSD   *float64   `json:"estimatedUSD"`
	Priced         int        `json:"pricedAttempts"`
	Acknowledgment string     `json:"acknowledgmentOutcome,omitempty"`
	Extra          []string   `json:"extraNotices,omitempty"`
	Scenario       string     `json:"scenario"`
	Mode           string     `json:"mode"`
	Days           int        `json:"days"`
	Outcomes       []string   `json:"outcomes"`
	Missed         []string   `json:"missed"`
	Interruptions  int        `json:"unnecessaryInterruptions"`
	Forgotten      int        `json:"forgottenCommitments"`
	Deliveries     int        `json:"simulatedWrites"`
	Attempts       int        `json:"attempts"`
	Reported       int        `json:"reported"`
	Tokens         *int64     `json:"tokens"`
	Duration       int64      `json:"durationMs"`
	Runs           []weekTurn `json:"turns"`
}
type weekTurn struct {
	Usage   turn.Metrics `json:"usage,omitzero"`
	Day     int          `json:"day"`
	Step    string       `json:"step"`
	Millis  int64        `json:"latencyMs"`
	Tokens  *int64       `json:"tokens"`
	Reads   int          `json:"contextReads,omitzero"`
	Actions int          `json:"proposals,omitzero"`
	Retries int          `json:"providerRetries,omitzero"`
}

func CheckAgentWeek(t *testing.T, handler func(*Store, string) http.Handler) {
	mode := os.Getenv("WADDLEBY_TEST_WEEK")
	if mode != "scripted" && mode != "live" {
		t.Skip("use deploy/eval-week.sh")
	}
	_, pool := disposableChat(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM messages WHERE author='owner')
      AND NOT EXISTS(SELECT FROM connector_accounts) AND NOT EXISTS(SELECT FROM push_devices)
      AND NOT EXISTS(SELECT FROM inference_attempts)`).Scan(&clean); err != nil || !clean {
		t.Fatal("requires an unused fixture database")
	}
	w := &weekTrial{t: t, ctx: ctx, report: weekReport{Scenario: "project-week-v1", Mode: mode}}
	w.at(1, 9)
	policy, err := NewSchedulePolicy("UTC", "22:00-07:30", true, true)
	if err != nil {
		t.Fatal(err)
	}
	policy.clock = func() time.Time { return time.Unix(w.instant.Load(), 0).UTC() }
	w.db = NewStore(pool, policy, nil)
	if err = w.db.ConfigureTriage(TriageConfig{Mode: "local", Window: time.Minute, Investigations: "sources"}); err != nil {
		t.Fatal(err)
	}
	connect := func(role string) *bus.Bus {
		password, err := os.ReadFile("/run/secrets/bus_" + role)
		if err != nil {
			t.Fatal(err)
		}
		b, err := bus.Connect("nats://nats:4222", role, string(password))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		return b
	}
	w.worker = connect("worker")
	if err := w.worker.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if mode == "scripted" {
		w.scripts = make(chan scriptTurn, 1)
		agent := connect("agent")
		ready, done := make(chan struct{}), make(chan error, 1)
		run, stop := context.WithCancel(ctx)
		go func() { done <- agent.Serve(run, 1, w.scripted, func() { close(ready) }) }()
		select {
		case err := <-done:
			stop()
			t.Fatal("fixture peer startup", err)
		case <-ready:
		case <-ctx.Done():
			stop()
			t.Fatal(ctx.Err())
		}
		defer func() {
			stop()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Error("fixture peer shutdown", err)
			}
		}()
	}
	w.api = httptest.NewServer(handler(w.db, strings.Repeat("a", 64)))
	defer w.api.Close()
	w.reconnect()
	defer func() { _ = w.peer.CloseNow() }()
	w.chat = w.history().ChatID
	start := time.Now()
	defer func() {
		if w.report.Priced != w.report.Attempts {
			w.report.EstimatedUSD = nil
		}
		w.report.Duration = time.Since(start).Milliseconds()
		if t.Failed() && len(w.report.Missed) == 0 {
			w.report.Missed = append(w.report.Missed, "incomplete run")
		}
		data, err := json.Marshal(w.report)
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Printf("WADDLEBY_WEEK %s\n", data)
	}()
	w.journey()
}

func (w *weekTrial) at(day, hour int) time.Time {
	if day < w.report.Days || day > 7 {
		w.t.Fatal("invalid day")
	}
	w.report.Days = day
	stamp := time.Date(2032, time.February, 1+day, hour, 0, 0, 0, time.UTC)
	if stamp.Unix() < w.instant.Load() {
		w.t.Fatal("clock moved backwards")
	}
	w.instant.Store(stamp.Unix())
	return stamp
}

func (w *weekTrial) scripted(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error) (turn.Answer, error) {
	select {
	case step := <-w.scripts:
		var trace inference.Trace
		a, err := inference.Replay(ctx, r, nil, &trace, step.calls)
		if err != nil || len(trace.Rejected) > 0 {
			return turn.Answer{}, errors.New("fixture tool rejected")
		}
		a.Final = step.reply
		return a, nil
	case <-ctx.Done():
		return turn.Answer{}, ctx.Err()
	}
}

func (w *weekTrial) reconnect() {
	if w.peer != nil {
		_ = w.peer.CloseNow()
		w.db.db.Reset()
	}
	w.peer = openFeed(w.t, w.api)
	w.peer.SetReadLimit(4 << 20)
}

func (w *weekTrial) request(method string, params any) Page {
	w.t.Helper()
	id := newID()
	data, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		w.t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(w.ctx, 10*time.Second)
	defer stop()
	if err = w.peer.Write(ctx, websocket.MessageText, data); err != nil {
		w.t.Fatal(err)
	}
	for {
		kind, raw, err := w.peer.Read(ctx)
		if err != nil || kind != websocket.MessageText {
			w.t.Fatal("lost socket", err)
		}
		if string(raw) == "changed" || string(raw) == "heartbeat" {
			continue
		}
		var res struct {
			ID, Error string
			Result    *Page
		}
		if err = json.Unmarshal(raw, &res, json.MatchCaseInsensitiveNames(true)); err != nil || res.ID != id || res.Result == nil || res.Error != "" {
			w.t.Fatal(method, "failed", res.Error, err)
		}
		return *res.Result
	}
}
func (w *weekTrial) history() Page { return w.request("chat.history", map[string]int{"workspace": 1}) }
func (w *weekTrial) work(c WorkChange) {
	w.t.Helper()
	c.ChatID, c.Mode = w.chat, ProtocolMode
	if c.CommandID == "" {
		c.CommandID = newID()
	}
	w.request("work.change", c)
}
func weekCall(tool string, args map[string]string) inference.Call {
	raw, _ := json.Marshal(args)
	return inference.Call{Tool: tool, Args: raw}
}
func (w *weekTrial) expect(label string, ok bool) {
	w.t.Helper()
	if !ok {
		w.report.Missed = append(w.report.Missed, label)
		w.t.Fatal("missed:", label)
	}
	w.report.Outcomes = append(w.report.Outcomes, label)
}
func (w *weekTrial) run(label string, j *Job, step scriptTurn) {
	w.t.Helper()
	if w.scripts != nil {
		w.scripts <- step
	}
	before := time.Now()
	model := os.Getenv("WADDLEBY_FAST_MODEL")
	if !j.UseFastModel() {
		model = os.Getenv("WADDLEBY_DEEP_MODEL")
	}
	w.db.Process(w.ctx, j, model, w.worker.Turn, nil)
	r := weekTurn{Step: label, Day: w.report.Days, Millis: time.Since(before).Milliseconds(), Actions: len(j.proposals)}
	var m turn.Metrics
	var state string
	if err := w.db.db.QueryRow(w.ctx, `SELECT metrics,disposition FROM inference_attempts WHERE job_id=$1 ORDER BY started_at DESC LIMIT 1`, j.id).Scan(&m, &state); err != nil {
		w.t.Fatal("missing attempt", err)
	}
	r.Usage = m
	r.Reads, r.Retries = m.ContextReads, m.ProviderRetries
	w.report.Attempts++
	w.report.Rounds += m.ModelRounds
	// Match the native dashboard. Unknown usage or tiers are never free.
	if (m.Model == "gpt-6.3-astra" || m.Model == "gpt-6.2-astra") && m.Input+m.Output > 0 && m.Input >= m.Cached {
		factor := map[string]float64{"": 1, "standard": 1, "default": 1, "fast": 2, "priority": 2}[m.Tier]
		if factor > 0 {
			w.report.Priced++
			if w.report.EstimatedUSD == nil {
				w.report.EstimatedUSD = new(float64)
			}
			*w.report.EstimatedUSD += (float64(m.Input-m.Cached)*8 + float64(m.Cached)*0.4 + float64(m.Output)*40) * factor / 1e6
		}
	}
	if m.Tokens > 0 {
		r.Tokens = &m.Tokens
		w.report.Reported++
		if w.report.Tokens == nil {
			w.report.Tokens = new(int64)
		}
		*w.report.Tokens += m.Tokens
	}
	w.report.Runs = append(w.report.Runs, r)
	w.expect(label+" committed", state == "committed")
}
func (w *weekTrial) ask(label, body string, step scriptTurn) Message {
	w.t.Helper()
	id := newID()
	send := map[string]string{"commandId": id, "body": body, "mode": ProtocolMode, "chatId": w.chat}
	w.request("chat.send", send)
	j, err := w.db.NextJob(w.ctx, true)
	if err != nil || j == nil || j.id != id {
		w.t.Fatal("missing interactive claim", err)
	}
	w.run(label, j, step)
	for _, m := range w.history().Messages {
		if m.ReplyTo != nil && *m.ReplyTo == id {
			return m
		}
	}
	w.t.Fatal("answer was not visible to the client")
	return Message{}
}

func (w *weekTrial) journey() {
	t, ctx, s := w.t, w.ctx, w.db
	trip, work, task := newID(), newID(), newID()
	w.work(WorkChange{Action: "create_topic", CommandID: trip, Title: "Japan trip"})
	w.work(WorkChange{Action: "set_constraints", Target: trip, Rev: 1, Limits: &ProjectLimits{Budget: "5000", Currency: "CHF", Basis: "person", Start: "2032-04-02", End: "2032-04-14"}})
	w.work(WorkChange{Action: "set_people", Target: trip, Rev: 1, Expense: &CostEdit{People: 2}})
	w.work(WorkChange{Action: "save_cost", Target: trip, Rev: 2, Expense: &CostEdit{Cost: &agenttools.Cost{Title: "Travel estimate", Currency: "CHF", Amount: "4680", Quantity: 1, Stage: "estimated", Scope: "person"}}})
	w.work(WorkChange{Action: "create_task", CommandID: task, Target: trip, Title: "Sort photos"})
	budget := w.ask("budget", "What is the budget per person for the Japan trip? How much is left for the group in total? Use CHF digits without separators.", scriptTurn{
		reply: "CHF 5000 per person and CHF 640 left in total.",
		calls: []inference.Call{weekCall("consult_topic", map[string]string{"name": "Japan trip", "section": "budget"})}})
	evidence := w.request("sources.list", map[string]string{"id": budget.ID}).Evidence
	w.expect("cross-project answer", strings.Contains(budget.Body, "640") && strings.Contains(budget.Body, "5000") && slices.Contains(budget.TopicLinks, trip) && evidence != nil && slices.ContainsFunc(evidence.Items, func(hit turn.ContextHit) bool { return hit.Kind == "project" }))
	const order = "Move Sort photos to later in today’s plan."
	w.ask("priority", order, scriptTurn{reply: "Moved to later today.", calls: []inference.Call{weekCall("read_today", map[string]string{"query": ""}), weekCall("prioritize_today", map[string]string{"target": task, "status": "later", "detail": order})}})
	group := func() string {
		for _, v := range w.request("plan.today", struct{}{}).Today.Items {
			if v.ID == task {
				return v.Group
			}
		}
		return ""
	}
	w.expect("priority persisted", group() == "later")
	w.at(2, 10)
	w.reconnect()
	w.expect("next day exposes task after reconnect", group() == "first")

	account := connector.Account{ID: "google", User: "week@tests.example", Operations: []string{"create_email"}}
	fixture := investigationFixture{workspaceFixture{t, ctx, s, w.chat}}
	fixture.publish(account)
	const destination = "studio@tests.example"
	const body = "Please confirm the venue change."
	answer := w.ask("request correction", "Prepare an email for approval to "+destination+" with subject Venue and exactly this body: "+body+" Track the outcome after delivery and prepare an unsent 48-hour check-in. Do not send anything now.", scriptTurn{
		reply: "Ready for your review.",
		calls: []inference.Call{weekCall("connector_write", map[string]string{"integration": "google", "operation": "create_email", "destination": destination, "title": "Venue", "detail": body, "goal": "Confirm the venue change", "followUp": "Have you confirmed the new venue?"})}})
	exchange := func(r *connector.Receipt) *connector.Write {
		t.Helper()
		result, err := s.Exchange(ctx, connector.Call{Account: account, Heartbeat: true, Receipt: r})
		if err != nil || !result.OK {
			t.Fatal("exchange failed", err)
		}
		return result.Write
	}
	w.expect("no automatic delivery", exchange(nil) == nil && len(answer.Requests) == 1)
	card := answer.Requests[0]
	p := card.Proposal
	w.expect("exact proposal", card.State == "pending" && p.Operation == "create_email" && p.Destination == destination && p.Title == "Venue" && p.Detail == body && p.Goal != "" && p.FollowUp != "")
	approve := WorkChange{Action: "confirm_write", Target: card.ID, Digest: card.Digest, CommandID: newID()}
	w.work(approve)
	w.work(approve)
	fixture.publish(account)
	sent := exchange(nil)
	w.expect("single authorized claim", sent != nil && sent.Destination == destination && sent.Body == body && sent.Authorized("google", account.User, time.Now()) && exchange(nil) == nil)
	w.report.Deliveries++
	receipt := &connector.Receipt{ID: sent.ID, Outcome: "completed", Thread: "workshop", Sent: "abc"}
	exchange(receipt)
	exchange(receipt)
	waiting := func() Commitment {
		for _, v := range w.history().Workspace.Commitments {
			if v.WriteID == card.ID {
				return v
			}
		}
		return Commitment{}
	}
	c := waiting()
	w.expect("follow-through after receipt", c.State == "waiting" && c.Due.Equal(s.schedule.now().Add(48*time.Hour)))
	observe := func(label, version, text string, proof bool) string {
		t.Helper()
		now := s.schedule.now()
		r := connector.Resource{ID: "mail:" + version, Thread: "workshop", Version: version, State: destination + " · " + text}
		account.Resources = append(account.Resources, r)
		fixture.publish(account)
		event := connector.Event{ID: newID(), Text: r.State, Items: []connector.Observation{{ID: newID(), Resource: r.ID, Version: r.Version, Text: r.State, At: now}}}
		for range 2 {
			if err := s.Ingest(ctx, account, event, now); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.screen(ctx, now.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		j, err := s.dispatch(ctx, now.Add(3*time.Minute), false)
		if err != nil || j == nil || j.stage != turn.Route || len(j.events) != 1 || len(j.events[0].Waiting) != 1 {
			t.Fatal("expected one filtered event", err)
		}
		d := decision{Decision: "silent"}
		if proof {
			d.Fulfilled = c.ID
			d.Proof = text
		}
		w.run(label, j, scriptTurn{reply: answerFor(t, j.id, d).Final})
		return j.id
	}
	w.at(3, 14)
	ack := observe("acknowledgment", "ack", "We received your request and will check tomorrow.", false)
	w.expect("acknowledgment leaves result open", waiting().State == "waiting")
	if err := s.db.QueryRow(ctx, `SELECT outcome FROM notice_decisions WHERE source_id=$1`, ack).Scan(&w.report.Acknowledgment); err != nil {
		t.Fatal(err)
	}
	if w.report.Acknowledgment == "delivered" || w.report.Acknowledgment == "deferred" {
		w.report.Extra = append(w.report.Extra, "acknowledgment")
	}
	w.at(4, 9)
	observe("confirmation", "confirmed", "The venue change is confirmed for your workshop.", true)
	w.expect("proof closes the right request", waiting().State == "done" && waiting().Evidence != "")
	if err := s.followCommitments(ctx, w.at(4, 12)); err != nil {
		t.Fatal(err)
	}
	if waiting().Notice != "" {
		w.report.Extra = append(w.report.Extra, "resolved commitment")
	}

	now := w.at(5, 11)
	w.work(WorkChange{Action: "create_topic", CommandID: work, Title: "In-person Zurich studio shift"})
	w.work(WorkChange{Action: "set_constraints", Target: work, Rev: 1, Limits: &ProjectLimits{Start: "2032-04-05", End: "2032-04-06"}})
	primary := min(trip, work)
	var facts []ReviewItem
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		snapshot, err := readWorkspace(ctx, tx)
		if err != nil {
			return false, err
		}
		facts = snapshot.dependencies(*snapshot.topic(primary), now)
		return true, s.reviewOne(ctx, tx, snapshot, primary, now, false)
	})
	if err != nil || len(facts) != 1 {
		t.Fatal("overlap not scheduled", err)
	}
	j, err := s.dispatch(ctx, now.Add(time.Minute), false)
	if err != nil || j == nil || j.reviewID == "" {
		t.Fatal("missing review", err)
	}
	w.run("project collision", j, scriptTurn{reply: `{"focus":"` + facts[0].ID + `"}`})
	w.expect("one conflict with linked evidence", slices.ContainsFunc(w.history().Messages, func(m Message) bool {
		return m.TopicID == primary && strings.Contains(m.Body, "2032-04-05") && slices.Contains(m.TopicLinks, max(trip, work))
	}))

	w.at(6, 9)
	const title = "Submit the travel waiver"
	const deadline = "2032-02-07T23:00:00Z"
	w.ask("promise", "Track this personal commitment in Main Chat: "+title+" by "+deadline+". Just track the commitment. Do not create a reminder or task.", scriptTurn{reply: "I’ll check on the waiver.", calls: []inference.Call{weekCall("track_commitment", map[string]string{"title": title, "at": deadline})}})
	due := func() Commitment {
		for _, v := range w.history().Workspace.Commitments {
			if v.WriteID == "" && strings.Contains(strings.ToLower(v.Title), "waiver") {
				return v
			}
		}
		return Commitment{}
	}
	if v := due(); v.State != "waiting" || v.Due.UTC().Format(time.RFC3339) != deadline {
		w.report.Forgotten++
		w.expect("waiver deadline", false)
	}
	for range 2 {
		if err = s.followCommitments(ctx, w.at(6, 23)); err != nil {
			t.Fatal(err)
		}
	}
	if due().Notice != "" {
		w.report.Extra = append(w.report.Extra, "quiet-hour reminder")
	}
	w.expect("quiet hours", due().State == "due" && due().Notice == "")
	w.reconnect()
	for range 2 {
		if err = s.morningBrief(ctx, w.at(7, 8)); err != nil {
			t.Fatal(err)
		}
	}
	promise := due()
	if promise.Notice == "" || promise.State != "due" {
		w.report.Forgotten++
	}
	var count int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM brief_sources WHERE source_id=$1 AND kind='commitment'`, promise.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < count; i++ {
		w.report.Extra = append(w.report.Extra, "duplicate brief")
	}
	w.report.Interruptions = len(w.report.Extra)
	w.expect("one morning handoff", count == 1 && w.report.Forgotten == 0)
	w.work(WorkChange{Action: "complete_commitment", Target: promise.ID, Rev: promise.Rev})
	w.expect("no unfinished commitments", due().State == "done" && waiting().State == "done")
	w.expect("no unnecessary interruptions", w.report.Interruptions == 0)
	w.expect("one synthetic delivery", exchange(nil) == nil && w.report.Deliveries == 1)
	w.expect("usage accounted", w.scripts != nil || w.report.Attempts == w.report.Reported)
}
