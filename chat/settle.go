package chat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// An owner request may start this many further turns before Pip has to ask.
const taskTurns = 6

// logTask records one owner-visible line. Lines name what happened and never
// repeat a prompt, a tool argument or another conversation's text.
func logTask(ctx context.Context, tx pgx.Tx, task, kind, line, message string) error {
	_, err := tx.Exec(ctx, `INSERT INTO task_log(task_id,n,kind,line,message_id)
 SELECT $1,coalesce(max(n),0)+1,$2,left($3,240),NULLIF($4,'')::uuid FROM task_log WHERE task_id=$1`, task, kind, line, message)
	return err
}

// settlement is the state a finished run leaves its task in.
type settlement struct {
	state, outcome, line, notes string
	wake                        *time.Time
	resume                      bool
	kind                        string
}

type taskGoal struct {
	title, doneWhen, notes string
	left                   int
}

// settle decides what a run achieved. The model proposes an outcome. Without a
// proposal the reply is a result nobody checked, never proof of completion.
func (g taskGoal) settle(p *agenttools.Proposal, shown string, now time.Time) settlement {
	unchecked := settlement{state: "done", line: "Result ready", notes: g.notes, kind: "result"}
	if g.doneWhen != "" {
		unchecked.outcome = "unconfirmed"
	}
	if p == nil {
		return unchecked
	}
	out := settlement{line: p.Status, notes: cmp.Or(p.Detail, g.notes)}
	switch p.State {
	case "done":
		unchecked.line, unchecked.notes = out.line, out.notes
		// The proof only has to be visible to the owner. It does not make the claim true.
		if g.doneWhen != "" && len(strings.Fields(p.Reference)) > 1 && agenttools.Quotes(shown, p.Reference) {
			unchecked.outcome = "confirmed"
		}
		return unchecked
	case "wait":
		at, ok := agenttools.ScheduleTime(p.At, now)
		if ok && at.After(now) && g.left > 0 {
			out.state, out.wake, out.kind = "waiting", &at, "waiting"
			return out
		}
	case "continue":
		// Notes that did not change mean the next turn would repeat this one.
		if g.left > 0 && p.Detail != "" && p.Detail != g.notes {
			out.state, out.resume, out.kind = "waiting", true, "progress"
			return out
		}
	}
	out.state, out.outcome, out.kind = "failed", "blocked", "blocked"
	return out
}

// The caller has committed the reply and its actions under the clock lock.
func (j *Job) settleTask(ctx context.Context, tx pgx.Tx, message, body string, asked bool) error {
	var g taskGoal
	err := tx.QueryRow(ctx, "SELECT title,done_when,checkpoint,turns_left FROM chat_tasks WHERE id=$1 AND turn_id=$2", j.task, j.id).
		Scan(&g.title, &g.doneWhen, &g.notes, &g.left)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	var proposed *agenttools.Proposal
	var shown strings.Builder
	shown.WriteString(body)
	for i, p := range j.proposals {
		switch p.Tool {
		case "settle_task":
			proposed = &j.proposals[i]
		case "save_document":
			shown.WriteString("\n" + p.Detail)
		}
	}
	next := g.settle(proposed, shown.String(), time.Now())
	if slices.ContainsFunc(j.proposals, func(p agenttools.Proposal) bool { return p.Tool == "use_browser" }) {
		// Its report resumes the task, whatever else the run claimed.
		next = settlement{state: "waiting", line: "Checking a website", notes: next.notes, kind: "waiting"}
	}
	if asked {
		// The answer resumes the task, whatever else the run claimed.
		next = settlement{state: "waiting", line: "Waiting for your answer", notes: next.notes, kind: "asked"}
	}
	if _, err := tx.Exec(ctx, `UPDATE chat_tasks SET state=$2,outcome=$3,status=$4,checkpoint=$5,wake_at=$6,rev=rev+1,updated_at=now(),result_id=$7 WHERE id=$1`,
		j.task, next.state, next.outcome, next.line, next.notes, next.wake, message); err != nil {
		return err
	}
	if err := logTask(ctx, tx, j.task, next.kind, next.line, message); err != nil {
		return err
	}
	if next.resume {
		return continueTask(ctx, tx, newID(), j.task, "")
	}
	return nil
}

func (g taskGoal) request(why string) string {
	text := "Work on this task now and return the result here: " + g.title
	if why != "" || g.notes != "" {
		text = "Continue the task “" + g.title + "”."
	}
	if g.doneWhen != "" {
		text += "\nDone when: " + g.doneWhen
	}
	if g.notes != "" {
		text += "\nYour notes so far: " + g.notes
	}
	if why != "" {
		text += "\n" + why
	}
	return text
}

