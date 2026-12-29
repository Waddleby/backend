package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

// Only refusals before admission are repeatable. Timeouts, lost replies and
// unknown transport errors may already have incurred cost.
func refused(err error) bool {
	return errors.Is(err, turn.ErrBusy) || errors.Is(err, turn.ErrOverloaded)
}

// notRun covers every failure after which no answer can still arrive.
func notRun(err error) bool {
	_, blocked := turn.Trouble(err)
	return blocked || refused(err)
}

// The owner can authorize a one-off public question directly in project
// controls. Pausing, stopping or replacing the goal withdraws this binding.
const delegatedResearch = `rt.managed_research=s.id AND rt.managed_goal<>'' AND NOT rt.managed_paused`

// Target an exact failed run, not the schedule's latest result by name.
// The ordinary dispatcher retains the daily cap, pause and topic checks.
const retryableResearch = `s.kind='research' AND s.cadence='once' AND r.outcome='failed'
 AND s.due_at IS NULL AND NOT s.cancelled AND NOT s.superseded AND s.detail=r.detail
 AND rt.state='active' AND rt.in_workspace AND rt.limits_rev=r.limits_rev
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)
 AND NOT EXISTS(SELECT FROM task_plans WHERE schedule_id=s.id)
 AND NOT EXISTS(SELECT FROM scenario_checks WHERE schedule_id=s.id)
 AND (EXISTS(SELECT FROM chat_schedule_links WHERE schedule_id=s.id) OR (` + delegatedResearch + `))
 AND NOT EXISTS(SELECT FROM chat_schedule_runs newer WHERE newer.schedule_id=s.id AND newer.scheduled_for>r.scheduled_for)`

func (c WorkChange) retryResearch(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `UPDATE chat_schedules s SET due_at=greatest(clock_timestamp(),r.scheduled_for+interval '1 millisecond'),rev=s.rev+1
 FROM chat_schedule_runs r JOIN topics rt ON true WHERE r.id=$1 AND s.id=r.schedule_id AND rt.id=s.topic_id AND s.rev=$2 AND `+retryableResearch, c.Target, c.Rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

func (s *Store) checkpoint(ctx context.Context, j *Job, index int, report string) error {
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var key string
		if report != "" && len(report) <= 6000 {
			var err error
			key, err = content.Document.Put(ctx, tx, []byte(report))
			if err != nil {
				return false, err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_schedule_runs SET finished_parts=finished_parts+1,
 checkpoints=CASE WHEN $3::text='' THEN checkpoints ELSE checkpoints||jsonb_build_object($2::text,$3::text) END
 WHERE turn_id=$1 AND outcome='running' AND EXISTS(SELECT FROM chat_entries WHERE message_id=$1 AND state='running' AND claimed_at=$4)`, j.id, strconv.Itoa(index), key, j.lease)
		if err == nil && tag.RowsAffected() != 1 {
			return false, ErrWorkChanged
		}
		return err == nil, err
	})
}

// Reuse successful public subreports only for a fresh retry with unchanged
// constraints and brief. Never replay actions, merge instructions or grants.
func (j *Job) resumeParts(ctx context.Context, tx pgx.Tx, schedule string) error {
	if len(j.parts) == 0 || !j.independentResearch {
		return nil
	}
	var keys map[string]string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT r.checkpoints FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
 WHERE r.schedule_id=$1 AND r.turn_id<>$2 AND r.outcome='failed' AND r.limits_rev=$3 AND s.detail=r.detail
 AND s.cadence='once' AND r.started_at>now()-interval '1 hour' ORDER BY r.scheduled_for DESC LIMIT 1),'{}'::jsonb)`, schedule, j.id, j.limitsRev).Scan(&keys)
	if err != nil {
		return err
	}
	j.resumed = map[int]string{}
	for i := range j.parts {
		if key := keys[strconv.Itoa(i)]; key != "" {
			if b, e := content.Document.Read(key); e == nil {
				j.resumed[i] = string(b)
			}
		}
	}
	return nil
}

func (s *Store) noteRetry(ctx context.Context, j *Job) error {
	tag, err := s.db.Exec(ctx, `UPDATE chat_schedule_runs SET retries=retries+1 WHERE turn_id=$1 AND outcome='running'
 AND EXISTS(SELECT FROM chat_entries WHERE message_id=$1 AND claimed_at=$2 AND state='running') AND NOT (SELECT paused FROM chat_automation)`, j.id, j.lease)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Only jobs that require a connector grant need this preflight. Discovery
// consults local policy, performs no provider read and grants no new access.
var errMissingRead = errors.New("scheduled read unavailable")

func (s *Store) checkJobAccess(ctx context.Context, j *Job) error {
	if j.check == nil {
		return nil
	}
	if len(j.check.Routes) == 0 || s.Gateway == nil {
		return errMissingRead
	}
	raw, err := s.Gateway(ctx, turn.Scope{Scheduled: true, Topic: j.topic, Routes: j.check.Routes, Calendar: j.check.Calendar}, turn.ToolQuery{Action: "list_mcp_tools"})
	if err != nil {
		return err
	}
	var accounts []turn.ToolAccount
	if json.Unmarshal([]byte(raw.Text), &accounts) != nil {
		return errMissingRead
	}
	for _, a := range accounts {
		if j.check.Routes[a.ID] == "" || len(a.Read) == 0 {
			continue
		}
		if m := j.check.Meet; m != nil {
			if a.ID == m.Account && a.Service == "meet" && slices.Contains(a.Read, "read_meet_transcript") {
				return nil
			}
			continue
		}
		if j.check.Calendar == "" || a.Service == "drive" && slices.Contains(a.Read, "search_files") && slices.Contains(a.Read, "read_file_content") {
			return nil
		}
	}
	return errMissingRead
}
