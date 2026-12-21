package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// A monitor observes a public fact. The worker alone compares it with the
// owner's threshold and decides whether another check is warranted.
type WebMonitor struct {
	ID        string           `json:"id"`
	Topic     string           `json:"topicId"`
	Task      string           `json:"taskId,omitempty"`
	Title     string           `json:"title"`
	Detail    string           `json:"detail"`
	Compare   string           `json:"compare"`
	Unit      string           `json:"unit,omitempty"`
	Threshold string           `json:"threshold,omitempty"`
	Repeat    bool             `json:"repeat"`
	Status    string           `json:"status"`
	Reason    string           `json:"reason,omitempty"`
	Ends      time.Time        `json:"endsAt"`
	Due       *time.Time       `json:"dueAt,omitempty"`
	Last      *time.Time       `json:"checked,omitempty"`
	Value     string           `json:"value,omitempty"`
	Running   bool             `json:"running"`
	Rev       int64            `json:"rev"`
	History   []MonitorReading `json:"history,omitempty"`
}
type MonitorReading struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Value   string    `json:"value,omitempty"`
	Source  string    `json:"source,omitempty"`
	Summary string    `json:"summary,omitempty"`
	Reason  string    `json:"reason"`
	Matched bool      `json:"matched"`
}

const monitorFields = `jsonb_build_object('id',m.schedule_id,'topicId',m.topic_id,'taskId',m.task_id,'title',m.title,'detail',m.detail,
 'compare',m.comparison,'threshold',m.threshold,'unit',m.unit,'repeat',m.repeat_matches,'endsAt',date_trunc('second',m.ends_at),
 'status',m.status,'reason',m.reason,'rev',m.rev,'running',m.running,'dueAt',date_trunc('second',m.due_at),
 'checked',date_trunc('second',m.last_checked),'value',m.last_value)`

const visibleMonitors = `(SELECT jsonb_agg(` + monitorFields + `||jsonb_build_object('history',
 (SELECT jsonb_agg(jsonb_build_object('id',h.run_id,'at',date_trunc('second',h.observed_at),'value',h.value,'source',h.source,
 'summary',h.summary,'reason',h.reason,'matched',h.matched) ORDER BY h.observed_at DESC,h.run_id)
 FROM (SELECT * FROM monitor_readings WHERE schedule_id=m.schedule_id AND definition=m.definition ORDER BY observed_at DESC,run_id LIMIT 8) h))
 ORDER BY m.due_at NULLS LAST,m.started_at DESC,m.schedule_id) FROM current_monitors m
 WHERE m.status IN ('active','paused') OR m.schedule_id IN
 (SELECT schedule_id FROM topic_monitors WHERE status NOT IN ('active','paused') ORDER BY coalesce(last_checked,started_at) DESC LIMIT 40))`

// A delivery waiting for quiet hours or push must still match the
// current definition, latest observed value and active objective.
const currentMonitorAlert = `(` + recordAlertCurrent + ` AND (sc.kind<>'monitor' OR EXISTS(
 SELECT FROM topic_monitors m JOIN monitor_readings x ON x.schedule_id=m.schedule_id AND m.definition=x.definition
 WHERE m.schedule_id=sc.id AND x.run_id=r.id AND x.matched AND m.status IN ('active','met') AND m.ends_at>now()
 AND x.value=m.last_value AND ` + monitorOpen + ` AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation))))`

// Both the claim and commit check this gate. Completing a linked task does
// not have to wait for the periodic cleanup to prevent a late alert.
const monitorOpen = `(m.task_id IS NULL OR EXISTS(SELECT FROM chat_tasks t WHERE t.id=m.task_id AND t.topic_id=m.topic_id AND t.state NOT IN ('done','cancelled')))`

