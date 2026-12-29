package chat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// While the provider gives no answer, background work waits instead of failing.
// Nothing that waits is used to ask again. A one-line probe does that after a
// growing pause, so a long outage costs no update a try. Its answer lets work
// try again. The outage is over once work of the role that failed gets through,
// because a plan can answer one line and still refuse the real request.
const (
	// A provider can name a reset days ahead, and the owner can lift a limit earlier.
	resetPause = 6 * time.Hour
	// A weekly limit and a day.
	keptHeld = "interval '8 days'"
	// Longer than a probe, so that a second one never runs meanwhile.
	probeLease = "3 minutes"
	// With nothing to try, a second answer after this time ends the outage.
	proofPause = "5 minutes"
	// Unknown outcomes in a row that count as an outage.
	lostLimit = 3
	// How many updates keep their text. Each one has at most 10 kB.
	heldLimit = 2000
	// Late updates gather this long for one summary.
	latePause = 3 * time.Minute
	// How many of them a summary shows in full. It counts the rest.
	lateShown = 20
)

// keptEvent is how long a queued update stays eligible.
const keptEvent = `e.received_at>now()-CASE WHEN e.held_at IS NULL THEN interval '24 hours' ELSE ` + keptHeld + ` END`

// sourceReady keeps an update waiting until its own source is back as well.
// Without that it would look outdated and be dropped. Message streams have no
// inventory to wait for.
const sourceReady = `(NOT (e.connector='homeassistant' AND EXISTS(SELECT FROM connector_accounts a WHERE ` + homeNarrowed + `)) AND (e.held_at IS NULL OR e.historical OR e.resource_id='' AND e.watch_id IS NULL OR e.resource_id ~ '^(slack|discord|notion):'
 OR (SELECT source_current(x.id,x.account,e.resource_id,x.seen_at,interval '90 seconds') FROM connector_accounts x WHERE x.id=e.connector)))`

// pauses are the first and the longest wait before asking again. Only the owner
// can repair a sign-in or a missing model, and a limit rarely lifts in minutes.
func pauses(p turn.Problem) (first, longest time.Duration) {
	switch p {
	case turn.PlanLimit:
		return 5 * time.Minute, time.Hour
	case turn.SignedOut, turn.NoModel, turn.Refused:
		return time.Hour, time.Hour
	}
	return 30 * time.Second, 15 * time.Minute
}

// AskAgain ends the pause, for instance after the owner signed in again. Only
// an answer ends the outage.
func (s *Store) AskAgain(ctx context.Context) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, "UPDATE model_outages SET next_try=now(),trying=false,refusals=0 WHERE since IS NOT NULL")
		return err == nil && tag.RowsAffected() > 0, err
	})
}

// homeNarrowed is a home whose owner shares fewer devices than before, until the
// next session has said which ones. Only its inventory sets the time of a read.
// Events and signs of life can come sooner, even a last one from the session
// before, so nothing from this home is used until then.
const homeNarrowed = `a.id='homeassistant' AND a.read_at IS NULL`

// modelReady tells whether no outage affects a role.
func modelReady(role string) string {
	return `NOT EXISTS(SELECT FROM model_outages o WHERE o.since IS NOT NULL AND NOT o.trying AND o.scope IN ('',` + role + `))`
}

const (
	eventRole    = `CASE WHEN e.critical OR e.stage='investigate' THEN 'kite' ELSE 'wren' END`
	scheduleRole = `CASE WHEN s.kind IN ('research','monitor') THEN 'kite' ELSE 'robin' END`
	jobRole      = `CASE WHEN j.kind IN ('morning','meeting') THEN 'lark' WHEN j.kind='reflection' THEN 'owl' ELSE 'kite' END`
)

// A clock that ran ahead and was corrected must not delay the next try for days.
const probeDue = `o.since IS NOT NULL AND NOT (o.trying AND o.refusals>0) AND (o.next_try<=now() OR o.next_try>now()+interval '7 hours') AND (o.scope='' OR NOT EXISTS(SELECT FROM model_outages w WHERE w.scope='' AND w.since IS NOT NULL AND NOT w.trying))`

// nextProbe asks the provider again. A total outage goes before the model of a
// single role.
func (s *Store) nextProbe(ctx context.Context) (*Job, error) {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM model_outages o WHERE "+probeDue+") AND NOT (SELECT paused FROM chat_automation)").Scan(&due); err != nil || !due {
		return nil, err
	}
	var j *Job
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var scope, role string
		err := tx.QueryRow(ctx, `UPDATE model_outages SET next_try=now()+interval '`+probeLease+`' WHERE scope=(SELECT o.scope FROM model_outages o WHERE `+probeDue+` ORDER BY o.next_try LIMIT 1) RETURNING scope,role`).Scan(&scope, &role)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		j = &Job{probe: turn.Role(role), probeScope: scope}
		return false, err
	})
	if err != nil {
		return nil, err
	}
	return j, nil
}

