package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type RecordAlert struct {
	Kind   string     `json:"kind"`
	ID     string     `json:"scheduleId"`
	Cutoff time.Time  `json:"cutoff"`
	Status string     `json:"status"`
	Due    *time.Time `json:"due,omitempty"`
}

const recordAlerts = `(SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('kind',a.kind,'scheduleId',a.schedule_id,
 'cutoff',date_trunc('second',a.cutoff),'due',date_trunc('second',s.due_at),
 'status',CASE WHEN s.cancelled THEN 'cancelled' WHEN a.cutoff<=now() THEN 'expired'
  WHEN m.status IS NOT NULL THEN m.status WHEN s.due_at IS NOT NULL THEN 'scheduled'
  ELSE coalesce((SELECT outcome FROM chat_schedule_runs WHERE schedule_id=s.id ORDER BY started_at DESC LIMIT 1),'finished') END))
 ORDER BY a.cutoff,a.kind) FROM record_followups a JOIN chat_schedules s ON s.id=a.schedule_id
 LEFT JOIN topic_monitors m ON m.schedule_id=s.id WHERE a.record_id=r.id)`

// An alert must still belong to a current reading when it is actually
// delivered. The existing brief and push checks use sc as schedule alias.
const recordAlertCurrent = `(NOT EXISTS(SELECT FROM record_followups a WHERE a.schedule_id=sc.id)
 OR (NOT sc.cancelled AND EXISTS(SELECT FROM record_followups a
 JOIN project_records pr ON pr.id=a.record_id JOIN messages src ON src.id=pr.source_id
 WHERE a.schedule_id=sc.id AND a.cutoff>now() AND pr.status='current' AND src.erased_at IS NULL)))`

type alertBinding struct {
	Kind, ID  string
	Cutoff    time.Time
	Due       *time.Time
	Rev       int64
	Cancelled bool
}

func bindings(ctx context.Context, tx pgx.Tx, id string) ([]alertBinding, error) {
	if id == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT a.kind,s.id::text,a.cutoff,s.due_at,s.rev,s.cancelled FROM record_followups a
  JOIN chat_schedules s ON a.schedule_id=s.id WHERE a.record_id=$1 ORDER BY a.kind`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[alertBinding])
}

func (c recordChange) bind(ctx context.Context, tx pgx.Tx, kind, id string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO record_followups(record_id,kind,schedule_id,cutoff) VALUES($1,$2,$3,$4)`, c.ID, kind, id, at)
	return err
}

// Avoid implying a made-up exact cutoff. Day-only records get a reminder
// on an earlier local day. An explicit wall time uses the stated offset.
func deadlineWindow(d agenttools.Deadline, now time.Time, policy SchedulePolicy) (time.Time, time.Time) {
	zone := policy.zone
	if zone == nil {
		zone = time.UTC
	}
	cutoff, ok := agenttools.RecordTime(d.When, zone)
	if !ok || !cutoff.After(now) {
		return time.Time{}, time.Time{}
	}
	if d.Lead == "off" {
		return time.Time{}, cutoff
	}
	lead := 24 * time.Hour
	if d.Lead != "" {
		interval, err := time.ParseDuration(d.Lead)
		if err != nil || interval <= 0 {
			return time.Time{}, time.Time{}
		}
		lead = interval
	}
	local := cutoff.In(zone)
	due := local.Add(-lead)
	if len(d.When) == len(time.DateOnly) && lead%(24*time.Hour) == 0 {
		due = time.Date(local.Year(), local.Month(), local.Day()-int(lead/(24*time.Hour)), 9, 0, 0, 0, zone)
	}
	if policy.quiet(due) {
		start := time.Date(due.Year(), due.Month(), due.Day(), policy.start/60, policy.start%60, 0, 0, zone)
		if start.After(due) {
			start = start.AddDate(0, 0, -1)
		}
		due = start.Add(-15 * time.Minute)
	}
	if !due.After(now) {
		due = now.Add(30 * time.Second).Truncate(time.Second)
	}
	if !due.Before(cutoff) {
		return time.Time{}, cutoff
	}
	return due, cutoff
}

func deadlineName(kind string) string {
	switch kind {
	case "cancellation":
		return "Cancellation deadline"
	case "renewal":
		return "Renewal"
	case "payment":
		return "Payment due"
	case "check_in":
		return "Check-in"
	case "follow_up":
		return "Follow-up"
	default:
		return kind
	}
}

