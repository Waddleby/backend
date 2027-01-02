package chat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
	_ "time/tzdata" // The chat image is built FROM scratch.

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/push"
)

// Business time drives planning and delivery. Provider leases, connection
// freshness and authorization deadlines always use elapsed real time.
func (p SchedulePolicy) now() time.Time {
	if p.clock != nil {
		return p.clock()
	}
	return time.Now()
}

type SchedulePolicy struct {
	clock      func() time.Time
	zone       *time.Location
	start, end int
	// The owner's own quiet hours replace the configured ones above.
	saved *atomic.Pointer[quietHours]
	// Off switches, never quotas. Concurrency, provider backoff and the
	// bounds on each schedule keep background work in check.
	scheduledAI, connectorChecks bool
	// The owner's own switches replace these two.
	options *atomic.Pointer[Options]
}

func NewSchedulePolicy(zone, hours string, scheduledAI, connectorChecks bool) (SchedulePolicy, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return SchedulePolicy{}, errors.New("invalid WADDLEBY_TIMEZONE")
	}
	from, to, _ := strings.Cut(hours, "-")
	q, err := parseQuietHours(from, to)
	if err != nil {
		return SchedulePolicy{}, errors.New("invalid quiet hours")
	}
	return SchedulePolicy{zone: loc, start: q.start, end: q.end,
		scheduledAI: scheduledAI, connectorChecks: connectorChecks}, nil
}

// quietHours holds minutes after midnight. Equal ends mean none.
type quietHours struct{ start, end int }

func parseQuietHours(from, to string) (quietHours, error) {
	a, e1 := time.Parse("15:04", from)
	b, e2 := time.Parse("15:04", to)
	return quietHours{a.Hour()*60 + a.Minute(), b.Hour()*60 + b.Minute()}, cmp.Or(e1, e2)
}

func (p SchedulePolicy) quietHours() quietHours {
	if p.saved != nil {
		if q := p.saved.Load(); q != nil {
			return *q
		}
	}
	return quietHours{p.start, p.end}
}

func (p SchedulePolicy) quiet(now time.Time) bool {
	q := p.quietHours()
	if q.start == q.end {
		return false
	}
	now = now.In(p.zone)
	m := now.Hour()*60 + now.Minute()
	if q.start > q.end {
		return m >= q.start || m < q.end
	}
	return m >= q.start && m < q.end
}

// showQuietHours fills in the configured hours if the owner chose none.
func (p SchedulePolicy) showQuietHours(a *Attention) {
	if a.QuietStart == "" {
		a.QuietStart = fmt.Sprintf("%02d:%02d", p.start/60, p.start%60)
		a.QuietEnd = fmt.Sprintf("%02d:%02d", p.end/60, p.end%60)
	}
}

// deviceQuiet applies the same hours where the device is, unless its owner
// turned them off there.
func (p SchedulePolicy) deviceQuiet(now time.Time, zone string, on bool) (time.Time, error) {
	if !on {
		return time.Time{}, nil
	}
	q := p.quietHours()
	return push.QuietUntil(now, zone, q.start, q.end)
}

// loadQuietHours picks up a change made by any process.
func (s *Store) loadQuietHours(ctx context.Context) error {
	var from, to *string
	if err := s.db.QueryRow(ctx, "SELECT quiet_start,quiet_end FROM attention_settings").Scan(&from, &to); err != nil {
		return err
	}
	if from == nil || to == nil {
		s.schedule.saved.Store(nil)
		return nil
	}
	q, err := parseQuietHours(*from, *to)
	if err == nil {
		s.schedule.saved.Store(&q)
	}
	return err
}

// FollowSettings keeps this process on the owner's quiet hours and switches until ctx ends.
func (s *Store) FollowSettings(ctx context.Context) {
	for ctx.Err() == nil {
		changed := s.Watch()
		if err := s.loadQuietHours(ctx); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("quiet hours", err)
		}
		if err := s.loadOptions(ctx); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("settings", err)
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-time.After(time.Minute):
		}
	}
}

