package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type Prerequisite struct {
	ID  string `json:"id"`
	Rev int64  `json:"rev"`
}

type PlanEdit struct {
	Signal   *SignalRef     `json:"signal,omitempty"`
	Mode     string         `json:"mode"`
	Detail   string         `json:"detail,omitempty"`
	Deadline string         `json:"deadline,omitempty"`
	After    []Prerequisite `json:"after,omitempty"`
}

type TaskPlan struct {
	Signal       *PlanSignal `json:"signal,omitempty"`
	Mode         string      `json:"mode"`
	Detail       string      `json:"detail,omitempty"`
	Deadline     *time.Time  `json:"deadline,omitempty"`
	Schedule     string      `json:"scheduleId,omitempty"`
	Status       string      `json:"status"`
	Ready        bool        `json:"ready"`
	After        []string    `json:"after,omitempty"`
	Dependencies []struct {
		Prerequisite
		Topic string `json:"topicId"`
		Kind  string `json:"kind"`
		Title string `json:"title"`
		State string `json:"state"`
	} `json:"dependencies,omitempty"`
}

const planStatus = `CASE
 WHEN p.state IN ('done','cancelled') THEN p.state
 WHEN EXISTS(SELECT FROM task_plans x WHERE x.task_id=p.task_id AND x.review) THEN 'review'
 WHEN p.schedule_id IS NOT NULL AND (p.current_basis<>p.basis OR s.cancelled) THEN 'stopped'
 WHEN p.deadline<=now() THEN 'overdue'
 WHEN NOT p.ready THEN 'blocked'
 WHEN p.schedule_id IS NULL THEN 'ready'
 WHEN s.due_at IS NOT NULL THEN 'scheduled'
 ELSE coalesce((SELECT outcome FROM chat_schedule_runs WHERE schedule_id=s.id ORDER BY scheduled_for DESC LIMIT 1),'stopped') END`

const taskPlan = `(SELECT jsonb_build_object('mode',p.mode,'detail',p.detail,'deadline',date_trunc('second',p.deadline),
 'signal',p.signal,'dependencies',p.dependencies,'ready',p.ready,'scheduleId',p.schedule_id,'status',` + planStatus + `)
 FROM plan_readiness p LEFT JOIN chat_schedules s ON s.id=p.schedule_id WHERE p.task_id=t.id)`

// A topic sees only the prerequisite IDs and their progress. Never expose
// the other project's transcript, title or results to its public researcher.
const planHint = `(SELECT jsonb_build_object('mode',p.mode,'detail',p.detail,'ready',p.ready,'status',` + planStatus + `,
 'deadline',date_trunc('second',p.deadline),'event',p.signal-'title'-'id','after',p.requires,'scheduleId',p.schedule_id)
 FROM plan_readiness p LEFT JOIN chat_schedules s ON s.id=p.schedule_id WHERE p.task_id=t.id)`