func (s *Store) processProbe(ctx context.Context, j *Job, run turn.Runner) {
	ask := func(role turn.Role) error {
		limited, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		_, err := run(limited, turn.Request{Role: role, History: []turn.Line{{Author: "owner", Body: "Reply with OK."}}}, nil, nil)
		return err
	}
	err := ask(j.probe)
	s.observe(ctx, j, err)
	if p, blocked := turn.Trouble(err); !blocked || j.probeScope != "" || p.Problem != turn.PlanLimit && p.Problem != turn.Refused {
		return
	}
	// Does it only concern the model of this role? Wren has one of its own.
	other := turn.Wren
	if j.probe == other {
		other = turn.Robin
	}
	if ask(other) != nil {
		return
	}
	if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return true, s.narrowOutage(ctx, tx, false) }); err != nil {
		s.Metrics.Warn("outage", err)
	}
}

// observe learns from every finished turn whether the provider answers.
func (s *Store) observe(ctx context.Context, j *Job, err error) {
	trouble, blocked := turn.Trouble(err)
	// Whoever refuses the content of a request is there.
	works := err == nil || errors.Is(err, turn.ErrProvider) && !blocked
	if err == nil {
		s.lost.Store(0)
	}
	if !works && !blocked {
		if !lostOutcome(err) || s.lost.Add(1) < lostLimit && j.probe == "" {
			return
		}
		trouble = turn.ProviderError{Problem: turn.Outage}
	}
	if works {
		var open bool
		if e := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM model_outages WHERE since IS NOT NULL)").Scan(&open); e != nil || !open {
			return
		}
	}
	save, stop := saveContext(ctx, 5*time.Second)
	defer stop()
	if e := s.connectorChange(save, func(tx pgx.Tx) (bool, error) {
		switch {
		case !works:
			return true, s.startOutage(save, tx, j, trouble)
		case j.probe != "":
			return true, s.letTry(save, tx, j.probeScope)
		default:
			return true, s.workDone(save, tx, j, err == nil)
		}
	}); e != nil {
		s.Metrics.Warn("outage", e)
	}
}

// letTry releases what waited after a probe got its answer.
func (s *Store) letTry(ctx context.Context, tx pgx.Tx, scope string) error {
	var trying bool
	err := tx.QueryRow(ctx, "SELECT trying FROM model_outages WHERE scope=$1 AND since IS NOT NULL", scope).Scan(&trying)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if trying {
		return s.endOutage(ctx, tx, []string{scope})
	}
	if _, err = tx.Exec(ctx, "UPDATE model_outages SET trying=true,next_try=now()+interval '"+proofPause+"' WHERE scope=$1", scope); err != nil {
		return err
	}
	return releaseHeld(ctx, tx)
}

// workDone ends an outage when the role that failed gets through again. Another
// role only shows that not everything has stopped.
func (s *Store) workDone(ctx context.Context, tx pgx.Tx, j *Job, answered bool) error {
	role := string(j.role())
	if !answered {
		_, err := tx.Exec(ctx, "UPDATE model_outages SET next_try=now() WHERE since IS NOT NULL AND NOT trying AND scope IN ('',$1)", role)
		return err
	}
	rows, err := tx.Query(ctx, "SELECT scope,role,trying,refusals FROM model_outages WHERE since IS NOT NULL AND scope IN ('',$1)", role)
	if err != nil {
		return err
	}
	var scope, failed string
	var trying, other bool
	var refusals int
	var over []string
	if _, err = pgx.ForEachRow(rows, []any{&scope, &failed, &trying, &refusals}, func() error {
		switch {
		case failed != role:
			other = !trying
		case refusals == 0 || !j.interactive:
			// A chat is no proof once background work was refused.
			over = append(over, scope)
		}
		return nil
	}); err != nil {
		return err
	}
	if other {
		return s.narrowOutage(ctx, tx, true)
	}
	return s.endOutage(ctx, tx, over)
}

// narrowOutage limits a total outage to the role that failed, and keeps its
// notice. soon asks for that role right away, since the plan has just answered.
func (s *Store) narrowOutage(ctx context.Context, tx pgx.Tx, soon bool) error {
	tag, err := tx.Exec(ctx, `INSERT INTO model_outages(scope,role,problem,since,next_try,resets_at,message_id,told,told_at,refusals)
 SELECT role,role,problem,since,CASE WHEN $1 THEN now() ELSE next_try END,resets_at,message_id,told,told_at,refusals FROM model_outages WHERE scope='' AND since IS NOT NULL
 ON CONFLICT(scope) DO UPDATE SET role=excluded.role,problem=excluded.problem,since=excluded.since,next_try=excluded.next_try,resets_at=excluded.resets_at,
  message_id=excluded.message_id,told=excluded.told,told_at=excluded.told_at,refusals=excluded.refusals,trying=false WHERE model_outages.since IS NULL`, soon)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.endOutage(ctx, tx, []string{""})
	}
	if _, err = tx.Exec(ctx, "UPDATE model_outages SET since=NULL,resets_at=NULL,message_id=NULL,told='',trying=false,refusals=0 WHERE scope=''"); err != nil {
		return err
	}
	return releaseHeld(ctx, tx)
}