func (j *Job) createMonitor(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, destination string, revs map[string]int64) (string, error) {
	if !j.interactive || j.task != "" || j.scheduled || j.event || j.callback != "" || currentOnly(j.owner) || j.owner == "" || j.noResearch {
		return "", ErrWorkInvalid
	}
	if p.Target != "" {
		if revs[p.Target] == 0 {
			return "", ErrWorkInvalid
		}
		destination = p.Target
	}
	if j.main && destination == j.topic || !j.main && destination != j.topic {
		return "", ErrWorkInvalid
	}
	if err := activeRevision(ctx, tx, destination, revs[destination]); err != nil {
		return "", err
	}
	now := time.Now()
	end := now.AddDate(0, 0, 30).Truncate(time.Second)
	if p.At != "" {
		v, ok := agenttools.ScheduleTime(p.At, now)
		if !ok || !v.After(now.Add(15*time.Second)) {
			return "", ErrWorkInvalid
		}
		end = v
	}
	var task *string
	if p.TaskID != "" {
		if j.taskTargets[p.TaskID] == 0 {
			return "", ErrWorkInvalid
		}
		task = &p.TaskID
	}
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND EXISTS(SELECT FROM topics t WHERE t.id=$1 AND t.codex_visible AND t.in_workspace AND t.state='active')
 AND ($2::uuid IS NULL OR EXISTS(SELECT FROM chat_tasks WHERE id=$2 AND topic_id=$1 AND rev=$3 AND state='open' AND codex_visible)) FROM chat_automation`, destination, task, j.taskTargets[p.TaskID]).Scan(&valid); err != nil {
		return "", err
	}
	if !valid {
		return "", ErrWorkChanged
	}
	repeat := p.Frequency == "repeat" || p.Compare == "changed" && p.Frequency == ""
	var existing string
	err := tx.QueryRow(ctx, `SELECT m.schedule_id::text FROM current_monitors m WHERE m.status IN ('active','paused') AND m.topic_id=$1 AND
 (lower(m.title)=lower($2) OR (lower(m.detail)=lower($3) AND m.threshold=$4 AND m.comparison=$5 AND lower(m.unit)=lower($6)))`, destination, p.Title, p.Detail, p.Threshold, p.Compare, p.Unit).Scan(&existing)
	if err == nil {
		return "", ErrWorkBusy
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	id := newID()
	if _, err = tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
  VALUES($1,$2,'monitor',$3,'once',$4,$5,$5)`, id, destination, p.Detail, j.zone, now.Add(15*time.Second)); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO topic_monitors(schedule_id,topic_id,task_id,title,comparison,threshold,unit,repeat_matches,ends_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, destination, task, p.Title, p.Compare, p.Threshold, p.Unit, repeat, end)
	return id, err
}

func (j *Job) manageMonitor(ctx context.Context, tx pgx.Tx, p agenttools.Proposal) error {
	if !j.interactive || j.task != "" || j.scheduled || j.event || j.callback != "" || currentOnly(j.owner) || j.owner == "" {
		return ErrWorkInvalid
	}
	for _, m := range j.observedMonitors {
		if m.ID == p.Target && (j.main || m.Topic == j.topic) {
			return controlMonitor(ctx, tx, m.ID, m.Rev, p.State, "")
		}
	}
	return ErrWorkInvalid
}

func (c WorkChange) changeMonitor(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 || c.At != "" || c.Cooldown != "" || c.Answer != "" || c.Title != "" || c.Status != "" {
		return ErrWorkInvalid
	}
	return controlMonitor(ctx, tx, c.Target, c.Rev, strings.TrimSuffix(c.Action, "_monitor"), "")
}

func withdrawMonitor(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `WITH obsolete AS (
    UPDATE chat_schedule_runs SET outcome='cancelled' WHERE schedule_id=$1 AND outcome='deferred' RETURNING id
 ), removed AS(DELETE FROM brief_items WHERE source_id IN (SELECT id FROM obsolete))
 UPDATE notice_decisions SET outcome='withdrawn',reason='superseded' WHERE source_id IN(SELECT id FROM obsolete) AND released_at IS NULL`, id)
	return err
}