func (c WorkChange) changePlan(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Title != "" || c.Answer != "" || c.Status != "" || c.At != "" || c.Cooldown != "" || c.Target == "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	var main bool
	err := tx.QueryRow(ctx, `SELECT w.is_chat FROM chat_tasks t JOIN topics w ON w.id=t.topic_id
 WHERE t.id=$1 AND t.rev=$2 AND t.state='open' AND t.codex_visible AND w.state='active' AND (w.is_chat OR w.in_workspace AND w.codex_visible)`, c.Target, c.Rev).Scan(&main)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Plan == nil && c.Action != "remove_plan" {
		return ErrWorkInvalid
	}
	if c.Plan != nil {
		p := c.Plan
		if len(p.After) > 12 || p.Mode != "manual" && p.Mode != "research" && p.Mode != "prepare" {
			return ErrWorkInvalid
		}
		if p.Mode == "manual" {
			if p.Detail != "" || len(p.After) == 0 && p.Signal == nil && p.Deadline == "" {
				return ErrWorkInvalid
			}
		} else if main || len(p.After) == 0 && p.Signal == nil || !agenttools.Text(p.Detail, 240) || p.Mode == "research" && !agenttools.PublicBrief(p.Detail) {
			return ErrWorkInvalid
		}
		var due *time.Time
		if p.Deadline != "" {
			now := time.Now()
			at, valid := agenttools.ScheduleTime(p.Deadline, now)
			if !valid || !at.After(now) {
				return ErrWorkInvalid
			}
			due = &at
		}
		ids := make([]string, 0, len(p.After))
		revs := make([]int64, 0, len(p.After))
		for _, ref := range p.After {
			if !ValidID(ref.ID) || ref.Rev < 1 || ref.ID == c.Target || slices.Contains(ids, ref.ID) {
				return ErrWorkInvalid
			}
			ids = append(ids, ref.ID)
			revs = append(revs, ref.Rev)
		}
		var valid, cycle bool
		err := tx.QueryRow(ctx, `WITH RECURSIVE ancestors(id) AS (
     SELECT unnest($1::uuid[]) UNION
     SELECT unnest(p.requires) FROM task_plans p JOIN ancestors a ON p.task_id=a.id
   ) SELECT (SELECT count(*) FROM plan_items i JOIN unnest($1::uuid[],$2::bigint[]) p(id,rev) USING(id,rev)
     JOIN topics t ON t.id=i.topic_id WHERE t.state='active' AND i.state<>'cancelled')=cardinality($1::uuid[]),
     EXISTS(SELECT FROM ancestors WHERE id=$3)`, ids, revs, c.Target).Scan(&valid, &cycle)
		if err != nil {
			return err
		}
		if cycle {
			return ErrWorkInvalid
		}
		if !valid {
			return ErrWorkChanged
		}
		if err = stopStep(ctx, tx, c.Target); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO task_plans(task_id,mode,detail,deadline,requires) VALUES($1,$2,$3,$4,$5)
      ON CONFLICT(task_id) DO UPDATE SET mode=excluded.mode,detail=excluded.detail,deadline=excluded.deadline,requires=excluded.requires,schedule_id=NULL,basis='',review=false`, c.Target, p.Mode, p.Detail, due, ids); err != nil {
			return err
		}
		if err = armSignal(ctx, tx, c.Target, p.Signal); err != nil {
			return err
		}
	} else {
		if err = stopStep(ctx, tx, c.Target); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "DELETE FROM task_plans WHERE task_id=$1", c.Target); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, "UPDATE chat_tasks SET rev=rev+1,updated_at=now() WHERE id=$1", c.Target)
	return err
}

func rememberTask(tasks map[string]string, title, id string) {
	if tasks == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(title))
	if _, duplicate := tasks[key]; duplicate {
		id = ""
	}
	tasks[key] = id
}

// Scope title references to this turn. Never guess between a task and a promise.
func (j *Job) planTasks(ctx context.Context, tx pgx.Tx, created map[string]string, taskRevs map[string]int64, policy SchedulePolicy, message string) error {
	if taskRevs == nil {
		taskRevs = map[string]int64{}
	}
	for _, id := range created {
		if id != "" {
			taskRevs[id] = 1
		}
	}
	get := func(ref string) string {
		if ValidID(ref) {
			return ref
		}
		return created[strings.ToLower(strings.TrimSpace(ref))]
	}
	for _, p := range j.proposals {
		if p.Tool != "plan_task" {
			continue
		}
		if !j.interactive || j.task != "" || j.event || j.scheduled || j.callback != "" || currentOnly(j.owner) {
			return ErrWorkInvalid
		}
		id := p.Target
		if id == "" {
			id = created[strings.ToLower(strings.TrimSpace(p.Title))]
		}
		if id == "" || taskRevs[id] == 0 {
			return ErrWorkInvalid
		}
		signal, err := j.resolveSignal(ctx, tx, p, message)
		if err != nil {
			return err
		}
		edit := PlanEdit{Mode: p.Step, Deadline: p.At, Detail: p.Detail, Signal: signal}
		if p.Step != "manual" {
			var enabled bool
			if err := tx.QueryRow(ctx, "SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation").Scan(&enabled); err != nil {
				return err
			}
			if !enabled || policy.scheduleLimit == 0 {
				return ErrWorkChanged
			}
		}
		for _, ref := range p.After {
			key := get(ref)
			rev := taskRevs[key]
			if !ValidID(ref) {
				var matches int
				var promise string
				if err := tx.QueryRow(ctx, `SELECT count(*),coalesce(min(id::text),'') FROM chat_commitments
				 WHERE origin=$1 AND lower(title)=lower($2) AND state='waiting'`, message, strings.TrimSpace(ref)).Scan(&matches, &promise); err != nil {
					return err
				}
				if matches > 0 {
					if _, collision := created[strings.ToLower(strings.TrimSpace(ref))]; collision || matches > 1 {
						return ErrWorkInvalid
					}
					key, rev = promise, 1
				}
			}
			if rev == 0 {
				rev = j.commitmentRevs[key]
				if rev > 0 && slices.ContainsFunc(j.proposals, func(c agenttools.Proposal) bool {
					return (c.Tool == "resolve_commitment" || c.Tool == "revise_commitment") && c.Target == key
				}) {
					rev++
				}
			}
			if rev == 0 {
				return ErrWorkInvalid
			}
			edit.After = append(edit.After, Prerequisite{ID: key, Rev: rev})
		}
		change := WorkChange{Action: "set_plan", Target: id, Rev: taskRevs[id], Plan: &edit}
		if err := change.changePlan(ctx, tx); err != nil {
			return err
		}
		taskRevs[id]++
	}
	return nil
}

// A plan owns at most one occurrence. Editing or deleting the plan withdraws
// pending, running and held work, including any matching brief item.
func stopStep(ctx context.Context, tx pgx.Tx, task string) error {
	var id string
	var rev int64
	var active bool
	err := tx.QueryRow(ctx, `SELECT s.id::text,s.rev,s.due_at IS NOT NULL OR EXISTS(
  SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.outcome='running')
  FROM task_plans p JOIN chat_schedules s ON s.id=p.schedule_id WHERE p.task_id=$1 AND NOT s.cancelled`, task).Scan(&id, &rev, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if active {
		return changeSchedule(ctx, tx, "cancel_schedule", id, rev, "", "")
	}
	_, err = tx.Exec(ctx, `WITH withdrawn AS (
    UPDATE chat_schedule_runs SET outcome='cancelled' WHERE schedule_id=$1 AND outcome='deferred' RETURNING id
   ), removed AS (DELETE FROM brief_items WHERE source_id IN(SELECT id FROM withdrawn))
   UPDATE chat_schedules SET cancelled=true,rev=rev+1 WHERE id=$1 AND EXISTS(SELECT FROM withdrawn)`, id)
	return err
}

const staleStep = `(p.state<>'open' OR NOT p.ready OR p.basis<>p.current_basis OR p.deadline<=now())`
const noStaleStep = `NOT EXISTS(SELECT FROM plan_readiness p WHERE p.schedule_id=s.id AND ` + staleStep + `)`

// After a task or prerequisite is corrected, old public work must never be
// published. Keep the cancelled link so a restart cannot silently re-arm it.
func withdrawStalePlans(ctx context.Context, tx pgx.Tx) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT p.task_id::text FROM plan_readiness p JOIN chat_schedules s ON s.id=p.schedule_id WHERE NOT s.cancelled AND `+staleStep+`
 AND (s.due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.outcome IN ('running','deferred')))`)
	if err != nil {
		return false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if err := stopStep(ctx, tx, id); err != nil {
			return false, err
		}
	}
	return len(ids) > 0, nil
}