// Recompute from the original wall clock. A missed week produces one run,
// and a DST transition must not permanently shift all subsequent mornings.
func nextOccurrence(anchor, now time.Time, cadence string, zone *time.Location) *time.Time {
	if cadence == "once" {
		return nil
	}
	a, n := anchor.In(zone), now.In(zone)
	offset, days := 0, 1
	if cadence == "weekly" {
		days = 7
		offset = (int(a.Weekday()) - int(n.Weekday()) + 7) % 7
	}
	// Step calendar dates independently of the zone. A midnight gap can
	// normalize a missing local time onto the preceding day.
	for ; ; offset += days {
		date := time.Date(n.Year(), n.Month(), n.Day()+offset, 0, 0, 0, 0, time.UTC)
		next := time.Date(date.Year(), date.Month(), date.Day(), a.Hour(), a.Minute(), a.Second(), 0, zone)
		if !next.After(n) || next.Year() != date.Year() || next.YearDay() != date.YearDay() {
			continue
		}
		// The anchor may be the first of two identical wall times.
		if next.Year() == a.Year() && next.YearDay() == a.YearDay() {
			continue
		}
		return &next
	}
}

type Schedule struct {
	SearchQueries []string   `json:"searchQueries,omitempty"`
	SourceLinks   []string   `json:"sourceLinks,omitempty"`
	VisitedSites  []string   `json:"visitedSites,omitempty"`
	RecordID      string     `json:"recordId,omitempty"`
	Managed       bool       `json:"managed,omitzero"`
	Parts         []string   `json:"parts,omitempty"`
	Finished      int        `json:"finishedParts,omitempty"`
	StopWhen      string     `json:"stopWhen,omitempty"`
	Expires       *time.Time `json:"expiresAt,omitempty"`
	Left          int        `json:"checksLeft"`
	ID            string     `json:"id"`
	Topic         string     `json:"topicId"`
	Kind          string     `json:"kind"`
	Detail        string     `json:"detail"`
	Cadence       string     `json:"cadence"`
	Zone          string     `json:"zone"`
	Due           *time.Time `json:"dueAt,omitempty"`
	Rev           int64      `json:"rev"`
	Running       bool       `json:"running"`
}

// A message carries its own summary even after a run leaves the recent activity window.
type ScheduleLink struct {
	SearchQueries []string  `json:"searchQueries,omitempty"`
	SourceLinks   []string  `json:"sourceLinks,omitempty"`
	VisitedSites  []string  `json:"visitedSites,omitempty"`
	ID            string    `json:"id"`
	Topic         string    `json:"topicId"`
	Kind          string    `json:"kind"`
	Cadence       string    `json:"cadence"`
	Detail        string    `json:"detail"`
	When          time.Time `json:"when"`
	Outcome       string    `json:"outcome"`
	Delivery      bool      `json:"delivery"`
}

const scheduleLinks = `(SELECT jsonb_agg(jsonb_build_object(
    'id',s.id,'topicId',s.topic_id,'kind',s.kind,'cadence',s.cadence,
    'detail',coalesce(l.detail,s.detail),'delivery',l.delivery,'visitedSites',r.visited_sites,'searchQueries',r.search_queries,'sourceLinks',r.source_links,
    'when',date_trunc('second',coalesce(l.scheduled_for,s.due_at,r.scheduled_for,s.anchor)),
    'outcome',CASE WHEN l.delivery THEN 'delivered' WHEN s.cancelled THEN 'cancelled'
        WHEN s.due_at IS NOT NULL THEN 'scheduled'
        ELSE (SELECT outcome FROM chat_schedule_runs WHERE schedule_id=s.id ORDER BY scheduled_for DESC LIMIT 1) END
    ) ORDER BY l.position)
    FROM (
        SELECT schedule_id,position,false AS delivery,NULL::text AS detail,NULL::timestamptz AS scheduled_for,NULL::uuid AS run_id
        FROM chat_schedule_links WHERE message_id=m.id
        UNION ALL
        SELECT schedule_id,0,true,detail,scheduled_for,id FROM chat_schedule_runs WHERE message_id=m.id
    ) l JOIN chat_schedules s ON s.id=l.schedule_id
    LEFT JOIN chat_schedule_runs r ON r.id=coalesce(l.run_id,
        (SELECT last.id FROM chat_schedule_runs last WHERE last.schedule_id=s.id AND s.kind='research' AND s.cadence='once'
         ORDER BY last.scheduled_for DESC LIMIT 1)))`