// releaseHeld prepares what waited for its check. From here on it only waits
// for its own source.
func releaseHeld(ctx context.Context, tx pgx.Tx) error {
	if err := mergeHeld(ctx, tx); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE connector_events SET held_at=now() WHERE state='queued' AND held_at IS NOT NULL")
	return err
}

// lostOutcome is a turn that may have run. Stopping this worker is no evidence
// about the provider.
func lostOutcome(err error) bool {
	return errors.Is(err, turn.ErrLost) || errors.Is(err, context.DeadlineExceeded)
}

func (s *Store) startOutage(ctx context.Context, tx pgx.Tx, j *Job, p turn.ProviderError) error {
	role, scope := string(j.role()), j.probeScope
	if p.Problem == turn.NoModel {
		// The plan answered, so nothing else has stopped.
		var failed string
		err := tx.QueryRow(ctx, "UPDATE model_outages SET next_try=now() WHERE scope='' AND since IS NOT NULL AND NOT trying RETURNING role").Scan(&failed)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if failed == role {
			if err = s.narrowOutage(ctx, tx, false); err != nil {
				return err
			}
		}
		scope = role
	}
	var o struct {
		since    *time.Time
		trying   bool
		refusals int
		role     string
	}
	// A role that failed alone keeps its own entry.
	err := tx.QueryRow(ctx, `SELECT scope,since,trying,refusals,role FROM model_outages WHERE scope=$1 OR scope=$2 AND since IS NOT NULL ORDER BY scope=$2 AND since IS NOT NULL DESC LIMIT 1`, scope, role).Scan(&scope, &o.since, &o.trying, &o.refusals, &o.role)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	now := time.Now()
	opened := o.since == nil
	since := now
	if !opened {
		since = *o.since
	}
	work := j.probe == "" && !j.interactive
	j.tried = !opened && o.trying && work
	// Limits and sign-ins concern everything. Only a vague failure can come from
	// the content of this one job.
	j.suspect = opened && p.Problem == turn.Outage
	if opened || j.tried {
		o.role = role
	}
	if j.tried {
		o.refusals++
	}
	first, longest := pauses(p.Problem)
	next := now.Add(min(max(now.Sub(since)/2, first), longest))
	needsOwner := outage{problem: string(p.Problem)}.needsOwner()
	if j.tried && needsOwner {
		next = now.Add(longest)
		// The plan answers but refuses this work, whichever update it is about.
		if _, err = tx.Exec(ctx, `UPDATE connector_events e SET failures=least(failures+1,3) WHERE state='queued' AND held_at IS NOT NULL AND `+eventRole+`=$1`, role); err != nil {
			return err
		}
	}
	var resets *time.Time
	if p.Until.After(now) {
		resets = &p.Until
		next = p.Until
		if limit := now.Add(resetPause); next.After(limit) {
			next = limit
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO model_outages(scope,role,problem,since,next_try,resets_at,refusals) VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(scope) DO UPDATE SET role=excluded.role,problem=excluded.problem,since=excluded.since,next_try=excluded.next_try,resets_at=excluded.resets_at,refusals=excluded.refusals,trying=false`,
		scope, o.role, p.Problem, since, next, resets, o.refusals)
	return err
}

// endOutage closes the notices the owner got.
func (s *Store) endOutage(ctx context.Context, tx pgx.Tx, scopes []string) error {
	rows, err := tx.Query(ctx, `WITH before AS (SELECT * FROM model_outages WHERE since IS NOT NULL AND scope=ANY($1) FOR UPDATE)
 UPDATE model_outages o SET since=NULL,resets_at=NULL,message_id=NULL,told='',trying=false,refusals=0 FROM before b WHERE o.scope=b.scope
 RETURNING o.scope,b.told,b.since,coalesce(b.message_id::text,'')`, scopes)
	if err != nil {
		return err
	}
	ended, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (o outage, err error) {
		return o, r.Scan(&o.scope, &o.toldOf, &o.since, &o.message)
	})
	if err != nil || len(ended) == 0 {
		return err
	}
	if err = releaseHeld(ctx, tx); err != nil {
		return err
	}
	// A total outage comes first. Other roles can still share the notice about
	// a missing model.
	slices.SortFunc(ended, func(a, b outage) int { return strings.Compare(a.scope, b.scope) })
	for _, o := range ended {
		if o.message == "" {
			continue
		}
		var shared bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM model_outages WHERE since IS NOT NULL AND message_id=$1)", o.message).Scan(&shared); err != nil {
			return err
		}
		if !shared {
			return s.tellEnd(ctx, tx, o)
		}
	}
	return nil
}

func (s *Store) tellEnd(ctx context.Context, tx pgx.Tx, o outage) error {
	var main string
	var waiting int
	if err := tx.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),(SELECT count(*) FROM connector_events WHERE state IN ('queued','running') AND held_at IS NOT NULL)`).Scan(&main, &waiting); err != nil {
		return err
	}
	now := s.schedule.now()
	body := "I can think again."
	if o.toldOf == string(turn.NoModel) {
		body = "The part of my work that had stopped is running again."
	}
	body += " The interruption lasted from " + s.moment(o.since, now) + " to " + s.moment(now, now) + "."
	switch waiting {
	case 0:
	case 1:
		body += " One update waited. I’m checking it now."
	default:
		body += fmt.Sprintf(" %d updates waited. I’m going through them now, important ones first.", waiting)
	}
	dropped, err := reportDropped(ctx, tx)
	if err != nil {
		return err
	}
	if dropped != "" {
		body += "\n\n" + dropped
	}
	id := newID()
	if _, err = appendMessage(ctx, tx, main, id, body, nil, nil); err != nil {
		return err
	}
	// If the first notice never left, for instance overnight, both are news only
	// in the conversation.
	var alerted bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM push_attempts WHERE notice_id=$1)", o.message).Scan(&alerted); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "DELETE FROM chat_push WHERE message_id=$1", o.message); err != nil || !alerted {
		return err
	}
	return queueAlert(ctx, tx, id, "update")
}

