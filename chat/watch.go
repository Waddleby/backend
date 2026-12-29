package chat

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func (j *Job) createWatch(ctx context.Context, tx pgx.Tx, mid string, p agenttools.Proposal) error {
	if !j.interactive || j.task != "" || j.scheduled || currentOnly(j.owner) || j.callback != "" {
		return ErrWorkInvalid
	}
	var account string
	for _, a := range j.connectors {
		if a.ID == "homeassistant" {
			account = a.User
		}
	}
	if account == "" {
		return ErrWorkChanged
	}
	var expires *time.Time
	if p.At != "" {
		now := time.Now()
		t, ok := agenttools.ScheduleTime(p.At, now)
		if !ok || !t.After(now) {
			return ErrWorkInvalid
		}
		expires = &t
	}
	ids := []string{}
	for _, expr := range p.Expressions(p.Conditions) {
		ids = append(ids, agenttools.WatchEntity(expr))
	}
	tag, err := tx.Exec(ctx, `INSERT INTO home_watches(account,topic_id,message_id,title,conditions,hold_seconds,cooldown,expires,routine)
 SELECT account,$2,$3,$4,$5,$6,$7,$8,$10 FROM connector_accounts c WHERE id='homeassistant' AND account=$1 AND seen_at>now()-interval '60 seconds'
 AND NOT EXISTS(SELECT FROM unnest($9::text[]) entity WHERE NOT c.resources @> jsonb_build_array(jsonb_build_object('id',entity)))
 AND (SELECT count(*) FROM home_watches WHERE expires IS NULL OR expires>now())<100`, account, j.topic, mid, p.Title, p.Conditions, agenttools.WatchDuration(p.Hold, 0), agenttools.WatchDuration(p.Cooldown, 3600), expires, ids, p.Routine)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

type watch struct {
	ID, Topic, Title     string
	Conditions           []string
	Hold, Cooldown       int
	Since, Checked, Last *time.Time
	Fired                bool
	Routine              agenttools.Routine
	Timers               routineTimers
	Event                *string
	current              *string
	zone                 *time.Location
	eligible             bool
}

func (w *watch) advance(now time.Time, states map[string]string) bool {
	if w.Routine.Configured() {
		return w.advanceRoutine(now, states)
	}
	if w.Checked == nil || now.Sub(*w.Checked) > 60*time.Second {
		w.Since = nil
	}
	w.Checked = &now
	for _, expr := range w.Conditions {
		state, ok := states[agenttools.WatchEntity(expr)]
		if !ok || !agenttools.Matches(expr, state) {
			w.Since = nil
			if ok && state != "unavailable" && state != "unknown" {
				w.Fired = false
			}
			return false
		}
	}
	if w.Since == nil {
		w.Since = &now
	}
	if w.Fired || now.Sub(*w.Since) < time.Duration(w.Hold)*time.Second || w.Last != nil && now.Sub(*w.Last) < time.Duration(w.Cooldown)*time.Second {
		return false
	}
	w.Last = &now
	w.Fired = true
	return true
}

func activeWatches(ctx context.Context, tx pgx.Tx, account string) ([]watch, error) {
	rows, err := tx.Query(ctx, `SELECT w.id::text,topic_id::text,title,conditions,hold_seconds,cooldown,since,checked,last_fire,fired,w.routine,w.timers,w.current_event::text
 FROM home_watches w JOIN topics t ON t.id=w.topic_id WHERE t.state='active' AND account=$1 AND NOT w.paused AND (expires IS NULL OR expires>now()) AND NOT (SELECT paused FROM chat_automation)`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[watch])
}

// follow adds the devices a watch needs. Only a simple watch lists its
// condition, because it alone can replace a separate check of a change.
func (w *watch) follow(watched map[string][]string) {
	for _, expr := range w.Routine.Expressions(w.Conditions) {
		key := agenttools.WatchEntity(expr)
		exprs := watched[key]
		if len(w.Conditions) == 1 && !w.Routine.Configured() {
			exprs = append(exprs, expr)
		}
		watched[key] = exprs
	}
}

// watched tells a new session what to look up before its first snapshot.
func (s *Store) watched(ctx context.Context, a connector.Account) (result connector.Result, err error) {
	result.Watched = map[string][]string{}
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		watches, err := activeWatches(ctx, tx, a.User)
		for _, w := range watches {
			w.follow(result.Watched)
		}
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT resource_id),'{}') FROM connector_events e
 WHERE connector=$1 AND account=$2 AND resource_id<>'' AND (state IN ('queued','running') OR EXISTS(SELECT FROM brief_items b WHERE b.source_id=e.id AND b.kind='event'))`, a.ID, a.User).Scan(&result.Waiting)
	})
	result.OK = err == nil
	return result, err
}

// The same clock lock covers the incoming snapshot, edge latch and publication.
func (s *Store) checkWatches(ctx context.Context, tx pgx.Tx, call connector.Call, result *connector.Result) (bool, error) {
	a := call.Account
	watches, err := activeWatches(ctx, tx, a.User)
	result.Watched = map[string][]string{}
	if err != nil || len(watches) == 0 {
		return false, err
	}
	states := map[string]string{}
	for _, r := range a.Resources {
		states[r.ID] = r.State
	}
	now := call.Captured
	if now.IsZero() {
		now = time.Now()
	}
	changed := false
	for _, w := range watches {
		w.zone = s.schedule.zone
		w.current = w.Event
		w.follow(result.Watched)
		var trigger bool
		var report string
		if len(w.Conditions) == 1 && agenttools.StaleAfter(w.Conditions[0]) > 0 {
			key := agenttools.WatchEntity(w.Conditions[0])
			at, checked := call.Reports[key]
			if !checked {
				continue
			}
			w.Routine.Match = "all" // use the existing retractable routine lifecycle
			trigger, report = w.reportGap(now, at, key)
		} else {
			trigger = w.observe(now, states, call.Edges, call.Gap != "", call.Covered)
		}
		id := ""
		if trigger {
			id = newID()
			if w.Routine.Configured() {
				w.current = &id
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE home_watches SET since=$2,checked=$3,last_fire=$4,fired=$5,timers=$6,current_event=$7 WHERE id=$1", w.ID, w.Since, *w.Checked, w.Last, w.Fired, w.Timers, w.current); err != nil {
			return false, err
		}
		if w.Event != nil && w.current != w.Event {
			if _, err := tx.Exec(ctx, "UPDATE connector_events SET state='silent',reason='superseded',body='',finished_at=now() WHERE id=$1 AND routine AND state='queued'", *w.Event); err != nil {
				return false, err
			}
			changed = true
		}
		if !trigger {
			continue
		}
		if report == "" {
			report = w.matchedText(states)
		}
		summary := w.Title + " · " + now.In(s.schedule.zone).Format("Mon 15:04") + "\n" + report
		if len(summary) > 2048 {
			summary = w.Title
		}
		if w.Routine.Assess != "" {
			// An opt-in check has no tool authority and only runs after a local match.
			evidence := "Matched local routine: " + summary + "\nRelevance question: " + w.Routine.Assess
			if len(evidence) > 8192 {
				return false, ErrWorkInvalid
			}
			if _, err = tx.Exec(ctx, `INSERT INTO connector_events(id,connector,account,remote_id,topic_id,body,watch_id,routine,triage,priority)
                VALUES($1,'homeassistant',$2,$3,$4,$5,$6,true,'priority',true)`, id, a.User, "watch:"+id, w.Topic, evidence, w.ID); err != nil {
				return false, err
			}
		} else {
			if _, err = tx.Exec(ctx, `INSERT INTO connector_events(id,connector,account,remote_id,body,state,started_at,counted,watch_id,routine,topic_id)
                VALUES($1,'homeassistant',$2,$3,'','running',now(),false,$4,$5,$6)`, id, a.User, "watch:"+id, w.ID, w.Routine.Configured(), w.Topic); err != nil {
				return false, err
			}
			if _, err = s.saveWake(ctx, tx, &Job{topic: w.Topic}, wakeItem{ID: id}, decision{Decision: "notify", Historical: !w.Routine.Configured(), Summary: summary}, false, nil); err != nil {
				return false, err
			}
		}
		changed = true
	}
	return changed, nil
}

// A successful identical reading still proves coverage. Missing timestamps
// describe a coverage problem, never a change in the device's physical state.
func (w *watch) reportGap(now, reported time.Time, id string) (bool, string) {
	if w.Checked != nil && !now.After(*w.Checked) {
		return false, ""
	}
	w.Checked = &now
	known := !reported.IsZero() && !reported.After(now)
	if known && now.Sub(reported) < agenttools.StaleAfter(w.Conditions[0]) {
		w.Fired = false
		w.current = nil
		return false, ""
	}
	if w.Fired || w.Last != nil && now.Sub(*w.Last) < time.Duration(w.Cooldown)*time.Second {
		return false, ""
	}
	w.Last = &now
	w.Fired = true
	if !known {
		return true, "Couldn’t verify when " + id + " last reported."
	}
	return true, id + " last reported " + reported.In(w.zone).Format("Mon 2 Jan, 15:04") + ". Coverage is incomplete."
}

// Reconstruct the watched values at each transition before applying the
// latest snapshot. A closure shorter than a poll still resets a ten-minute hold.
func (w *watch) observe(now time.Time, states map[string]string, edges []connector.WatchEdge, gap bool, covered time.Time) bool {
	recovered := !gap && !covered.IsZero() && w.Checked != nil && !w.Checked.Before(covered)
	if gap || w.Checked == nil || now.Sub(*w.Checked) > time.Minute && !recovered {
		w.Since = nil
		w.Timers = routineTimers{}
		w.current = nil
		return w.advance(now, states)
	}
	if !now.After(*w.Checked) {
		return false
	}
	// Snapshots normally arrive every few seconds, so a longer pause means lost
	// coverage. Recovered changes are complete. Also look right before each one,
	// when a condition may have held long enough.
	advance := w.advance
	if recovered {
		advance = func(at time.Time, states map[string]string) bool {
			if last := at.Add(-time.Second); w.Checked.Before(last) {
				w.Checked = &last
			}
			return w.advance(at, states)
		}
	}
	if len(edges) == 0 {
		return advance(now, states)
	}
	final := states
	states = maps.Clone(states)
	initial := *w.Checked
	// Home Assistant reports a person's departure and the derived home
	// count as separate events. Use this snapshot's final count for that
	// guard only. Never move a timed condition across the departure edge.
	useCount := strings.HasPrefix(w.Routine.Transition, "person.") && slices.Contains(w.Routine.Guards, "zone.home = 0") &&
		!slices.ContainsFunc(w.Conditions, func(x string) bool { return agenttools.WatchEntity(x) == "zone.home" })
	for _, e := range slices.Backward(edges) {
		if e.At.After(initial) && (!useCount || e.ID != "zone.home") {
			states[e.ID] = e.Before
		}
	}
	last := w.Last
	trigger := false
	for _, e := range edges {
		if !e.At.After(initial) || useCount && e.ID == "zone.home" {
			continue
		}
		if before := e.At.Add(-time.Millisecond); recovered && before.After(*w.Checked) && advance(before, states) {
			trigger = true
		}
		states[e.ID] = e.After
		if advance(e.At, states) {
			trigger = true
		}
	}
	fired := advance(now, final) || trigger
	if fired && w.Routine.Configured() && !w.eligible {
		// An intermediate match that never published did not start a cooldown.
		w.Last = last
		return false
	}
	return fired
}

func (c WorkChange) editWatch(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	sql := "DELETE FROM home_watches WHERE id=$1 AND rev=$2"
	args := []any{c.Target, c.Rev}
	switch c.Action {
	case "pause_watch", "resume_watch":
		sql = "UPDATE home_watches SET paused=$3,since=NULL,checked=NULL,timers='{}',current_event=NULL,fired=false,rev=rev+1 WHERE id=$1 AND rev=$2"
		args = append(args, c.Action == "pause_watch")
	case "edit_watch":
		p := agenttools.Proposal{Tool: "create_watch", Title: c.Title, Conditions: strings.Split(c.Answer, "\n"), Hold: c.Status, Cooldown: c.Cooldown, At: c.At}
		if c.Routine != nil {
			p.Routine = *c.Routine
		}
		if !p.Valid() {
			return ErrWorkInvalid
		}
		var expiry *time.Time
		if c.At != "" {
			t, ok := agenttools.ScheduleTime(c.At, time.Now())
			if !ok || !t.After(time.Now()) {
				return ErrWorkInvalid
			}
			expiry = &t
		}
		ids := []string{}
		for _, expr := range p.Expressions(p.Conditions) {
			ids = append(ids, agenttools.WatchEntity(expr))
		}
		sql = `UPDATE home_watches w SET title=$3,conditions=$4,hold_seconds=$5,cooldown=$6,expires=$7,routine=$9,rev=rev+1,
 last_fire=CASE WHEN (conditions,hold_seconds,routine) IS DISTINCT FROM ($4::text[],$5::int,$9::jsonb) THEN NULL ELSE last_fire END,
 since=NULL,checked=NULL,fired=false,current_event=NULL,timers='{}' WHERE id=$1 AND rev=$2 AND EXISTS(SELECT FROM connector_accounts c WHERE c.id='homeassistant' AND c.account=w.account AND NOT EXISTS(SELECT FROM unnest($8::text[]) entity WHERE NOT c.resources @> jsonb_build_array(jsonb_build_object('id',entity))))`
		args = append(args, c.Title, p.Conditions, agenttools.WatchDuration(c.Status, 0), agenttools.WatchDuration(c.Cooldown, 3600), expiry, ids, p.Routine)
	case "delete_watch":
	default:
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}