// Stop a claimed occurrence as part of the same revision change. A completed
// result cannot reactivate the monitor after a pause, edit or resolution.
func controlMonitor(ctx context.Context, tx pgx.Tx, id string, rev int64, action, brief string) error {
	var current string
	var running *string
	var available, open bool
	err := tx.QueryRow(ctx, `SELECT m.status,(SELECT turn_id::text FROM chat_schedule_runs WHERE schedule_id=$1 AND outcome='running'),
 (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation),m.ends_at>now() AND `+monitorOpen+`
 FROM current_monitors m JOIN topics t ON t.id=m.topic_id WHERE m.schedule_id=$1 AND m.rev=$2
 AND m.status IN ('active','paused') AND (t.state='active' OR $3 IN ('expired','resolved'))`, id, rev, action).Scan(&current, &running, &available, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	var due *time.Time
	var status string
	reason := action
	switch action {
	case "stop":
		status = "stopped"
	case "expired", "resolved":
		status = action
	case "pause":
		if current != "active" {
			return ErrWorkChanged
		}
		status = "paused"
	case "resume", "check":
		if !available || !open || running != nil || action == "resume" && current != "paused" || action == "check" && current != "active" {
			return ErrWorkChanged
		}
		status = "active"
		due = new(time.Now())
	case "replan":
		status = "stopped"
		if current == "active" && brief != "" && available && open {
			status = "active"
			due = new(time.Now().Add(15 * time.Second))
		}
		reason = "revised"
	default:
		return ErrWorkInvalid
	}
	if running != nil {
		if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET outcome='cancelled' WHERE turn_id=$1", *running); err != nil {
			return err
		}
		if err = transition(ctx, tx, *running, "running", "failed"); err != nil {
			return err
		}
	}
	if action != "check" && action != "resume" {
		if err = withdrawMonitor(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE topic_monitors SET status=$2,reason=$3,
 last_value=CASE WHEN $4 THEN '' ELSE last_value END, matched=CASE WHEN $4 THEN false ELSE matched END,
 definition=definition+CASE WHEN $4 THEN 1 ELSE 0 END,level=CASE WHEN $4 THEN 0 ELSE level END,last_checked=CASE WHEN $4 THEN NULL ELSE last_checked END
 WHERE schedule_id=$1`, id, status, reason, action == "replan"); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE chat_schedules SET due_at=$2,rev=rev+1,detail=coalesce(nullif($3,''),detail),
 cancelled=($4 NOT IN ('active','paused')) WHERE id=$1`, id, due, brief, status)
	return err
}

const finishedMonitors = ` FROM current_monitors m JOIN topics t ON t.id=m.topic_id
 WHERE m.status IN ('active','paused') AND (m.ends_at<=$1 OR (m.reason<>'decision' AND NOT ` + monitorOpen + `) OR t.state<>'active')`

func (s *Store) expireMonitors(ctx context.Context, now time.Time) error {
	var exists bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+finishedMonitors+")", now).Scan(&exists); err != nil || !exists {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, `SELECT m.schedule_id::text,m.rev,CASE WHEN m.ends_at<=$1 THEN 'expired' ELSE 'resolved' END`+finishedMonitors, now)
		if err != nil {
			return false, err
		}
		type expired struct {
			id     string
			rev    int64
			status string
		}
		items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (expired, error) {
			var x expired
			err := r.Scan(&x.id, &x.rev, &x.status)
			return x, err
		})
		if err != nil {
			return false, err
		}
		for _, m := range items {
			if err := controlMonitor(ctx, tx, m.id, m.rev, m.status, ""); err != nil {
				return false, err
			}
		}
		return len(items) > 0, nil
	})
}

func (j *Job) monitorHistory(ctx context.Context, tx pgx.Tx) error {
	if err := tx.QueryRow(ctx, `SELECT `+monitorFields+` FROM current_monitors m JOIN chat_schedule_runs r ON m.schedule_id=r.schedule_id
  WHERE r.turn_id=$1 AND m.topic_id=$2 AND r.outcome='running'`, j.id, j.topic).Scan(j.monitor); err != nil {
		return err
	}
	m := j.monitor
	zone, err := time.LoadLocation(j.zone)
	if err != nil {
		return err
	}
	// Do not send the old value or desired threshold to the observer.
	format := "Return the current comparable numeric amount in " + m.Unit + "."
	if m.Compare == "available" {
		format = "Return yes if available now and no if unavailable."
	}
	if m.Compare == "changed" {
		format = "Return the current exact value, in a consistent format."
	}
	j.history = []line{{Author: "owner", Body: fmt.Sprintf("Date %s. %s Public question: %s", j.asOf.In(zone).Format(time.DateOnly), format, m.Detail) + j.limits.publicScope()}}
	return nil
}

func (j *Job) checkMonitor(ctx context.Context, tx pgx.Tx) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM current_monitors m JOIN topics t ON t.id=m.topic_id
 WHERE m.schedule_id=$1 AND m.rev=$2 AND m.status='active' AND m.running AND t.state='active' AND m.ends_at>now() AND `+monitorOpen+`
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation))`, j.monitor.ID, j.monitor.Rev).Scan(&ok)
	if err == nil && !ok {
		return ErrWorkChanged
	}
	return err
}