// mergeHeld keeps only the newest state of a record that changed several times
// meanwhile. It carries the state from before the first change, so the check
// sees the whole difference. Messages are never states of one record.
func mergeHeld(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `WITH held AS (
 SELECT e.id,e.prior_state,row_number() OVER w AS age,first_value(e.prior_state) OVER w AS origin,count(*) OVER (PARTITION BY e.connector,e.account,e.resource_id) AS n
 FROM connector_events e WHERE e.state='queued' AND e.held_at IS NOT NULL AND NOT e.critical AND NOT e.priority AND NOT e.routine
 AND e.resource_id<>'' AND e.resource_id !~ '^(mail|slack|discord):'
 WINDOW w AS (PARTITION BY e.connector,e.account,e.resource_id ORDER BY e.observed_at,e.received_at,e.id))
 UPDATE connector_events e SET
  state=CASE WHEN h.age<h.n THEN 'silent' ELSE e.state END,reason=CASE WHEN h.age<h.n THEN 'replaced' ELSE e.reason END,
  body=CASE WHEN h.age<h.n THEN '' ELSE e.body END,finished_at=CASE WHEN h.age<h.n THEN now() END,
  counted=e.counted AND h.age=h.n,prior_state=CASE WHEN h.age=h.n AND h.origin<>'' THEN h.origin ELSE e.prior_state END
 FROM held h WHERE e.id=h.id AND h.n>1`)
	return err
}

// moment names a time for the owner, with the day if it isn't today.
func (s *Store) moment(at, now time.Time) string {
	at, now = at.In(s.schedule.zone), now.In(s.schedule.zone)
	if at.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return at.Format("15:04")
	}
	return at.Format("Mon 2 Jan, 15:04")
}

// holdEvents puts a batch back. The provider reported the failure, so nothing
// was decided and nothing can arrive later.
func (s *Store) holdEvents(ctx context.Context, tx pgx.Tx, j *Job) (string, error) {
	if err := j.settle(ctx, tx, "discarded"); err != nil {
		return "", err
	}
	if j.alarm() {
		return "deferred", s.tellAlarm(ctx, tx, j.id)
	}
	// The provider worked until this batch, right after a probe or for the second
	// time. Then the cause may be in these updates, so they count a failure.
	rows, err := tx.Query(ctx, `UPDATE connector_events SET state='queued',started_at=NULL,busy_delay=0,held_at=now(),
 failures=least(3,failures+CASE WHEN $3 OR $4 AND held_at IS NOT NULL THEN 1 ELSE 0 END),
 retry_at=now()+interval '30 seconds'
 WHERE state='running' AND batch_id=$1 AND started_at=$2 RETURNING id::text,failures`, j.id, j.lease, j.tried, j.suspect)
	if err != nil {
		return "", err
	}
	var id string
	var failures int
	var spent []string
	if _, err = pgx.ForEachRow(rows, []any{&id, &failures}, func() error {
		if failures > 2 {
			spent = append(spent, id)
		}
		return nil
	}); err != nil {
		return "", err
	}
	for _, id := range spent {
		if err := s.passOn(ctx, tx, id); err != nil {
			return "", err
		}
	}
	if len(spent) > 0 {
		return "failed", nil
	}
	return "retry", nil
}

var watchEvidence = strings.NewReplacer("Matched local routine: ", "")