const waitingSteps = ` FROM plan_readiness p JOIN topics t ON t.id=p.topic_id
 WHERE t.state='active' AND t.in_workspace AND t.codex_visible AND p.state='open' AND p.ready AND p.schedule_id IS NULL
 AND NOT EXISTS(SELECT FROM task_plans x WHERE x.task_id=p.task_id AND x.review)
 AND p.mode IN ('prepare','research') AND (p.deadline IS NULL OR p.deadline>$1)
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)
 AND NOT EXISTS(SELECT FROM chat_entries e WHERE e.conversation=t.id AND state IN ('running','queued'))
 AND NOT EXISTS(SELECT FROM chat_schedules c WHERE c.topic_id=t.id AND NOT c.cancelled AND
   (c.kind='research' OR EXISTS(SELECT FROM task_plans other WHERE other.schedule_id=c.id))
   AND (c.due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=c.id AND r.outcome IN ('running','deferred'))))`

// Activation and its schedule are one commit. The ordinary scheduler owns
// the budget, conversation lease, recovery, notice limits and delivery.
func (s *Store) advancePlans(ctx context.Context, now time.Time) error {
	var work bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM task_plans WHERE mode<>'manual')").Scan(&work); err != nil || !work {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		changed, err := withdrawStalePlans(ctx, tx)
		if err != nil || s.schedule.scheduleLimit == 0 {
			return changed, err
		}
		var room int
		if err := tx.QueryRow(ctx, "SELECT 24-count(*)"+activeSchedules).Scan(&room); err != nil || room <= 0 {
			return changed, err
		}
		rows, err := tx.Query(ctx, `SELECT task_id::text,topic_id::text,mode,detail,current_basis
 FROM (SELECT DISTINCT ON(p.topic_id) p.task_id,p.topic_id,p.mode,p.detail,p.current_basis,p.deadline,p.updated_at`+waitingSteps+`
 ORDER BY p.topic_id,p.deadline NULLS LAST,p.updated_at,p.task_id) ready ORDER BY deadline NULLS LAST,updated_at,task_id LIMIT $2`, now, room)
		if err != nil {
			return false, err
		}
		type step struct{ ID, Topic, Mode, Detail, Basis string }
		ready, err := pgx.CollectRows(rows, pgx.RowToStructByPos[step])
		if err != nil {
			return false, err
		}
		for _, v := range ready {
			kind := "followup"
			if v.Mode == "research" {
				kind = "research"
			}
			id := newID()
			_, err = tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
         VALUES($1,$2,$3,$4,'once',$5,$6,$6)`, id, v.Topic, kind, v.Detail, s.schedule.zone.String(), now.Add(15*time.Second))
			if err != nil {
				return false, err
			}
			if kind == "research" {
				if _, err = tx.Exec(ctx, `INSERT INTO research_editions(schedule_id,document_id,revision,task_id)
        SELECT $1,d.id,d.rev,$2 FROM research_editions h JOIN chat_documents d ON d.id=h.document_id
        WHERE h.task_id=$2 AND d.following AND h.revision=d.rev AND d.outdated
        ORDER BY d.updated_at DESC NULLS LAST,d.created_at DESC LIMIT 1`, id, v.ID); err != nil {
					return false, err
				}
			}
			if _, err = tx.Exec(ctx, "UPDATE task_plans SET schedule_id=$2,basis=$3 WHERE task_id=$1", v.ID, id, v.Basis); err != nil {
				return false, err
			}
		}
		return changed || len(ready) > 0, nil
	})
}

func completePlan(ctx context.Context, tx pgx.Tx, run, message string) error {
	_, err := tx.Exec(ctx, `UPDATE chat_tasks t SET state='done',result_id=$2,updated_at=now(),rev=t.rev+1
 FROM chat_schedule_runs r JOIN plan_readiness p ON p.schedule_id=r.schedule_id
 WHERE r.id=$1 AND p.task_id=t.id AND p.state='open' AND p.ready AND p.basis=p.current_basis`, run, message)
	return err
}