type ScheduleRun struct {
	Failure        string    `json:"failure,omitempty"`
	RetryRev       int64     `json:"retryRev,omitzero"`
	Retries        int       `json:"retries,omitzero"`
	CompletedParts int       `json:"completedParts,omitzero"`
	TotalParts     int       `json:"totalParts,omitzero"`
	Findings       string    `json:"findings,omitempty"`
	DocumentID     string    `json:"documentId,omitempty"`
	SearchQueries  []string  `json:"searchQueries,omitempty"`
	SourceLinks    []string  `json:"sourceLinks,omitempty"`
	VisitedSites   []string  `json:"visitedSites,omitempty"`
	ScheduleID     string    `json:"scheduleId"`
	Kind           string    `json:"kind"`
	Cadence        string    `json:"cadence"`
	ID             string    `json:"id"`
	Topic          string    `json:"topicId"`
	Detail         string    `json:"detail"`
	Outcome        string    `json:"outcome"`
	Started        time.Time `json:"startedAt"`
	Due            time.Time `json:"scheduledFor"`
}

const scheduleFields = `jsonb_build_object('recordId',(SELECT a.record_id FROM record_followups a JOIN project_records pr ON pr.id=a.record_id
 WHERE a.schedule_id=s.id AND pr.status='current' LIMIT 1),'managed',s.document_update OR s.project_review OR s.assistant_check IS NOT NULL OR EXISTS(SELECT FROM record_followups WHERE schedule_id=s.id) OR EXISTS(SELECT FROM scenario_checks WHERE schedule_id=s.id),'id',s.id,'topicId',s.topic_id,'kind',s.kind,'detail',s.detail,
 'cadence',s.cadence,'zone',s.zone,'dueAt',date_trunc('second',s.due_at),'rev',s.rev,
 'parts',s.research_parts,'finishedParts',coalesce((SELECT finished_parts FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running'),0),'stopWhen',s.stop_when,'expiresAt',date_trunc('second',s.expires_at),'checksLeft',s.checks_left,'running',EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running'))`
const activeSchedules = ` FROM chat_schedules s WHERE NOT s.cancelled AND s.kind<>'monitor' AND
 (s.due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running'))`