// passOn hands an update to the owner that no check could finish. It waits for
// the next brief and says that nobody judged it.
func (s *Store) passOn(ctx context.Context, tx pgx.Tx, id string) error {
	var source, label, body, choice, stale, topic string
	var paused bool
	err := tx.QueryRow(ctx, `SELECT e.connector,a.display_label,e.body,p.choice,v.reason,coalesce(t.id,(SELECT id FROM topics WHERE is_chat))::text,(SELECT paused FROM chat_automation)
 FROM connector_events e JOIN connector_accounts a ON a.id=e.connector JOIN wake_preferences p ON p.id=e.id JOIN wake_status v ON v.id=e.id
 LEFT JOIN topics t ON t.id=e.topic_id AND t.state='active' WHERE e.id=$1`, id).Scan(&source, &label, &body, &choice, &stale, &topic, &paused)
	if err != nil {
		return err
	}
	if alarmKind(body) != "" && !paused {
		return s.tellAlarm(ctx, tx, id)
	}
	if paused || choice == "mute" || stale == "superseded" || stale == "inactive" {
		_, err = tx.Exec(ctx, "UPDATE connector_events SET state='failed',reason='unchecked',body='',finished_at=now() WHERE id=$1", id)
		return err
	}
	text, _, _ := strings.Cut(watchEvidence.Replace(body), "\nRelevance question: ")
	text = fromSource(source, label, "Not checked: "+excerpt(text))
	if _, err = tx.Exec(ctx, `UPDATE connector_events SET state='deferred',reason='unchecked',body='',finished_at=now(),historical=true,topic_id=$2,
 explanation='I couldn’t check this update, so I pass it on as it arrived.' WHERE id=$1`, id, topic); err != nil {
		return err
	}
	if err = recordNotice(ctx, tx, id, "event", "deferred", "unchecked", nil); err != nil {
		return err
	}
	now := s.schedule.now()
	release := s.schedule.nextMorning(now)
	return holdForBrief(ctx, tx, id, "event", topic, text, &release)
}

// The connector sets these classes for a sensor or system that just went off.
// Tamper, safety and problem sensors wait for a check like other updates.
const alarmClass = `Home Assistant class (smoke|gas|carbon_monoxide|moisture|alarm_control_panel|siren)\.$`

var alarmText = regexp.MustCompile(`to "(.+)"\. ` + alarmClass)

func alarmKind(body string) string {
	if m := alarmText.FindStringSubmatch(body); m != nil {
		return map[string]string{"smoke": "Smoke", "gas": "Gas", "carbon_monoxide": "Carbon monoxide", "moisture": "Water", "alarm_control_panel": "Alarm system", "siren": "Siren"}[m[2]]
	}
	return ""
}

func (j *Job) alarm() bool {
	return j.critical && len(j.events) == 1 && alarmKind(j.events[0].Text) != ""
}

// tellAlarm reports a fire, gas or water sensor, a siren or an alarm system
// without a model. Nobody judged the event, and the message says so. An event
// is reported once, and a device rings at most every 15 minutes.
func (s *Store) tellAlarm(ctx context.Context, tx pgx.Tx, id string) error {
	var source, label, body, main string
	var at time.Time
	var repeated, over, muted bool
	if err := tx.QueryRow(ctx, `SELECT e.connector,a.display_label,e.body,coalesce(e.observed_at,e.received_at),(SELECT id::text FROM topics WHERE is_chat),v.reason='superseded',p.choice='mute',
 EXISTS(SELECT FROM connector_events o WHERE o.id<>e.id AND o.connector=e.connector AND o.account=e.account AND o.resource_id<>'' AND o.resource_id=e.resource_id
  AND o.critical AND o.state='delivered' AND o.reason IN ('alarm','immediate_safety','irreversible_loss') AND o.finished_at>now()-interval '15 minutes')
 FROM connector_events e JOIN connector_accounts a ON a.id=e.connector JOIN wake_status v ON v.id=e.id JOIN wake_preferences p ON p.id=e.id WHERE e.id=$1`, id).Scan(&source, &label, &body, &at, &main, &over, &muted, &repeated); err != nil {
		return err
	}
	if repeated || muted {
		// A flapping sensor already has the owner's attention, also if a model
		// reported it. The owner can mute a device while its check runs.
		_, err := tx.Exec(ctx, "UPDATE connector_events SET state='silent',reason='replaced',body='',finished_at=now(),topic_id=$2 WHERE id=$1", id, main)
		return err
	}
	now, alert, reason, text := time.Now(), "urgent", "alarm", excerpt(body)
	if m := alarmText.FindStringSubmatch(body); m != nil {
		text = m[1]
	}
	text = alarmKind(body) + " at " + s.moment(at, now) + ": " + fromSource(source, label, text) + "\n\nI couldn’t check this and pass it on as it arrived. Please look for yourself."
	if over && now.Sub(at) > 15*time.Minute {
		// Home Assistant can report last night's alarm late. Do not wake anyone.
		alert, reason = "update", "alarm_late"
		text += " The sensor has reported a new state since."
	}
	message := newID()
	if _, err := appendMessage(ctx, tx, main, message, text, nil, nil); err != nil {
		return err
	}
	// The sensor can be quiet again before the owner looks. The alarm still happened.
	if _, err := tx.Exec(ctx, `UPDATE connector_events SET state='delivered',reason=$4,body='',finished_at=now(),notice_at=now(),historical=true,topic_id=$2,message_id=$3,
 explanation='An alarm, sent without a check because none was possible.' WHERE id=$1`, id, main, message, reason); err != nil {
		return err
	}
	if err := recordNotice(ctx, tx, id, "event", "delivered", reason, &message); err != nil {
		return err
	}
	return queueAlert(ctx, tx, message, alert)
}