func (c *recordChange) followUp(ctx context.Context, tx pgx.Tx, prior recordChange, policy SchedulePolicy) error {
	now := time.Now()
	prev, err := bindings(ctx, tx, prior.ID)
	if err != nil {
		return err
	}
	next := c.Resolved
	var until time.Time
	var keep []string
	for _, d := range next.Deadlines {
		if d.Kind == "payment" && next.Total != "" && scaled(next.Paid) >= scaled(next.Total) {
			continue
		}
		due, cutoff := deadlineWindow(d, now, policy)
		if cutoff.IsZero() {
			continue
		}
		if d.Kind == "cancellation" {
			until = cutoff
		}
		if d.Lead == "off" {
			continue
		}
		unchanged := slices.Contains(prior.Resolved.Deadlines, d)
		if i := slices.IndexFunc(prev, func(a alertBinding) bool { return a.Kind == d.Kind && a.Cutoff.Equal(cutoff) }); i >= 0 && (unchanged || prev[i].Cancelled || prev[i].Due == nil) {
			if err := c.bind(ctx, tx, d.Kind, prev[i].ID, cutoff); err != nil {
				return err
			}
			keep = append(keep, prev[i].ID)
			continue
		}
		if due.IsZero() {
			continue
		}
		id := newID()
		detail := fmt.Sprintf("%s · %s · %s", deadlineName(d.Kind), next.Title, strings.Replace(d.When, "T", " ", 1))
		if _, err := tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
   VALUES($1,$2,'reminder',$3,'once',$4,$5,$5)`, id, c.Topic, detail, policy.zone.String(), due); err != nil {
			return err
		}
		if err := c.bind(ctx, tx, d.Kind, id, cutoff); err != nil {
			return err
		}
		c.Effects.Changes = append(c.Effects.Changes, "Scheduled a reminder for "+strings.ToLower(deadlineName(d.Kind))+".")
	}
	for _, a := range prev {
		if slices.Contains(keep, a.ID) || a.Cancelled {
			continue
		}
		if a.Kind == "alternative" && until.Equal(a.Cutoff) && prior.Resolved.Total == next.Total &&
			prior.Resolved.Start == next.Start && prior.Resolved.End == next.End && prior.Resolved.Currency == next.Currency {
			if err := c.bind(ctx, tx, a.Kind, a.ID, until); err != nil {
				return err
			}
			until = time.Time{}
			continue
		}
		if err := c.retire(ctx, tx, a); err != nil {
			return err
		}
	}
	if until.After(now) && c.Effects.PublicSource != "" && policy.scheduleLimit > 0 {
		// The model can point at an earlier search, never supply public text
		// derived from a receipt. Check the exact topic, revision and success.
		var brief string
		err := tx.QueryRow(ctx, `SELECT detail FROM project_work WHERE id=$1 AND topic_id=$2
   AND kind='research' AND state='delivered' AND version=$3`, c.Effects.PublicSource, c.Topic, c.Effects.SourceVersion).Scan(&brief)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && agenttools.PublicBrief(brief) {
			if err := c.startWatch(ctx, tx, brief, until, policy); err != nil && !errors.Is(err, ErrWorkBusy) {
				return err
			}
		}
	}
	return nil
}

func (c *recordChange) retire(ctx context.Context, tx pgx.Tx, a alertBinding) error {
	if a.Cancelled {
		return nil
	}
	if a.Kind == "alternative" {
		if err := controlMonitor(ctx, tx, a.ID, a.Rev, "resolved", ""); err != nil {
			return err
		}
	} else {
		if err := withdrawMonitor(ctx, tx, a.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE chat_schedules SET cancelled=true,due_at=NULL,rev=rev+1 WHERE id=$1`, a.ID); err != nil {
			return err
		}
	}
	if a.Due != nil {
		c.Effects.Retired = append(c.Effects.Retired, a)
		c.Effects.Changes = append(c.Effects.Changes, "Stopped the previous "+strings.ReplaceAll(a.Kind, "_", " ")+" check.")
	}
	return nil
}

func (c *recordChange) startWatch(ctx context.Context, tx pgx.Tx, brief string, until time.Time, p SchedulePolicy) error {
	next := c.Resolved
	if !agenttools.PublicBrief(brief) || scaled(next.Total) <= 0 || next.State == "cancelled" || next.State == "noted" || next.Refunded != "" ||
		p.scheduleLimit == 0 || !until.After(time.Now().Add(15*time.Second)) {
		return ErrWorkBusy
	}
	var available bool
	err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet'
 AND NOT EXISTS(SELECT FROM record_followups WHERE record_id=$1 AND kind='alternative')
 AND NOT EXISTS(SELECT FROM current_monitors WHERE topic_id=$2 AND lower(detail)=lower($3) AND status IN ('active','paused'))
 FROM chat_automation`, c.ID, c.Topic, brief).Scan(&available)
	if err != nil {
		return err
	}
	if !available {
		return ErrWorkBusy
	}
	id := newID()
	if _, err = tx.Exec(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
 VALUES($1,$2,'monitor',$3,'once',$4,now()+interval '15 seconds',now()+interval '15 seconds')`, id, c.Topic, brief, p.zone.String()); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO topic_monitors(schedule_id,topic_id,title,comparison,threshold,unit,repeat_matches,ends_at)
 VALUES($1,$2,$3,'below',$4,$5,true,$6)`, id, c.Topic, fmt.Sprintf("Lower price · %.68s · %s", next.Title, c.ID[:6]), next.Total, next.Currency, until); err != nil {
		return err
	}
	if err := c.bind(ctx, tx, "alternative", id, until); err != nil {
		return err
	}
	c.Effects.Changes = append(c.Effects.Changes, "Watching for a lower total until the cancellation deadline.")
	return nil
}

// A new brief is explicit owner input. The model has no work command
// that can turn arbitrary text from a private source into a web request.
func (cmd WorkChange) watchRecord(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if cmd.fromProposal || cmd.Target == "" || cmd.Rev <= 0 || cmd.At != "" || cmd.Cooldown != "" || cmd.Answer != "" ||
		cmd.Restore != 0 || cmd.Booking != nil || cmd.Status != "" || !agenttools.PublicBrief(cmd.Title) {
		return ErrWorkInvalid
	}
	c, err := readChange(ctx, tx, cmd.Target)
	if err != nil {
		return err
	}
	if c.Rev != cmd.Rev || c.Status != "current" {
		return ErrWorkChanged
	}
	if err := activeTopic(ctx, tx, c.Topic); err != nil {
		return err
	}
	var until time.Time
	if err := tx.QueryRow(ctx, `SELECT cutoff FROM record_followups WHERE record_id=$1 AND kind='cancellation'`, c.ID).Scan(&until); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWorkChanged
		}
		return err
	}
	if err := c.startWatch(ctx, tx, cmd.Title, until, policy); err != nil {
		return err
	}
	return c.persist(ctx, tx)
}