func (j *Job) applySchedule(ctx context.Context, tx pgx.Tx, p agenttools.Proposal, linked string, topicRevs map[string]int64) (string, error) {
	if j.task != "" || j.scheduled {
		return "", ErrWorkInvalid
	}
	if p.Tool == "update_schedule" || p.Tool == "cancel_schedule" {
		rev := j.scheduleRevs[p.Target]
		if rev == 0 {
			return "", ErrWorkInvalid
		}
		return p.Target, changeSchedule(ctx, tx, p.Tool, p.Target, rev, p.Detail, p.At)
	}
	topic := linked
	if p.Target != "" {
		if topicRevs[p.Target] == 0 {
			return "", ErrWorkInvalid
		}
		topic = p.Target
	}
	if err := activeRevision(ctx, tx, topic, topicRevs[topic]); err != nil {
		return "", err
	}
	now := time.Now()
	if p.Tool == "research_topic" {
		if j.noResearch || (j.main && topic == j.topic) {
			return "", ErrWorkInvalid
		}
		var allowed bool
		err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND EXISTS(SELECT FROM topics WHERE id=$1 AND in_workspace) FROM chat_automation`, topic).Scan(&allowed)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", ErrWorkChanged
		}
		p.At = "15s"
	}
	due, ok := agenttools.ScheduleTime(p.At, now)
	if p.Tool == "research_topic" && j.call != "" {
		due = now // The caller waits.
	}
	if !ok || due.Before(now.Add(-2*time.Minute)) {
		return "", ErrWorkInvalid
	}
	cadence := p.Cadence
	if cadence == "" {
		cadence = "once"
	}
	kind := map[string]string{"research_topic": "research", "schedule_reminder": "reminder", "schedule_followup": "followup", "schedule_recurring_task": "recurring"}[p.Tool]
	if kind == "" {
		return "", ErrWorkInvalid
	}
	var count int
	var duplicate *string
	err := tx.QueryRow(ctx, `SELECT count(*),min(s.id::text) FILTER (WHERE s.topic_id=$1 AND s.kind=$2 AND s.detail=$3
 AND s.cadence=$4 AND s.stop_when=$6 AND (s.due_at=$5 OR s.kind='research'))`+activeSchedules, topic, kind, p.Detail, cadence, due, p.StopWhen).Scan(&count, &duplicate)
	if err != nil {
		return "", err
	}
	if duplicate != nil {
		return *duplicate, nil
	}
	if count >= 24 {
		return "", ErrWorkBusy
	}
	var id string
	var expiry *time.Time
	var left int
	if p.StopWhen != "" {
		end := now.Add(7 * 24 * time.Hour)
		if j.noResearch || kind != "followup" || !due.Before(end) {
			return "", ErrWorkInvalid
		}
		var enabled bool
		err := tx.QueryRow(ctx, "SELECT initiative='Proactive' AND NOT paused AND NOT EXISTS(SELECT"+activeSchedules+" AND s.topic_id=$1 AND s.stop_when<>'') FROM chat_automation", topic).Scan(&enabled)
		if err != nil {
			return "", err
		}
		if !enabled {
			return "", ErrWorkBusy
		}
		expiry = &end
		left = 3
	}
	err = tx.QueryRow(ctx, `INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at,stop_when,expires_at,checks_left,research_parts)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,$6,$7,$8,$9,coalesce($10::text[],ARRAY[]::text[])) RETURNING id::text`, topic, kind, p.Detail, cadence, j.zone, due, p.StopWhen, expiry, left, p.Parts).Scan(&id)
	return id, err
}

func changeSchedule(ctx context.Context, tx pgx.Tx, action, id string, rev int64, detail, at string) error {
	var running *string
	var due, expires *time.Time
	err := tx.QueryRow(ctx, `SELECT s.due_at,s.expires_at,(SELECT turn_id::text FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running')
 FROM chat_schedules s WHERE s.id=$1 AND s.rev=$2 AND NOT cancelled AND s.kind<>'monitor'`, id, rev).Scan(&due, &expires, &running)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && running == nil && due == nil {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if action != "cancel_schedule" {
		var managed bool
		if err := tx.QueryRow(ctx, "SELECT assistant_check IS NOT NULL FROM chat_schedules WHERE id=$1", id).Scan(&managed); err != nil {
			return err
		}
		if managed {
			return ErrWorkInvalid
		}
	}
	if action == "cancel_schedule" {
		if detail != "" || at != "" {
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
		_, err = tx.Exec(ctx, "UPDATE chat_schedules SET cancelled=true,stopped_at=now(),due_at=NULL,rev=rev+1 WHERE id=$1", id)
		return err
	}
	var planned bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM task_plans WHERE schedule_id=$1) OR EXISTS(SELECT FROM scenario_checks WHERE schedule_id=$1) OR EXISTS(SELECT FROM record_followups WHERE schedule_id=$1) OR EXISTS(SELECT FROM chat_schedules WHERE id=$1 AND (document_update OR project_review))", id).Scan(&planned); err != nil {
		return err
	}
	if running != nil || planned {
		return ErrWorkBusy
	}
	if detail == "" && at == "" || detail != "" && !agenttools.Text(detail, 240) {
		return ErrWorkInvalid
	}
	var when *time.Time
	if at != "" {
		now := time.Now()
		t, ok := agenttools.ScheduleTime(at, now)
		if !ok || !t.After(now) || expires != nil && !t.Before(*expires) {
			return ErrWorkInvalid
		}
		when = &t
	}
	_, err = tx.Exec(ctx, `UPDATE chat_schedules SET research_parts=CASE WHEN $2='' OR $2=detail THEN research_parts ELSE '{}' END,detail=coalesce(nullif($2,''),detail),
 anchor=coalesce($3,anchor),due_at=coalesce($3,due_at),rev=rev+1 WHERE id=$1`, id, detail, when)
	return err
}

// A daytime background result belongs to the next brief, even if the
// worker restarts before quiet hours begin.
func (p SchedulePolicy) morningMinute() int {
	q := p.quietHours()
	if q.start == q.end {
		return 8 * 60
	}
	return q.end
}

func (p SchedulePolicy) nextMorning(now time.Time) time.Time {
	local := now.In(p.zone)
	minute := p.morningMinute()
	end := time.Date(local.Year(), local.Month(), local.Day(), minute/60, minute%60, 0, 0, p.zone)
	if !end.After(now) {
		end = end.AddDate(0, 0, 1)
	}
	return end
}