// excerpt fits an observation into one line of a message.
func excerpt(text string) string {
	short := []rune(strings.Join(strings.Fields(readableEvent(text)), " "))
	if len(short) > 320 {
		short = append(short[:319], '…')
	}
	return string(short)
}

// An alarm never waits for the provider, nor for a check that takes too long.
// A result that arrives after this finds the event settled and changes nothing.
const waitingAlarm = ` FROM connector_events e WHERE e.critical AND e.state IN ('queued','running') AND e.body ~ '` + alarmClass + `' AND ` + keptEvent + ` AND NOT (SELECT paused FROM chat_automation)
 AND (` + sourceReady + ` OR coalesce(e.held_at,e.received_at)<now()-interval '1 minute') AND (e.received_at<now()-interval '90 seconds' OR e.state='queued' AND EXISTS(SELECT FROM model_outages o WHERE o.since IS NOT NULL AND o.scope IN ('','kite')))`

func (s *Store) tellAlarms(ctx context.Context) error {
	if !s.schedule.connectorChecks {
		return nil
	}
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+waitingAlarm+")").Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, "SELECT e.id::text"+waitingAlarm+" ORDER BY e.received_at,e.id LIMIT 20")
		if err != nil {
			return false, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, id := range ids {
			if err = s.tellAlarm(ctx, tx, id); err != nil {
				break
			}
		}
		return len(ids) > 0, err
	})
}

// followOutage tells the owner, marks what waits, and enforces the limits.
func (s *Store) followOutage(ctx context.Context) error {
	var open bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM model_outages WHERE since IS NOT NULL) OR EXISTS(SELECT FROM connector_events WHERE held_at IS NOT NULL AND (state='queued' OR reason='held_too_long'))").Scan(&open); err != nil {
		return err
	}
	if !open {
		s.Metrics.Waiting("", 0)
		return nil
	}
	var problem string
	var waiting int
	err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		changed, err := s.tellOutage(ctx, tx)
		if err != nil {
			return false, err
		}
		// While the owner paused Pip, updates expire after a day as before.
		if _, err = tx.Exec(ctx, `UPDATE connector_events e SET held_at=now() WHERE state='queued' AND held_at IS NULL AND `+keptEvent+`
 AND NOT (SELECT paused FROM chat_automation) AND NOT `+modelReady(eventRole)); err != nil {
			return false, err
		}
		for _, step := range []func(context.Context, pgx.Tx) (bool, error){s.passStale, s.dropHeld, s.tellDropped} {
			more, err := step(ctx, tx)
			if err != nil {
				return false, err
			}
			changed = changed || more
		}
		return changed, tx.QueryRow(ctx, `SELECT coalesce((SELECT problem FROM model_outages WHERE since IS NOT NULL ORDER BY scope LIMIT 1),''),
 (SELECT count(*) FROM connector_events WHERE state='queued' AND held_at IS NOT NULL)`).Scan(&problem, &waiting)
	})
	if err == nil {
		s.Metrics.Waiting(problem, waiting)
	}
	return err
}

