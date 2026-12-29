package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

// A request for more context releases its slot, then gets a new lease.
// It does not run the optional prefilter or pay for routing twice.
func (s *Store) claimEvent(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, now time.Time, critical bool) (*Job, error) {
	return s.readBatch(ctx, tx, policy, now, critical, "")
}

// On recovery only the originally claimed members may participate. The
// caller compares their evidence digest before accepting a stored answer.
func (s *Store) readBatch(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, now time.Time, critical bool, replay string) (*Job, error) {
	var j Job
	j.asOf = now
	var input struct {
		DayMode    string            `json:"dayMode"`
		WorkEnds   string            `json:"workEnds,omitempty"`
		Areas      map[string]string `json:"areas,omitempty"`
		Critical   bool              `json:"critical,omitempty"`
		Sources    []string          `json:"sources,omitempty"`
		LocalTime  string            `json:"localTime"`
		QuietHours bool              `json:"quietHours"`
		Initiative string            `json:"initiative"`
		Updates    *sentUpdates      `json:"updatesToday,omitempty"`

		Source  string        `json:"source,omitempty"`
		Items   []wakeItem    `json:"items"`
		Workers []eventTarget `json:"workers,omitempty"`
		Topics  []struct {
			ID     string `json:"id"`
			Rev    int64  `json:"rev"`
			Name   string `json:"name"`
			Goal   string `json:"goal,omitempty"`
			Status string `json:"status,omitempty"`
		} `json:"topics"`
		Wishes *messageWishes `json:"wishes,omitempty"`
	}
	var first, source, account string
	var deeper bool
	var failures int
	err := tx.QueryRow(ctx, `SELECT e.id::text,connector,e.account,e.stage='investigate',e.failures,CASE WHEN e.state='running' THEN e.started_at ELSE now() END,(SELECT id::text FROM topics WHERE is_chat),
 (SELECT coalesce(jsonb_agg(t),'[]') FROM (SELECT id,work_rev AS rev,name,left(goal,160) AS goal,left(status_line,120) AS status FROM topics WHERE in_workspace AND state='active' ORDER BY pinned DESC,last_activity_at DESC LIMIT 12)t)
 FROM connector_events e JOIN wake_preferences pref USING(id) JOIN connector_accounts a ON e.connector=a.id AND e.account=a.account
 WHERE (($2='' AND e.state='queued') OR ($2<>'' AND e.id::text=$2 AND e.state='running')) AND (e.retry_at IS NULL OR e.retry_at<=now()) AND `+keptEvent+` AND NOT (SELECT paused FROM chat_automation)
 AND ($2<>'' OR `+modelReady(eventRole)+` AND `+sourceReady+`)
 AND e.critical=$1 AND e.triage NOT IN ('pending','checking')
 ORDER BY e.failures>0,e.priority DESC,(e.stage='investigate') DESC,(e.connector ~ '^homeassistant(_|$)' AND e.resource_id ~ '^(alarm_control_panel|alert|binary_sensor|cover|lock|siren|valve)\.') DESC,(e.triage='filter' AND e.triage_vote IN ('attention','urgent')) DESC,(pref.choice='helpful') DESC,e.received_at,e.id LIMIT 1`, critical, replay).Scan(&first, &source, &account, &deeper, &failures, &j.lease, &j.topic, &input.Topics)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	input.Critical = critical
	j.critical = critical
	if !critical {
		j.stage = turn.Route
		if deeper {
			j.stage = turn.Investigate
		}
	}
	// Pack waiting observations into one check. Routing can compare several
	// sources of one area. Every later stage reads and writes with the access
	// of a single account. Watch events have no resource and are checked one at
	// a time.
	limit := connector.BatchLimit
	if j.stage == turn.Route {
		limit = triage.BatchLimit
	}
	if failures > 0 && replay == "" {
		// One bad update must not take others with it again.
		limit = 1
	}
	rows, err := tx.Query(ctx, `SELECT e.connector,e.account,e.routine,coalesce(e.topic_id::text,''),e.sample,e.pattern,`+matchingRule+`,p.choice,e.id::text,e.body,e.resource_id,e.resource_version,e.conflicting_evidence,CASE WHEN e.resource_id<>'' THEN e.observed_at END,e.audience,e.earlier,e.held_at IS NOT NULL,CASE WHEN e.held_at IS NOT NULL AND e.received_at<$5::timestamptz-interval '30 minutes' THEN e.received_at END,
 coalesce(nullif(e.prior_state,''),(SELECT prev.body FROM connector_events prev WHERE prev.connector=e.connector AND prev.account=e.account AND prev.resource_id=e.resource_id
  AND prev.reason='triage_context' AND prev.body<>'' AND prev.received_at<e.received_at AND prev.received_at>now()-interval '24 hours'
  ORDER BY prev.received_at DESC LIMIT 1),'')
 FROM connector_events e JOIN wake_preferences p ON p.id=e.id
 JOIN connector_events first ON first.id=$1 AND ($4 OR first.connector=e.connector AND first.account=e.account) AND (first.stage='investigate')=(e.stage='investigate') AND first.conflicting_evidence=e.conflicting_evidence
 WHERE (($3 AND e.batch_id=first.id AND e.state='running') OR (NOT $3 AND e.state='queued')) AND (e.retry_at IS NULL OR e.retry_at<=now()) AND `+keptEvent+`
 AND ($3 OR e.id=first.id OR e.failures=0 AND `+sourceReady+`) AND EXISTS(SELECT FROM connector_accounts a WHERE a.id=e.connector AND a.account=e.account)
 AND e.triage NOT IN ('pending','checking') AND (e.id=first.id OR (NOT first.critical AND NOT e.critical AND first.resource_id<>'' AND e.resource_id<>''))
 ORDER BY (e.id=first.id) DESC,(e.connector=first.connector AND e.account=first.account) DESC,e.priority DESC,(p.choice='helpful') DESC,
   (e.cohort<>'' AND e.cohort=first.cohort) DESC,
   (e.trial IS NOT NULL AND e.trial=first.trial) DESC,e.received_at,e.observed_at,e.id LIMIT $2`, first, limit, replay != "", j.stage == turn.Route, now)
	if err != nil {
		return nil, err
	}
	j.events, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (wakeItem, error) {
		var item wakeItem
		err := r.Scan(&item.connector, &item.account, &item.Routine, &item.routineTopic, &item.sample, &item.pattern, &item.Rule, &item.Preference, &item.ID, &item.Text, &item.Resource, &item.version, &item.conflicting, &item.Observed, &item.Audience, &item.Earlier, &item.held, &item.late, &item.Previous)
		if item.pattern == "unusual" {
			item.Pattern = "unusual"
		}
		return item, err
	})
	if err != nil || len(j.events) == 0 {
		return nil, err
	}
	if replay == "" {
		if err = j.keepArea(ctx, tx); err != nil {
			return nil, err
		}
	}
	topicIDs := map[string]int64{}
	for _, t := range input.Topics {
		topicIDs[t.ID] = t.Rev
	}
	if err = j.eventLinks(ctx, tx, topicIDs); err != nil {
		return nil, err
	}
	if err = attachCommitments(ctx, tx, j.events); err != nil {
		return nil, err
	}
	if err = attachSignals(ctx, tx, j.events); err != nil {
		return nil, err
	}
	if j.stage == "" && source == "google" {
		if err = workspaceEvidence(ctx, tx, first, j.events, policy.zone); err != nil {
			return nil, err
		}
	}
	if j.stage == "" && (source == "github" || source == "notion" || source == "linear") {
		if err = linkEvidence(ctx, tx, source, j.events); err != nil {
			return nil, err
		}
	}
	// Limit encoded evidence too. Leave overflow queued and give just the
	// claimed rows their own batch ID so a busy retry cannot reset siblings.
	ids := make([]string, 0, len(j.events))
	size := 2
	for _, item := range j.events {
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		size += len(encoded) + 1
		if size > 14<<10 && len(ids) > 0 {
			break
		}
		ids = append(ids, item.ID)
	}
	j.id = ids[0]
	j.events = j.events[:len(ids)]
	input.Source = source
	if j.sources() != nil {
		input.Source = ""
		for i := range j.events {
			j.events[i].Source = j.events[i].connector
		}
	}
	input.Items = j.events
	if replay == "" {
		_, err = tx.Exec(ctx, `UPDATE connector_events SET state='running',retry_at=NULL,started_at=now(),stage=$3,counted=(id=$2),batch_id=$2,group_size=cardinality($1::uuid[]) WHERE id=ANY($1::uuid[]) AND state='queued'`, ids, j.id, j.stage)
		if err != nil {
			return nil, err
		}
	}
	if j.stage == turn.Route {
		// Name what a follow-up could check, never its contents.
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT source FROM investigation_resources WHERE fresh AND enabled ORDER BY source)`).Scan(&input.Sources); err != nil {
			return nil, err
		}
	}
	input.LocalTime = now.In(policy.zone).Format(time.RFC3339)
	input.QuietHours = policy.quiet(now)
	const timing = `SELECT initiative,a.rev,day_mode($1::text::timestamp),coalesce(work_end(a,$1::text::timestamp),''),
        (SELECT jsonb_object_agg(key,value->>'mode') FROM jsonb_each(a.areas))
        FROM chat_automation CROSS JOIN attention_settings a`
	if err := tx.QueryRow(ctx, timing, wall(now.In(policy.zone))).Scan(&input.Initiative, &j.attentionRev, &input.DayMode, &input.WorkEnds, &input.Areas); err != nil {
		return nil, err
	}
	var floor int64
	if err = tx.QueryRow(ctx, "SELECT version,context_floor FROM chat_memory WHERE chat_id=$1", j.topic).Scan(&j.memoryVersion, &floor); err != nil {
		return nil, err
	}
	if j.stage == turn.Investigate {
		j.investigation, err = newInvestigation(ctx, tx, &j, input.QuietHours)
		if err != nil {
			return nil, err
		}
		for _, a := range j.investigation.accounts {
			input.Sources = append(input.Sources, a.ID)
		}
	}
	j.event = true
	j.targets = map[string]int64{}
	for _, t := range input.Topics {
		j.targets[t.ID] = t.Rev
	}
	// Only an explicit routing label is visible to Wren. Neither
	// objectives, inherited facts, nor memory refs enter an event batch.
	if j.stage != "" && !critical {
		input.Workers, err = eventWorkers(ctx, tx, &j)
		if err != nil {
			return nil, err
		}
	}
	if input.Updates, err = policy.updatesToday(ctx, tx, now); err != nil {
		return nil, err
	}
	if input.Updates != nil && j.events[0].measured() {
		// Earlier notices repeat what a mail said.
		for i := range input.Updates.Recent {
			input.Updates.Recent[i].Text = ""
		}
	}
	if input.Wishes, err = j.wishesForNotice(ctx, tx); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(input, json.Deterministic(true))
	// The style of a notice matters less than anything it is based on.
	if len(raw) > 16<<10 && input.Wishes != nil {
		input.Wishes, j.wishRefs = nil, nil
		raw, err = json.Marshal(input, json.Deterministic(true))
	}
	if len(raw) > 16<<10 && input.Updates != nil {
		input.Updates.Recent = nil
		raw, err = json.Marshal(input, json.Deterministic(true))
	}
	if len(raw) > 16<<10 {
		input.Areas = nil
		raw, err = json.Marshal(input, json.Deterministic(true))
	}
	for err == nil && len(raw) > 16<<10 && len(input.Workers) > 0 {
		last := len(input.Workers) - 1
		delete(j.routes, input.Workers[last].ID)
		input.Workers = input.Workers[:last]
		raw, err = json.Marshal(input, json.Deterministic(true))
	}
	for err == nil && len(raw) > 16<<10 && len(input.Topics) > 0 {
		last := len(input.Topics) - 1
		delete(j.targets, input.Topics[last].ID)
		input.Topics = input.Topics[:last]
		raw, err = json.Marshal(input, json.Deterministic(true))
	}
	if err != nil {
		return nil, err
	}
	// A private worker can belong to Main Chat, which is no listed topic.
	var waiting, workers []string
	topics := []string{j.topic}
	for _, item := range j.events {
		for _, w := range item.Waiting {
			if !slices.Contains(waiting, w.ID) {
				waiting = append(waiting, w.ID)
			}
		}
	}
	for _, t := range input.Topics {
		topics = append(topics, t.ID)
	}
	for _, w := range input.Workers {
		workers = append(workers, w.ID)
	}
	j.names.add("item", ids...)
	j.names.add("topic", topics...)
	j.names.add("worker", workers...)
	j.names.add("outcome", waiting...)
	j.history = append(j.history, line{Author: "owner", Body: j.names.shorten(raw)})
	return &j, nil
}

// keepArea leaves events of another area queued for their own check. Mail from
// one part of the owner's life must not sit next to work from another. Events
// of the first account always stay together. A home device is never checked next
// to text that someone else can write, such as a mail or a sensor that shows a
// message. It could ask for a false alarm.
func (j *Job) keepArea(ctx context.Context, tx pgx.Tx) error {
	type place struct {
		area string
		none bool
	}
	find := func(item wakeItem) (p place, err error) {
		var shared string
		if err := tx.QueryRow(ctx, "SELECT coalesce((SELECT owner_context->>'area' FROM connector_accounts WHERE id=$1 AND account=$2),'')", item.connector, item.account).Scan(&shared); err != nil {
			return p, err
		}
		p.area, p.none, err = sourceArea(ctx, tx, item.connector, item.account, item, shared)
		return p, err
	}
	first := j.events[0]
	want, err := find(first)
	if err != nil {
		return err
	}
	kept := j.events[:0]
	for _, item := range j.events {
		if item.measured() != first.measured() {
			continue
		}
		if item.connector != first.connector || item.account != first.account {
			got, err := find(item)
			if err != nil {
				return err
			}
			if got != want {
				continue
			}
		}
		kept = append(kept, item)
	}
	j.events = kept
	return nil
}

// sources counts the events of each connector in a mixed batch.
func (j *Job) sources() map[string]int {
	counts := map[string]int{}
	for _, item := range j.events {
		counts[item.connector]++
	}
	if len(counts) < 2 {
		return nil
	}
	return counts
}

func (s *Store) processEvent(ctx context.Context, j *Job, run turn.Runner) {
	answer, err := run(ctx, turn.Request{History: j.history, Connector: true, Stage: j.stage}, nil, nil)
	var decisions map[string]decision
	busy := errors.Is(err, turn.ErrBusy)
	_, blocked := turn.Trouble(err)
	unknown := err != nil && !errors.Is(err, turn.ErrFailed) || lostOutcome(err)
	if err == nil && len(answer.Proposals) == 0 {
		decisions = j.classify(answer.Final)
		s.askSender(ctx, j, decisions)
	}
	cleanMetrics(&answer.Metrics)
	commit, stop := saveContext(ctx, 5*time.Second)
	defer stop()
	var outcome string
	err = s.connectorChange(commit, func(tx pgx.Tx) (bool, error) {
		var paused bool
		err := tx.QueryRow(commit, `SELECT (SELECT paused FROM chat_automation) FROM connector_events WHERE batch_id=$1 AND state='running' AND started_at=$2 AND started_at>now()-interval '3 minutes' LIMIT 1`, j.id, j.lease).Scan(&paused)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if busy {
			outcome = "retry"
			_, err = tx.Exec(commit, `UPDATE connector_events SET state='queued',started_at=NULL,
 busy_delay=least(30,greatest(2,busy_delay*2)),
 retry_at=now()+make_interval(secs=>least(30,greatest(2,busy_delay*2)))
 WHERE state='running' AND batch_id=$1 AND started_at=$2`, j.id, j.lease)
			return true, err
		}
		if blocked {
			outcome, err = s.holdEvents(commit, tx, j)
			return true, err
		}
		outcome, err = s.finishEvents(commit, tx, j, answer, decisions, paused, unknown)
		return true, err
	})
	if err != nil {
		s.Metrics.Warn("event", err)
	} else if outcome != "" {
		s.Metrics.Count("event", outcome)
	}
}

func (s *Store) finishEvents(commit context.Context, tx pgx.Tx, j *Job, answer turn.Answer, decisions map[string]decision, paused, unknown bool) (string, error) {
	// The owner may have disconnected an account of a mixed batch meanwhile.
	rows, err := tx.Query(commit, "SELECT id::text FROM connector_events WHERE batch_id=$1 AND state='running' AND started_at=$2", j.id, j.lease)
	if err != nil {
		return "", err
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	alone := len(j.events) == 1
	j.events = slices.DeleteFunc(j.events, func(item wakeItem) bool { return !slices.Contains(open, item.ID) })
	disposition := "committed"
	if len(decisions) == 0 {
		disposition = "discarded"
	}
	if !paused {
		var current bool
		if err := tx.QueryRow(commit, "SELECT m.version=$1 AND a.rev=$3 FROM chat_memory m CROSS JOIN attention_settings a WHERE m.chat_id=$2", j.memoryVersion, j.topic, j.attentionRev).Scan(&current); err != nil {
			return "", err
		}
		if err := j.checkReads(commit, tx); err != nil {
			if !errors.Is(err, errNewInput) {
				return "", err
			}
			current = false
		}
		if !current {
			if err := j.settle(commit, tx, "superseded"); err != nil {
				return "", err
			}
			_, err := tx.Exec(commit, `UPDATE connector_events SET state='queued',busy_delay=0,started_at=NULL WHERE state='running' AND batch_id=$1 AND started_at=$2`, j.id, j.lease)
			return "retry", err
		}
	}
	if err := j.settle(commit, tx, disposition); err != nil {
		return "", err
	}
	now := s.schedule.now()
	together, err := j.entry(commit, tx)
	if err != nil {
		return "", err
	}
	// Report one outcome per committed batch. A terminal failure takes
	// precedence over a retry, even if other items succeeded.
	outcome := "ok"
	for _, item := range j.events {
		// Retain successful siblings. Retry a malformed assessment independently.
		// After two retries, pass it on unchecked instead of spinning on bad data.
		// A check only reads and commits under its lease, so one whose outcome is
		// unknown may run again. It waits longer, because it may have been paid for.
		d, ok := decisions[item.ID]
		if item.Routine && ok {
			// A narrow assessment can only withhold or deliver a local alert
			// to this routine's conversation, never reroute or escalate it.
			switch d.Decision {
			case "silent", "background", "notify":
			default:
				ok = false
			}
			d = decision{ID: item.ID, Decision: d.Decision, Summary: d.Summary, Why: d.Why}
		}
		if !paused && together.has(item.ID) {
			if !together.disarmed && !together.overdue(now) {
				// Whoever came home still has time for the code. Look again then.
				if _, err := tx.Exec(commit, "UPDATE connector_events SET state='queued',busy_delay=0,started_at=NULL,retry_at=$2 WHERE id=$1 AND state='running'", item.ID, together.at.Add(entryDelay)); err != nil {
					return "", err
				}
				if outcome != "failed" {
					outcome = "retry"
				}
				continue
			}
			if d = together.alert(s, item.ID, d, now); d.Decision == "urgent" {
				ok = true
			}
		}
		if ok && !paused && j.alarm() && (d.Decision != "urgent" || d.Urgency != "immediate_safety" && d.Urgency != "irreversible_loss") {
			// Its state is the danger. The model only writes the text.
			text := strings.TrimSpace(d.Summary)
			if text == "" {
				text = alarmKind(item.Text) + ": " + excerpt(item.Text)
			}
			d = decision{ID: item.ID, Decision: "urgent", Urgency: "immediate_safety", Summary: text, Why: d.Why}
		}
		if !ok || !j.validDecision(item, d) {
			if unknown && !paused && j.alarm() {
				if err := s.tellAlarm(commit, tx, item.ID); err != nil {
					return "", err
				}
				continue
			}
			if unknown {
				// During an outage a lost answer says nothing about the update.
				tag, err := tx.Exec(commit, `UPDATE connector_events e SET state='queued',busy_delay=0,started_at=NULL,held_at=now(),retry_at=now()+interval '5 minutes'
 WHERE id=$1 AND state='running' AND NOT `+modelReady(eventRole), item.ID)
				if err != nil {
					return "", err
				}
				if tag.RowsAffected() > 0 {
					outcome = "retry"
					continue
				}
			}
			tag, err := tx.Exec(commit, `UPDATE connector_events e SET state='queued',busy_delay=0,started_at=NULL,failures=failures+1,
 retry_at=now()+CASE WHEN $2 AND failures=0 THEN interval '5 minutes' WHEN $2 THEN interval '1 hour'
  WHEN failures=0 THEN interval '5 seconds' ELSE interval '30 seconds' END
 WHERE id=$1 AND state='running' AND failures<2`, item.ID, unknown)
			if err != nil {
				return "", err
			}
			if tag.RowsAffected() > 0 {
				if outcome != "failed" {
					outcome = "retry"
				}
				continue
			}
			if err := s.passOn(commit, tx, item.ID); err != nil {
				return "", err
			}
			outcome = "failed"
			continue
		}
		var metrics any
		if item.ID == j.id {
			metrics = answer.Metrics
		}
		if d.Decision == "investigate" && !paused {
			tag, err := tx.Exec(commit, `UPDATE connector_events e SET stage='investigate',state='queued',reason='investigate',busy_delay=0,started_at=NULL,failures=0,conflicting_evidence=$2
			 FROM wake_preferences p, wake_status v WHERE p.id=e.id AND v.id=e.id AND e.id=$1 AND e.state='running' AND p.choice<>'mute' AND (v.reason='' OR $3 AND v.reason IN ('superseded','unverified'))`, item.ID, d.Challenge == "conflicting_records", item.measured())
			if err != nil {
				return "", err
			}
			if tag.RowsAffected() == 1 {
				if outcome == "ok" {
					outcome = "deferred"
				}
				continue
			}
		}
		if !paused && (!alone || item.known == nil) && s.needsSender(item, d) {
			again, err := checkSenderAgain(commit, tx, item, alone)
			if err != nil {
				return "", err
			}
			if again {
				if outcome != "failed" {
					outcome = "retry"
				}
				continue
			}
		}
		state, err := s.saveWake(commit, tx, j, item, d, paused, metrics)
		if err != nil {
			return "", err
		}
		if state == "failed" {
			outcome = "failed"
		}
	}
	return outcome, nil
}
