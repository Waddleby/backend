package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/push"
	"waddleby.local/waddleby/turn"
)

type outageFixture struct {
	workspaceFixture
	now time.Time
}

func newOutageFixture(t *testing.T) outageFixture {
	f := outageFixture{disposable(t), time.Now()}
	// It is midday for the owner, whenever this runs. In the morning a summary
	// joins the morning brief and has its title. Etc/GMT+3 is behind UTC.
	var err error
	f.store.schedule, err = NewSchedulePolicy(fmt.Sprintf("Etc/GMT%+d", f.now.UTC().Hour()-12), "00:00-00:00", true, true)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE chat_automation SET paused=false,last_brief=current_date+1")
	f.store.EnablePush()
	registration, _ := json.Marshal(map[string]any{"chatId": f.chat, "deviceId": newID(), "token": strings.Repeat("ab", 32), "zone": "UTC"})
	if _, err := f.store.RegisterPush(f.ctx, registration); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f outageFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.db.Exec(f.ctx, query, args...); err != nil {
		f.t.Fatal(query, err)
	}
}

// arrive delivers one change of each record from one account.
func (f outageFixture) arrive(source, version string, critical bool, texts map[string]string) {
	f.t.Helper()
	a := connector.Account{ID: source, User: source + "-owner"}
	for id, text := range texts {
		a.Resources = append(a.Resources, connector.Resource{ID: id, State: text, Version: version})
	}
	if _, err := f.store.Exchange(f.ctx, connector.Call{Account: a}); err != nil {
		f.t.Fatal(err)
	}
	for id, text := range texts {
		o := connector.Observation{ID: newID(), Resource: id, Version: version, At: time.Now(), Text: text, Critical: critical}
		if _, err := f.store.Exchange(f.ctx, connector.Call{Account: a, Event: &connector.Event{ID: o.ID, Text: text, Items: []connector.Observation{o}}}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// pass moves everything that waits into the past, as if the time had gone by.
func (f outageFixture) pass(d time.Duration) {
	f.t.Helper()
	s := d.Seconds()
	f.exec("UPDATE connector_events SET received_at=received_at-make_interval(secs=>$1),started_at=started_at-make_interval(secs=>$1),retry_at=retry_at-make_interval(secs=>$1),held_at=held_at-make_interval(secs=>$1),notice_at=notice_at-make_interval(secs=>$1)", s)
	f.exec("UPDATE connector_accounts SET seen_at=seen_at-make_interval(secs=>$1),read_at=read_at-make_interval(secs=>$1)", s)
	f.exec("UPDATE model_outages SET since=since-make_interval(secs=>$1),next_try=next_try-make_interval(secs=>$1),told_at=told_at-make_interval(secs=>$1)", s)
	f.exec("UPDATE brief_items SET release_at=release_at-make_interval(secs=>$1)", s)
	f.exec("UPDATE agent_jobs SET ready_at=ready_at-make_interval(secs=>$1) WHERE state='queued'", s)
	f.exec("UPDATE chat_schedules SET due_at=due_at-make_interval(secs=>$1) WHERE due_at IS NOT NULL", s)
}

// online brings the connectors back. They fail and recover on their own.
func (f outageFixture) online() {
	f.t.Helper()
	f.exec("UPDATE connector_accounts SET seen_at=now(),read_at=now()")
}

// tick runs the sweeps of the worker.
func (f outageFixture) tick() {
	f.t.Helper()
	for _, sweep := range []func(context.Context) error{f.store.tellAlarms, f.store.followOutage, f.store.expireConnectors} {
		if err := sweep(f.ctx); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.store.morningBrief(f.ctx, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

// work runs what is due now and returns how often a model was asked.
func (f outageFixture) work(run turn.Runner) (calls int) {
	f.t.Helper()
	for range 50 {
		j, err := f.store.dispatch(f.ctx, time.Now(), false)
		if err != nil {
			f.t.Fatal(err)
		}
		if j == nil {
			return calls
		}
		f.store.Process(f.ctx, j, func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
			calls++
			return run(ctx, r, u, p)
		}, nil)
	}
	f.t.Fatal("the work never ends")
	return calls
}

func (f outageFixture) alerts() (kinds []string) {
	f.t.Helper()
	for range 20 {
		if err := f.store.deliverOne(f.ctx, func(_ context.Context, a push.Alert) push.Outcome {
			kinds = append(kinds, a.Kind)
			return push.Sent
		}); err != nil {
			f.t.Fatal(err)
		}
	}
	return kinds
}

func (f outageFixture) messages(part string) (n int) {
	f.t.Helper()
	for _, m := range f.history(f.chat) {
		n += strings.Count(m.Body, part)
	}
	return n
}

// trail shows what became of every update, for a failed test.
func (f outageFixture) trail() string {
	var out string
	if err := f.store.db.QueryRow(f.ctx, `SELECT coalesce(string_agg(concat_ws(' ',resource_id,state,reason,failures,'retry',retry_at-now()),E'\n' ORDER BY received_at),'')
 FROM connector_events`).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	for _, m := range f.history(f.chat) {
		out += "\n> " + m.Body
	}
	return out
}

func refuse(p turn.Problem) turn.Runner {
	return func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{}, errors.Join(turn.ErrFailed, &turn.ProviderError{Problem: p})
	}
}

// judge notifies about every item and repeats its text.
func judge(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string)) (turn.Answer, error) {
	var in struct {
		Items []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"items"`
	}
	if !r.Connector {
		return turn.Answer{Final: "OK"}, nil
	}
	if err := json.Unmarshal([]byte(r.History[len(r.History)-1].Body), &in); err != nil {
		return turn.Answer{}, err
	}
	var out struct {
		Decisions []map[string]string `json:"decisions"`
	}
	for _, item := range in.Items {
		out.Decisions = append(out.Decisions, map[string]string{"id": item.ID, "decision": "notify", "summary": item.Text})
	}
	raw, err := json.Marshal(out)
	return turn.Answer{Final: string(raw)}, err
}

// The plan's limit lasts longer than a day. Nothing is lost, the owner hears
// about it once, and the backlog arrives as one summary.
func TestPlanLimitDatabase(t *testing.T) {
	f := newOutageFixture(t)
	f.arrive("google", "1", false, map[string]string{"mail:18f2a0b1": "bank@example.org · Your card was blocked", "mail:18f2a0b2": "school@example.org · Trip on Friday"})
	f.arrive("linear", "1", false, map[string]string{"issue:1": "OPS-1 is due today"})
	limit := refuse(turn.PlanLimit)
	if calls := f.work(limit); calls != 1 {
		t.Fatal("asked again without a pause", calls)
	}
	f.tick()
	asked := 0
	for hour := range 30 {
		if hour == 10 {
			// A new process knows only the database.
			fresh := NewStore(f.store.db, f.store.schedule, nil)
			fresh.Metrics, fresh.pushEnabled = f.store.Metrics, true
			f.store = fresh
		}
		if hour == 12 {
			f.arrive("homeassistant", "1", true, map[string]string{"binary_sensor.sink": `At 03:11 Home Assistant entity binary_sensor.sink changed from "Sink leak · off" to "Sink leak · on". Home Assistant class moisture.`})
			// The same sensor flaps, and a tamper contact is no reason for an alarm.
			f.arrive("homeassistant", "2", true, map[string]string{"binary_sensor.sink": `At 03:12 Home Assistant entity binary_sensor.sink changed from "Sink leak · off" to "Sink leak · on". Home Assistant class moisture.`})
			f.arrive("homeassistant", "1", true, map[string]string{"binary_sensor.case": `At 03:12 Home Assistant entity binary_sensor.case changed from "Case · off" to "Case · on". Home Assistant class tamper.`})
		}
		f.pass(time.Hour)
		f.tick()
		asked += f.work(limit)
		f.tick()
	}
	// Each time for the role that failed and for one with another model.
	if asked > 60 {
		t.Fatal("asked more than twice per pause", asked)
	}
	if got := f.alerts(); !slices.Equal(got, []string{"urgent", "update"}) {
		t.Fatal("alerts during the outage", got)
	}
	if f.messages("usage limit") != 1 || f.messages("Water at") != 1 || f.messages("Sink leak · on") != 1 {
		t.Fatal("notices", f.trail())
	}
	var waiting int
	if err := f.store.db.QueryRow(f.ctx, "SELECT count(*) FROM connector_events WHERE state='queued' AND body<>''").Scan(&waiting); err != nil || waiting != 4 {
		t.Fatal("lost updates", waiting, err)
	}

	// The provider is back before the connectors are.
	f.pass(time.Hour)
	if f.work(judge); f.messages("OPS-1") != 0 {
		t.Fatal("judged updates of a source that is still away", f.trail())
	}
	f.pass(20 * time.Minute)
	f.tick()
	f.online()
	f.work(judge)
	f.tick()
	f.pass(5 * time.Minute)
	f.online()
	f.tick()
	f.tick()
	if f.messages("I can think again") != 1 || f.messages("4 updates waited") != 1 {
		t.Fatal("the end", f.trail())
	}
	for _, text := range []string{"Your card was blocked", "Trip on Friday", "OPS-1 is due today"} {
		if f.messages(text) != 1 {
			t.Fatal("not exactly once:", text, f.trail())
		}
	}
	if rows := f.history(f.chat); len(rows) != 4 || f.messages("What waited") != 1 {
		t.Fatal("not one summary", f.trail())
	}
	if got := f.alerts(); len(got) != 2 || slices.Contains(got, "urgent") {
		t.Fatal("alerts afterwards", got)
	}
}

// The worker stops while a check runs. Its failure is stored on the bus, or
// nowhere at all.
func TestInterruptedCheckDatabase(t *testing.T) {
	f := newOutageFixture(t)
	for _, stored := range []bool{true, false} {
		text := "stored failure"
		if !stored {
			text = "no result"
		}
		f.arrive("google", "1", false, map[string]string{"mail:" + map[bool]string{true: "aaaa0001", false: "aaaa0002"}[stored]: text})
		j, err := f.store.dispatch(f.ctx, time.Now(), false)
		if err != nil || j == nil {
			t.Fatal("claim", err)
		}
		f.exec("INSERT INTO inference_attempts(id,job_id,kind,lease_at,inputs) VALUES($1,$2,'route',$3,jsonb_build_object('at',$3::timestamptz))", attemptID(), j.id, j.lease)
		fresh := NewStore(f.store.db, f.store.schedule, nil)
		if stored {
			recoverResults, err := fresh.Recovery(f.ctx, func(context.Context, string, bool) (turn.Answer, bool, error) {
				return turn.Answer{}, true, errors.Join(turn.ErrFailed, &turn.ProviderError{Problem: turn.Outage})
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = recoverResults(); err != nil {
				t.Fatal(err)
			}
		} else {
			f.pass(4 * time.Minute)
			f.online()
			f.tick()
			if early := f.work(judge); early != 0 {
				t.Fatal("repeated an unknown outcome at once")
			}
		}
		f.pass(10 * time.Minute)
		f.online()
		if f.work(judge); f.messages(text) != 1 {
			t.Fatal("lost after a restart:", text, f.trail())
		}
	}
}

// One update breaks every check it is part of. The others arrive, and the
// owner still sees the broken one.
func TestBrokenUpdateDatabase(t *testing.T) {
	f := newOutageFixture(t)
	for _, problem := range []turn.Problem{turn.BadRequest, turn.Outage} {
		t.Run(string(problem), func(t *testing.T) {
			f.t = t
			prefix := string(problem) + " "
			ids := map[string]string{"mail:bbbb0001": prefix + "poison", "mail:bbbb0002": prefix + "rent", "mail:bbbb0003": prefix + "dentist"}
			f.arrive("google", string(problem), false, ids)
			for range 12 {
				f.work(func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
					if strings.Contains(r.History[len(r.History)-1].Body, "poison") {
						return refuse(problem)(ctx, r, u, p)
					}
					return judge(ctx, r, u, p)
				})
				f.pass(16 * time.Minute)
				f.online()
			}
			f.pass(24 * time.Hour)
			f.online()
			f.tick()
			for _, text := range ids {
				if f.messages(text) != 1 {
					t.Fatal("not exactly once:", text, f.trail())
				}
			}
			if f.messages("Not checked: "+prefix) != 1 || f.messages("Not checked: "+prefix+"poison") != 1 {
				t.Fatal("does not say that nobody checked it", f.trail())
			}
		})
	}
}

// A one-time check and a private job outlast an outage and two short ones. If
// the provider then still fails only for them, the owner hears about it.
func TestScheduleOutageDatabase(t *testing.T) {
	f := newOutageFixture(t)
	add := func(detail string) {
		f.exec(`INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at) VALUES(gen_random_uuid(),$1,'followup',$2,'once','UTC',now(),now())`, f.chat, detail)
	}
	add("Check the train")
	if calls := f.work(refuse(turn.SignedOut)); calls != 1 {
		t.Fatal("asked", calls)
	}
	f.pass(20 * time.Minute)
	if calls := f.work(judge); calls != 0 {
		t.Fatal("keeps asking without a sign-in")
	}
	// The owner signs in again. Nothing waits for the next hourly try.
	if err := f.store.AskAgain(f.ctx); err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
		return turn.Answer{Final: "On time."}, nil
	}
	only := func(p turn.Problem) turn.Runner {
		return func(ctx context.Context, r turn.Request, u <-chan turn.Update, fn func(string)) (turn.Answer, error) {
			if r.History[len(r.History)-1].Body == "Reply with OK." {
				return ok(ctx, r, u, fn)
			}
			return refuse(p)(ctx, r, u, fn)
		}
	}
	for range 2 {
		f.work(only(turn.Outage))
		f.pass(20 * time.Minute)
	}
	if f.work(ok); f.messages("On time.") != 1 || f.messages("I gave up") != 0 {
		t.Fatal("lost or repeated", f.trail())
	}
	add("Check the ferry")
	f.exec("INSERT INTO agent_jobs(job_key,topic_id,kind,objective,ready_at) VALUES('outage',$1,'worker','Compare the hotels',now())", f.chat)
	for range 8 {
		f.work(only(turn.Outage))
		j, err := f.store.NextPrivate(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if j != nil {
			f.store.Process(f.ctx, j, only(turn.Outage), nil)
		}
		f.pass(20 * time.Minute)
	}
	for _, work := range []string{"Check the ferry", "Compare the hotels"} {
		if f.messages("I gave up on “"+work) != 1 {
			t.Fatal("gave up in silence:", work, f.trail())
		}
	}
}

// Every notice the owner needs, whatever overlaps. Nothing waits here, so only
// the probe can find the end.
func TestOverlappingOutagesDatabase(t *testing.T) {
	f := newOutageFixture(t)
	fail := func(j *Job, p turn.Problem) { f.store.observe(f.ctx, j, &turn.ProviderError{Problem: p}) }
	f.arrive("google", "1", false, map[string]string{"mail:cccc0001": "rent"})
	fail(&Job{research: true}, turn.NoModel)
	f.tick()
	if f.work(judge); f.messages("rent") != 1 {
		t.Fatal("a missing model for research stops sorting", f.trail())
	}
	fail(&Job{}, turn.Outage)
	f.pass(6 * time.Minute)
	f.tick()
	fail(&Job{}, turn.SignedOut)
	f.tick()
	fail(&Job{}, turn.Outage)
	fail(&Job{}, turn.SignedOut)
	f.tick()
	for _, notice := range []string{"Part of my work has stopped", "I can’t reach ChatGPT", "Connect ChatGPT again"} {
		if f.messages(notice) != 1 {
			t.Fatal("not told once:", notice, f.trail())
		}
	}
	// A refused request is an answer too. With nothing to try, the second one
	// is proof enough.
	f.pass(2 * time.Hour)
	f.work(refuse(turn.BadRequest))
	f.pass(6 * time.Minute)
	f.work(refuse(turn.BadRequest))
	if f.messages("I can think again") != 1 {
		t.Fatal("the total outage never ends", f.trail())
	}
	f.pass(2 * time.Hour)
	f.work(judge)
	f.pass(6 * time.Minute)
	if f.work(judge); f.messages("had stopped is running again") != 1 {
		t.Fatal("the missing model never comes back", f.trail())
	}
}

// What cannot be kept or checked is named, and what the owner took back is gone.
func TestHeldUpdatesDatabase(t *testing.T) {
	f := newOutageFixture(t)
	limit := refuse(turn.PlanLimit)
	// Every kind of record that Google checks bring goes with its own switch.
	kinds := map[string]string{"gmail": "mail:ffff0001", "calendar": "calendar:1", "tasks": "task:1", "drive": "drive:1"}
	for product, record := range kinds {
		f.arrive("google", "1", false, map[string]string{record: "private " + product})
	}
	left := len(kinds)
	for product := range kinds {
		if err := f.store.WithdrawReports(f.ctx, "google."+product); err != nil {
			t.Fatal(err)
		}
		left--
		var texts int
		if err := f.store.db.QueryRow(f.ctx, "SELECT count(*) FROM connector_events WHERE body<>''").Scan(&texts); err != nil || texts != left {
			t.Fatal("wrong texts after", product, texts, left, err)
		}
	}
	// The owner disconnects an account while one check reads it and another.
	f.arrive("google", "1", false, map[string]string{"mail:dddd0000": "clinic appointment"})
	f.arrive("linear", "1", false, map[string]string{"issue:0": "OPS-0 is done"})
	both := 0
	f.work(func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
		both += strings.Count(r.History[len(r.History)-1].Body, `"text"`)
		if err := f.store.WithdrawReports(ctx, "google"); err != nil {
			t.Fatal(err)
		}
		return judge(ctx, r, u, p)
	})
	if both != 2 || f.messages("OPS-0") != 1 {
		t.Fatal("the other account lost its update", both, f.trail())
	}
	f.arrive("google", "1", false, map[string]string{"mail:dddd0001": "clinic result"})
	f.arrive("linear", "1", false, map[string]string{"issue:1": "OPS-1 is due"})
	f.arrive("github", "1", false, map[string]string{"issue:2": "review this"})
	f.work(limit)
	f.tick()
	var text int
	if err := f.store.WithdrawReports(f.ctx, "google"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.db.QueryRow(f.ctx, "SELECT count(*) FROM connector_events WHERE connector='google' AND body<>''").Scan(&text); err != nil || text != 0 {
		t.Fatal("kept the text of a disconnected account", err)
	}
	// One waits too long, and too many wait.
	f.exec("UPDATE connector_events SET received_at=now()-interval '9 days' WHERE connector='github'")
	f.exec(`INSERT INTO connector_events(connector,account,remote_id,body,resource_id,resource_version,received_at,held_at,triage)
 SELECT 'linear','linear-owner','n'||i,'old '||i,'issue:n'||i,'1',now()-interval '1 day'-i*interval '1 second',now(),'local' FROM generate_series(1,2004) i`)
	f.tick()
	f.pass(6 * time.Hour)
	f.work(judge)
	f.pass(6 * time.Minute)
	f.work(judge)
	if f.messages("I had to drop") != 1 || f.messages("5 from Linear, 1 from GitHub") != 1 {
		t.Fatal("dropped in silence", f.trail()[:2000])
	}
	// Linear never comes back. Its updates arrive unchecked, as one summary.
	f.pass(3 * time.Hour)
	for range 11 {
		f.tick()
	}
	before := len(f.history(f.chat))
	f.alerts()
	f.pass(25 * time.Hour)
	for range 3 {
		f.tick()
	}
	rows := f.history(f.chat)
	last := rows[len(rows)-1].Body
	if len(rows) != before+1 || strings.Count(last, "Not checked: ") != lateShown || !strings.Contains(last, "1980 from Linear") || len(f.alerts()) != 1 {
		t.Fatal("not one short summary", len(rows)-before, last)
	}
	if f.messages("clinic") != 0 {
		t.Fatal("published withdrawn text")
	}
}

// The owner stops sharing a lamp while a leak is being checked and a door
// waits. Only the lamp is forgotten, also in the brief.
func TestUnsharedDeviceDatabase(t *testing.T) {
	f := newOutageFixture(t)
	f.arrive("homeassistant", "1", false, map[string]string{"light.lamp": "Lamp on", "cover.garage": "Garage door open", "light.porch": "Porch on"})
	f.exec("UPDATE connector_events SET state='deferred' WHERE resource_id='light.porch'")
	f.exec("INSERT INTO brief_items(source_id,kind,topic_id,body,release_at) SELECT id,'event',$1,'Porch on',now() FROM connector_events WHERE resource_id='light.porch'", f.chat)
	f.arrive("homeassistant", "1", true, map[string]string{"binary_sensor.sink": "Sink is wet"})
	j, err := f.store.NextIncident(f.ctx)
	if err != nil || j == nil {
		t.Fatal("claim", err)
	}
	f.store.Process(f.ctx, j, func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
		if err := f.store.WithdrawReports(ctx, "homeassistant_1."+turn.HomeShared); err != nil {
			t.Fatal(err)
		}
		return judge(ctx, r, u, p)
	}, nil)
	f.tick()
	if calls := f.work(judge); calls != 0 || len(f.history(f.chat)) != 0 {
		t.Fatal("used a device before it is known what is shared", f.trail())
	}
	// The next session knows. An event can come before its inventory.
	home := connector.Account{ID: "homeassistant", User: "homeassistant-owner"}
	hall := connector.Observation{ID: newID(), Resource: "light.hall", Version: "1", At: time.Now(), Text: "Hall on"}
	if _, err := f.store.Exchange(f.ctx, connector.Call{Account: home, Event: &connector.Event{ID: hall.ID, Text: hall.Text, Items: []connector.Observation{hall}}}); err != nil {
		t.Fatal(err)
	}
	if calls := f.work(judge); calls != 0 || f.messages("Lamp") != 0 || f.messages("Sink") != 0 {
		t.Fatal("an event released what waits for the inventory", calls, f.trail())
	}
	// The session hears what waits, then names the hidden.
	waits, err := f.store.Exchange(f.ctx, connector.Call{Account: home, Resume: true})
	if slices.Sort(waits.Waiting); err != nil || !slices.Equal(waits.Waiting, []string{"binary_sensor.sink", "cover.garage", "light.hall", "light.lamp", "light.porch"}) {
		t.Fatal("does not know what waits", waits.Waiting, err)
	}
	home.Resources = []connector.Resource{{ID: "binary_sensor.sink", State: "Sink is wet", Version: "1"}, {ID: "cover.garage", State: "Garage door open", Version: "1"}}
	if _, err := f.store.Exchange(f.ctx, connector.Call{Account: home, Captured: time.Now(), Withdrawn: []string{"light.lamp", "light.porch"}}); err != nil {
		t.Fatal(err)
	}
	f.work(judge)
	f.pass(5 * time.Minute)
	f.online()
	f.tick()
	if f.messages("Sink is wet") != 1 || f.messages("Garage door open") != 1 || f.messages("Lamp") != 0 || f.messages("Porch") != 0 {
		t.Fatal("forgot the wrong device", f.trail())
	}
}

// The plan answers a probe but refuses the real work, for all of it or for one
// model. The owner hears that once, and the updates do not wait for days.
func TestRefusedWorkDatabase(t *testing.T) {
	probe := func(r turn.Request) bool { return r.History[len(r.History)-1].Body == "Reply with OK." }
	f := newOutageFixture(t)
	notices := func() int {
		return f.messages("I can’t think") + f.messages("stopped since") + f.messages("interruption lasted")
	}
	for _, problem := range []turn.Problem{turn.Refused, turn.NoModel} {
		t.Run(string(problem), func(t *testing.T) {
			f.t = t
			f.exec("UPDATE model_outages SET told_at=NULL")
			f.alerts()
			before := notices()
			for hour := range 24 {
				f.arrive("google", string(problem), false, map[string]string{fmt.Sprintf("mail:%08x", hour): fmt.Sprintf("%s mail %d.", problem, hour)})
				f.work(func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
					if probe(r) {
						return judge(ctx, r, u, p)
					}
					return refuse(problem)(ctx, r, u, p)
				})
				// The owner still gets answers in a chat.
				f.store.observe(f.ctx, &Job{main: true, interactive: true}, nil)
				f.tick()
				f.pass(61 * time.Minute)
				f.online()
			}
			// Unchecked mail comes with the next morning's brief.
			alerts := slices.DeleteFunc(f.alerts(), func(kind string) bool { return kind == "brief" })
			if n := notices() - before; n != 1 || len(alerts) != 1 {
				t.Fatal("notices and alerts in a day:", n, alerts, f.trail())
			}
			var old int
			if err := f.store.db.QueryRow(f.ctx, "SELECT count(*) FROM connector_events WHERE state='queued' AND received_at<now()-interval '6 hours'").Scan(&old); err != nil || old != 0 {
				t.Fatal("still wait for days", old, f.trail())
			}
			f.work(judge)
			f.tick()
			if n := f.messages("The interruption lasted"); n != map[turn.Problem]int{turn.Refused: 1, turn.NoModel: 2}[problem] {
				t.Fatal("the end", n, f.trail())
			}
			f.exec("DELETE FROM brief_items")
		})
	}
	f.t = t
	f.exec("UPDATE model_outages SET told_at=NULL")
	f.alerts()
	before := notices()
	for hour := range 24 {
		f.arrive("homeassistant", fmt.Sprint(hour), true, map[string]string{fmt.Sprintf("binary_sensor.case%d", hour): "Tamper contact"})
		f.arrive("google", "kite", false, map[string]string{fmt.Sprintf("mail:aa%06x", hour): fmt.Sprintf("sorted mail %d.", hour)})
		f.work(func(ctx context.Context, r turn.Request, u <-chan turn.Update, p func(string)) (turn.Answer, error) {
			if r.Role == turn.Kite {
				return refuse(turn.PlanLimit)(ctx, r, u, p)
			}
			return judge(ctx, r, u, p)
		})
		f.tick()
		f.pass(61 * time.Minute)
		f.online()
	}
	f.tick()
	for hour := range 24 {
		if f.messages(fmt.Sprintf("sorted mail %d.", hour)) != 1 {
			t.Fatal("the limit of one model stops sorting", hour, f.trail())
		}
	}
	if n := notices() - before; n != 1 {
		t.Fatal("told more than once", n, f.trail())
	}
}

// A provider that never replies must not use up the tries of an update.
func TestHangingProviderDatabase(t *testing.T) {
	f := newOutageFixture(t)
	f.arrive("google", "1", false, map[string]string{"mail:eeee0001": "invoice"})
	for range 12 {
		f.work(func(context.Context, turn.Request, <-chan turn.Update, func(string)) (turn.Answer, error) {
			return turn.Answer{}, errors.Join(turn.ErrFailed, context.DeadlineExceeded)
		})
		f.pass(70 * time.Minute)
		f.online()
		f.tick()
	}
	f.work(judge)
	f.tick()
	f.pass(5 * time.Minute)
	f.tick()
	if f.messages("invoice") != 1 || f.messages("Not checked") != 0 {
		t.Fatal("lost or unchecked", f.trail())
	}
}