// passStale ends the wait for a source that stays away. Polling can pause for
// an hour after failures, so two hours give it a fair chance. It also ends the
// wait of updates that a working plan refused three times.
func (s *Store) passStale(ctx context.Context, tx pgx.Tx) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT e.id::text FROM connector_events e WHERE e.state='queued' AND (e.failures>2 OR e.held_at<now()-interval '2 hours'
 AND `+modelReady(eventRole)+` AND NOT `+sourceReady+`) AND NOT (e.connector='homeassistant' AND EXISTS(SELECT FROM connector_accounts a WHERE `+homeNarrowed+`)) AND NOT (SELECT paused FROM chat_automation) ORDER BY e.received_at LIMIT 200`)
	if err != nil {
		return false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		if err == nil {
			err = s.passOn(ctx, tx, id)
		}
	}
	return len(ids) > 0, err
}

type outage struct {
	scope, problem, message, toldOf string
	since                           time.Time
	resets, told                    *time.Time
}

// tellOutage sends one notice about a total outage and one about missing
// models, whichever comes first. A second one follows only when the cause turns
// into something that waits for the owner.
func (s *Store) tellOutage(ctx context.Context, tx pgx.Tx) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT scope,problem,coalesce(message_id::text,''),told,since,resets_at,told_at FROM model_outages WHERE since IS NOT NULL AND (NOT trying OR refusals>0) AND NOT (SELECT paused FROM chat_automation) ORDER BY scope`)
	if err != nil {
		return false, err
	}
	open, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (o outage, err error) {
		return o, r.Scan(&o.scope, &o.problem, &o.message, &o.toldOf, &o.since, &o.resets, &o.told)
	})
	if err != nil {
		return false, err
	}
	now := time.Now()
	shared := ""
	for _, o := range open {
		if o.toldOf == string(turn.NoModel) {
			shared = max(shared, o.message)
		}
	}
	changed := false
	for _, o := range open {
		worse := o.message != "" && o.problem != o.toldOf && o.needsOwner()
		if !worse && (o.message != "" || now.Before(o.tellAt(now))) {
			continue
		}
		message, model := "", o.problem == string(turn.NoModel)
		if model {
			message = shared
		}
		if message == "" {
			var main string
			if err = tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
				return false, err
			}
			message = newID()
			if _, err = appendMessage(ctx, tx, main, message, s.outageNotice(o, now), nil, nil); err != nil {
				return false, err
			}
			if worse || !o.recent(now) {
				if err = queueAlert(ctx, tx, message, "update"); err != nil {
					return false, err
				}
			}
			if model {
				shared = message
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE model_outages SET message_id=$2,told=problem,told_at=now() WHERE scope=$1", o.scope, message); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// needsOwner is a problem that no waiting solves.
func (o outage) needsOwner() bool {
	switch turn.Problem(o.problem) {
	case turn.PlanLimit, turn.SignedOut, turn.NoModel, turn.Refused:
		return true
	}
	return false
}

// recent keeps a provider that comes and goes from alerting every time.
func (o outage) recent(now time.Time) bool { return o.told != nil && now.Sub(*o.told) < 6*time.Hour }

// tellAt skips short failures. What only the owner can fix is told at once.
func (o outage) tellAt(now time.Time) time.Time {
	if o.needsOwner() && !o.recent(now) {
		return o.since
	}
	if o.recent(now) {
		return o.since.Add(15 * time.Minute)
	}
	return o.since.Add(5 * time.Minute)
}

func (s *Store) outageNotice(o outage, now time.Time) string {
	since := s.moment(o.since, now)
	body := "I can’t think since " + since + ". "
	if o.scope != "" {
		body = "Part of my work has stopped since " + since + ". "
	}
	switch turn.Problem(o.problem) {
	case turn.PlanLimit:
		body += "A ChatGPT usage limit is reached, either your plan’s or the one you set for Waddleby."
		if o.resets != nil {
			body += " ChatGPT says it resets at " + s.moment(*o.resets, now) + "."
		} else {
			body += " ChatGPT doesn’t say when it resets, so I try again every hour."
		}
		body += " [Check your usage](https://chatgpt.com/settings/usage)"
	case turn.SignedOut:
		body += "ChatGPT no longer accepts my sign-in. Connect ChatGPT again in Settings."
	case turn.Refused:
		body += "ChatGPT refuses requests from this account. The plan, your workspace or your region may not allow them. Signing in again won’t help. Check your ChatGPT account."
	case turn.NoModel:
		body += "Your ChatGPT plan doesn’t offer the model or a setting I use for it. Check the model settings on your server."
	case turn.RateLimit:
		body += "ChatGPT is limiting how often I can ask."
	case turn.NoAgent:
		body += "My agent isn’t running. Check it on your server."
	default:
		body += "I can’t reach ChatGPT, or it isn’t answering."
	}
	return body + "\n\nNew updates wait until I can check them. Reminders and alarms from your home still reach you. I’ll tell you when it’s over."
}

// dropHeld enforces the age and the number of waiting updates. The oldest go
// first, and alarms and priority changes last.
func (s *Store) dropHeld(ctx context.Context, tx pgx.Tx) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE connector_events SET state='failed',finished_at=now(),body='',reason='held_too_long'
 WHERE state='queued' AND held_at IS NOT NULL AND (received_at<now()-`+keptHeld+` OR id IN (
  SELECT id FROM connector_events WHERE state='queued' AND held_at IS NOT NULL ORDER BY priority DESC,received_at DESC,id OFFSET $1))`, heldLimit)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	for range tag.RowsAffected() {
		s.Metrics.Count("event", "abandoned")
	}
	return true, nil
}

// tellDropped reports dropped updates. Usually the notice about the end does
// that. Otherwise they gather for an hour, or for a day while an outage lasts.
func (s *Store) tellDropped(ctx context.Context, tx pgx.Tx) (bool, error) {
	var due bool
	var main string
	if err := tx.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),EXISTS(SELECT FROM connector_events WHERE reason='held_too_long'
 AND finished_at<now()-CASE WHEN EXISTS(SELECT FROM model_outages WHERE message_id IS NOT NULL) THEN interval '1 day' ELSE interval '1 hour' END)`).Scan(&main, &due); err != nil || !due {
		return false, err
	}
	text, err := reportDropped(ctx, tx)
	if err == nil && text != "" {
		_, err = appendMessage(ctx, tx, main, newID(), text, nil, nil)
	}
	return true, err
}