// continueTask spends one of the remaining turns. Queued work keeps the order,
// lease and steering of any other turn in its conversation.
func continueTask(ctx context.Context, tx pgx.Tx, id, task, why string) error {
	var topic string
	var g taskGoal
	err := tx.QueryRow(ctx, `UPDATE chat_tasks SET turns_left=turns_left-1 WHERE id=$1 AND state='waiting' AND turns_left>0
 RETURNING topic_id::text,title,done_when,checkpoint`, task).Scan(&topic, &g.title, &g.doneWhen, &g.notes)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err := activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	return startTask(ctx, tx, topic, id, task, g.request(why))
}

const dueTasks = ` FROM chat_tasks k JOIN topics t ON t.id=k.topic_id
 WHERE k.state='waiting' AND k.wake_at<=$1 AND t.state='active' AND (t.is_chat OR t.in_workspace)
 AND NOT (SELECT paused FROM chat_automation)`

// wakeTasks resumes one task whose own check is due. A stop that commits first
// leaves nothing to claim, because both hold the clock lock.
func (s *Store) wakeTasks(ctx context.Context, now time.Time) error {
	if !s.schedule.scheduledAI {
		return nil
	}
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT"+dueTasks+")", now).Scan(&due); err != nil || !due {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var task string
		err := tx.QueryRow(ctx, "SELECT k.id::text"+dueTasks+" ORDER BY k.wake_at,k.id LIMIT 1", now).Scan(&task)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, wakeTask(ctx, tx, newID(), task, "The check you planned is due.", "Looked again as planned")
	})
}

func wakeTask(ctx context.Context, tx pgx.Tx, id, task, why, line string) error {
	if err := logTask(ctx, tx, task, "woke", line, ""); err != nil {
		return err
	}
	return continueTask(ctx, tx, id, task, why)
}

// These owner commands need only the task and its revision.
func (c WorkChange) followTask(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	if c.Action == "accept_task" {
		tag, err := tx.Exec(ctx, "UPDATE chat_tasks SET accepted_at=now(),rev=rev+1 WHERE id=$1 AND rev=$2 AND state='done' AND accepted_at IS NULL", c.Target, c.Rev)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	// An owner who asks for a check gets the full number of turns again.
	tag, err := tx.Exec(ctx, "UPDATE chat_tasks SET turns_left=$3 WHERE id=$1 AND rev=$2 AND state='waiting' AND wake_at IS NOT NULL", c.Target, c.Rev, taskTurns)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return wakeTask(ctx, tx, c.CommandID, c.Target, "The owner asked you to check now.", "You asked to check now")
}

// A stopped follow-up waits again from now, never from a date that has passed.
func (c WorkChange) reopenCommitment(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_commitments c SET state='waiting',evidence='',evidence_id=NULL,notice_id=NULL,
 due_at=greatest(due_at,date_trunc('second',now())+interval '2 days'),revision=revision+1,updated_at=now()
 WHERE id=$1 AND revision=$2 AND state IN ('due','done','cancelled') AND EXISTS(SELECT FROM topics WHERE id=c.topic_id AND state='active')`, c.Target, c.Rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Only a routine the owner stopped can start again. It skips what it missed.
func (c WorkChange) resumeSchedule(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	var anchor time.Time
	var cadence, zone, topic string
	err := tx.QueryRow(ctx, `SELECT anchor,cadence,zone,topic_id::text FROM chat_schedules
 WHERE id=$1 AND rev=$2 AND cancelled AND stopped_at IS NOT NULL AND kind='recurring' AND NOT superseded`, c.Target, c.Rev).Scan(&anchor, &cadence, &zone, &topic)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if err := activeTopic(ctx, tx, topic); err != nil {
		return err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE chat_schedules SET cancelled=false,stopped_at=NULL,due_at=$2,rev=rev+1 WHERE id=$1",
		c.Target, nextOccurrence(anchor, time.Now(), cadence, loc))
	return err
}

// The owner stops a private check by its number, without seeing its report. For
// one that failed this closes it.
func (c WorkChange) stopWorker(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM agent_jobs WHERE id=$1 AND revision=$2 AND kind='worker' AND parent_id IS NULL
 AND review_part IS NULL AND state NOT IN ('done','cancelled')`, c.Target, c.Rev).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	return cancelTrees(ctx, tx, []string{id})
}