// reportDropped says once how many updates were given up, and where to look.
func reportDropped(ctx context.Context, tx pgx.Tx) (string, error) {
	var first, last *time.Time
	rows, err := tx.Query(ctx, `WITH told AS (UPDATE connector_events SET reason='dropped' WHERE reason='held_too_long' RETURNING connector,account,received_at)
 SELECT t.connector,coalesce(max(a.display_label),''),count(*)::int,min(min(t.received_at)) OVER (),max(max(t.received_at)) OVER ()
 FROM told t LEFT JOIN connector_accounts a ON a.id=t.connector AND a.account=t.account GROUP BY t.connector ORDER BY 3 DESC,1`)
	if err != nil {
		return "", err
	}
	parts, err := countSources(rows, &first, &last)
	if err != nil || parts == "" {
		return "", err
	}
	return fmt.Sprintf("I had to drop updates that waited too long or were too many: %s. They arrived between %s and %s. Please look there yourself.", parts, first.Format("2 Jan"), last.Format("2 Jan")), nil
}

// countSources lists "12 from Gmail, 3 from GitHub". Every row starts with the
// connector, its label and a count.
func countSources(rows pgx.Rows, rest ...any) (string, error) {
	var source, label string
	var count int
	var parts []string
	_, err := pgx.ForEachRow(rows, append([]any{&source, &label, &count}, rest...), func() error {
		parts = append(parts, fmt.Sprintf("%d from %s", count, sourceName(source, label)))
		return nil
	})
	return strings.Join(parts, ", "), err
}

const lateItems = ` FROM brief_items b JOIN connector_events e ON e.id=b.source_id AND b.kind='event' JOIN connector_accounts a ON a.id=e.connector
 WHERE e.reason IN ('late','unchecked') AND b.release_at<=$1`

// gatherLate makes one short summary of what waited. It holds the first results
// back until the backlog is done, then keeps the most important and newest ones
// and counts the others.
func (s *Store) gatherLate(ctx context.Context, now time.Time) error {
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+lateItems+") AND NOT (SELECT paused FROM chat_automation)", now).Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE brief_items SET release_at=$2 WHERE source_id IN(SELECT b.source_id`+lateItems+` AND e.reason='late')
 AND EXISTS(SELECT FROM connector_events e WHERE e.held_at IS NOT NULL AND (e.state='running' OR e.state='queued' AND e.failures=0 AND `+modelReady(eventRole)+`))
 AND NOT EXISTS(SELECT`+lateItems+` AND e.reason='late' AND b.saved_at<now()-interval '6 hours')`, now, now.Add(latePause))
		if err != nil || tag.RowsAffected() > 0 {
			return false, err
		}
		rows, err := tx.Query(ctx, `SELECT b.area`+lateItems+` GROUP BY b.area HAVING count(*)>$2`, now, lateShown)
		if err != nil {
			return false, err
		}
		areas, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return false, err
		}
		for _, area := range areas {
			rows, err := tx.Query(ctx, `WITH rest AS (SELECT b.source_id AS id,e.connector,a.display_label AS label`+lateItems+` AND b.area=$2 ORDER BY b.important DESC,b.saved_at DESC,b.source_id OFFSET $3),
 gone AS (DELETE FROM brief_items WHERE source_id IN(SELECT id FROM rest)),
 noted AS (UPDATE notice_decisions SET released_at=now() WHERE source_id IN(SELECT id FROM rest)),
 done AS (UPDATE connector_events SET state='delivered',reason='summarized' WHERE id IN(SELECT id FROM rest))
 SELECT connector,max(label),count(*)::int FROM rest GROUP BY connector ORDER BY 3 DESC,1`, now, area, lateShown)
			if err != nil {
				return false, err
			}
			parts, err := countSources(rows)
			if err != nil {
				return false, err
			}
			// Not tied to one event, so it needs a kind that has no record of its own.
			if _, err = tx.Exec(ctx, `INSERT INTO brief_items(source_id,kind,topic_id,body,release_at,area) SELECT $1,'connection',id,$2,$3,$4 FROM topics WHERE is_chat`,
				newID(), "More updates that waited: "+parts+". Open them there if you need them.", now, area); err != nil {
				return false, err
			}
		}
		return len(areas) > 0, nil
	})
}
