package chat

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Activity is an owner-only projection. No prompt, response, tool arguments,
// draft text, or provider error is copied into the activity log.
type Activity struct {
	Routing         StageStats         `json:"routing"`
	Investigations  StageStats         `json:"investigations"`
	Findings        int                `json:"findings"`
	Comparison      *BookingComparison `json:"comparison,omitempty"`
	Calls           Calls              `json:"calls"`
	Sources         []SourceHealth     `json:"sources"`
	Received        int                `json:"receivedEvents"`
	ScreenedOut     int                `json:"screenedOut"`
	Direct          int                `json:"directEvents"`
	TriageTokens    int64              `json:"triageTokens"`
	Items           []ActivityItem     `json:"items"`
	TimeZone        string             `json:"timeZone"`
	Day             string             `json:"day"`
	WaitingInputs   int                `json:"waitingInputs"`
	ScheduleRuns    int                `json:"scheduleRuns"`
	ScheduledAI     bool               `json:"scheduledAI"`
	ConnectorChecks bool               `json:"connectorChecks"`
	ConnectorRuns   int                `json:"connectorRuns"`
	BackgroundRuns  int                `json:"backgroundRuns"`
	UpdatesUsed     int                `json:"updatesUsed"`
	PendingWakes    int                `json:"pendingWakes"`
	Quiet           bool               `json:"quiet"`
	Tokens          int64              `json:"tokens"`
	Reported        int                `json:"reported"`
}

// Calls keeps work submitted, classified, and sent independently countable.
// A refusal is not an unmetered generation, nor is an APNs acceptance a read.
type Calls struct {
	Attempts     int `json:"attempts"`
	Returned     int `json:"returned"`
	Failed       int `json:"failed"`
	Uncertain    int `json:"uncertain"`
	Retries      int `json:"retries"`
	Busy         int `json:"busy"`
	Unknown      int `json:"unknownUsage"`
	Recovered    int `json:"recovered"`
	Screenings   int `json:"screenings"`
	Notices      int `json:"notices"`
	PushAttempts int `json:"pushAttempts"`
	Accepted     int `json:"accepted"`
}

// StageStats covers today's model requests, excluding admission refusals.
// Tokens are provider-reported only. Timing includes the return trip.
type StageStats struct {
	Attempts int    `json:"attempts"`
	Reported int    `json:"reported"`
	Tokens   int64  `json:"tokens"`
	Reads    int    `json:"reads"`
	MedianMS *int64 `json:"medianMs,omitempty"`
}

// BookingComparison counts only the current shadow pairs on the connected
// account. Unpaired or unprocessed records are not evidence of a missed alert.
type BookingComparison struct {
	Both       int `json:"both"`
	OnlyRule   int `json:"onlyRule"`
	OnlyModel  int `json:"onlyModel"`
	Unassessed int `json:"unassessed"`
}

type SourceHealth struct {
	Source    string     `json:"source"`
	Connected bool       `json:"connected"`
	ReadAt    *time.Time `json:"readAt,omitempty"`
	Status    string     `json:"status"`
	Pending   int        `json:"pending"`
	Filtered  int        `json:"filtered"`
	Gaps      int64      `json:"gaps"`
	LastGap   string     `json:"lastGap,omitempty"`
	GapAt     *time.Time `json:"gapAt,omitempty"`
}

type ActivityItem struct {
	ID       string      `json:"id"`
	Topic    string      `json:"topicId"`
	Kind     string      `json:"kind"`
	State    string      `json:"state"`
	Started  time.Time   `json:"startedAt"`
	Duration *int64      `json:"durationMs,omitempty"`
	Details  *RunDetails `json:"details,omitempty"`
}

type RunDetails struct {
	RetryAt         *time.Time          `json:"retryAt,omitempty"`
	Stage           turn.ConnectorStage `json:"stage,omitempty"`
	Finding         string              `json:"finding,omitempty"`
	Revision        int64               `json:"revision,omitzero"`
	EvidenceSources []string            `json:"evidenceSources,omitempty"`
	EvidenceCount   int                 `json:"evidenceCount,omitzero"`
	GroupSize       int                 `json:"groupSize,omitempty"`
	Critical        bool                `json:"critical,omitempty"`
	Triage          string              `json:"triage,omitempty"`
	TriageVote      string              `json:"triageVote,omitempty"`
	TriageTokens    int                 `json:"triageTokens,omitempty"`
	Priority        bool                `json:"priority,omitempty"`
	Resource        string              `json:"resource,omitempty"`
	turn.Metrics
	Task        string   `json:"taskId,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Actions     []string `json:"actions,omitempty"`
	Interactive bool     `json:"interactive"`
	Updates     int      `json:"updates,omitzero"`
}

func (j *Job) recordActivity(ctx context.Context, tx pgx.Tx, completed bool) error {
	disposition := "discarded"
	if completed {
		disposition = "committed"
	} else if j.task != "" {
		if err := logTask(ctx, tx, j.task, "failed", "The run ended without a result", ""); err != nil {
			return err
		}
	}
	if err := j.settle(ctx, tx, disposition); err != nil {
		return err
	}
	info := RunDetails{Metrics: j.metrics, Task: j.task, Reason: j.reason, Interactive: j.Interactive()}
	if completed {
		info.Updates = len(j.accepted)
		for _, p := range j.proposals {
			info.Actions = append(info.Actions, p.Tool)
		}
	}
	cleanMetrics(&info.Metrics)
	info.Cache, info.LookUp = turn.CacheUse{}, turn.Share{}
	_, err := tx.Exec(ctx, "UPDATE chat_entries SET run_info=$2 WHERE message_id=$1", j.id, info)
	return err
}

var cachePrefix = regexp.MustCompile(`^([0-9a-f]{12})?$`)

func cleanMetrics(info *turn.Metrics) {
	if !info.StoppedAt.Valid() {
		info.StoppedAt = ""
	}
	if info.ModelRounds < 0 {
		info.ModelRounds = 0
	}
	if info.ProviderRetries < 0 || info.ProviderRetries > 1000 {
		info.ProviderRetries = 0
	}
	for _, n := range []*int64{&info.SetupMS, &info.FirstEventMS} {
		if *n < 0 || *n > 180000 {
			*n = 0
		}
	}
	for _, n := range []*int{&info.ContextBytes, &info.ToolBytes, &info.InstructionBytes} {
		if *n < 0 || *n > 1<<20 {
			*n = 0
		}
	}
	for _, n := range []*int64{&info.Tokens, &info.Input, &info.Output, &info.Cached} {
		if *n < 0 || *n > 1_000_000_000 {
			*n = 0
		}
	}
	if c := info.Cache; c.Input < 0 || c.Input > info.Input || c.Cached < 0 || c.Cached > c.Input || !cachePrefix.MatchString(c.Prefix) {
		info.Cache = turn.CacheUse{}
	}
	if l := info.LookUp; l.Tokens < 0 || l.Tokens > info.Tokens || l.Input < 0 || l.Input > info.Input || l.Output < 0 || l.Output > info.Output || l.Cached < 0 || l.Cached > min(l.Input, info.Cached) {
		info.LookUp = turn.Share{}
	}
	switch info.Role {
	case turn.Pip, turn.Robin, turn.Wren, turn.Kite, turn.Owl, turn.Lark, turn.Jay:
	default:
		info.Role = ""
	}
	switch info.Tier {
	case "priority", "ultrafast", "default", "mixed", "unknown":
	default:
		info.Tier = ""
	}
	if !turn.ValidEffort(info.Effort) {
		info.Effort = ""
	}
	if info.ContextReads < 0 || info.ContextReads > 12 {
		info.ContextReads = 0
	}
	if info.MemoryReads < 0 || info.MemoryReads > 12 {
		info.MemoryReads = 0
	}
	if info.MemorySearches < 0 || info.MemorySearches > 12 {
		info.MemorySearches = 0
	}
	// Only display ordinary model identifiers. Optional provider metadata
	// must never prevent committing the owner's reply.
	if len(info.Model) > 128 || strings.ContainsFunc(info.Model, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("._-:/", c)
	}) {
		info.Model = ""
	}

}

// Keep the potentially larger timeline off the chat sync path. Each source
// contributes at most one window. Scheduled model runs appear exactly once.
// A video call can describe hundreds of pictures. They would hide other work.
const recentActivity = `
WITH events AS (
 (SELECT e.message_id AS id,m.topic_id AS topic,
    CASE WHEN e.voice_request THEN 'voice_request' WHEN EXISTS(SELECT FROM agent_callbacks WHERE message_id=e.message_id) THEN 'callback'
         WHEN e.run_info->>'taskId' IS NOT NULL OR m.author='system' OR task.id IS NOT NULL THEN 'task'
         WHEN m.author='assistant' THEN 'continuation' ELSE 'reply' END AS kind,
    CASE WHEN e.run_info->>'reason'='cancelled' THEN 'cancelled' ELSE e.state END AS state,
    e.run_started AS started,e.run_finished AS finished,
    CASE WHEN e.state='queued' AND e.admit_after IS NOT NULL THEN
       jsonb_strip_nulls(jsonb_build_object('reason','busy','retryAt',e.admit_after,'taskId',task.id))
    WHEN e.state='running' AND task.id IS NOT NULL THEN
       jsonb_build_object('taskId',task.id,'interactive',m.author='assistant' OR EXISTS(SELECT FROM chat_work_receipts WHERE id=m.id))
    ELSE e.run_info END AS info
  FROM chat_entries e JOIN messages m ON m.id=e.message_id
  LEFT JOIN chat_tasks task ON task.turn_id=e.message_id
  WHERE e.run_started IS NOT NULL AND m.erased_at IS NULL AND e.steered_into IS NULL
    AND NOT EXISTS (SELECT FROM chat_schedule_runs WHERE turn_id=e.message_id)
  ORDER BY e.run_started DESC,e.message_id LIMIT 100)
 UNION ALL
 (SELECT r.id,s.topic_id,s.kind,r.outcome,r.started_at,e.run_finished,e.run_info
  FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
  LEFT JOIN chat_entries e ON e.message_id=r.turn_id
  ORDER BY r.started_at DESC,r.id LIMIT 100)
 UNION ALL
 (SELECT id,topic_id,proposal->>'tool',state,coalesce(resolved_at,created_at),NULL,NULL
  FROM chat_requests WHERE proposal->>'tool' ='ask_feedback'
  ORDER BY coalesce(resolved_at,created_at) DESC,id LIMIT 100)
 UNION ALL
 (SELECT id,coalesce(topic_id,(SELECT id FROM topics WHERE is_chat)),'connector_event',state,coalesce(started_at,received_at),finished_at,coalesce(run_info,'{}'::jsonb)||jsonb_build_object('stage',stage,'reason',reason,'groupSize',group_size,'priority',priority,'critical',critical,'triage',triage,'triageVote',triage_vote,'triageTokens',triage_tokens,'resource',CASE WHEN connector='homeassistant' THEN resource_id ELSE '' END)
  ||coalesce((SELECT jsonb_build_object('finding',f.kind,'revision',f.revision,'evidenceCount',jsonb_array_length(f.members),
      'evidenceSources',(SELECT jsonb_agg(DISTINCT x->>'source' ORDER BY x->>'source') FROM jsonb_array_elements(f.members) x))
      FROM event_findings f WHERE f.event_id=e.id),'{}'::jsonb)
  FROM connector_events e ORDER BY received_at DESC LIMIT 100)
 UNION ALL
 (SELECT j.id,j.topic_id,j.kind,j.state,coalesce(a.started_at,j.created_at),a.finished_at,
        jsonb_build_object('role',CASE j.kind WHEN 'morning' THEN 'lark' WHEN 'meeting' THEN 'lark' WHEN 'reflection' THEN 'owl' ELSE 'kite' END)
           || coalesce(a.metrics,'{}'::jsonb)
           || CASE WHEN j.kind='worker' AND j.state='ready' THEN '{"reason":"scheduled_return"}'::jsonb
                WHEN j.kind='worker' AND j.state='waiting'  AND j.inputs ? 'resumeOn'
                THEN '{"reason":"waiting_for_change"}'::jsonb ELSE '{}'::jsonb END
  FROM agent_jobs j LEFT JOIN LATERAL (
    SELECT started_at,finished_at,metrics FROM inference_attempts WHERE job_id=j.id AND kind=j.kind ORDER BY started_at DESC LIMIT 1
  ) a ON true
  WHERE j.version<>'call-picture'
  ORDER BY j.updated_at DESC,j.id LIMIT 100)
 UNION ALL
 (SELECT n.note_id,n.topic_id,'forward','delivered',m.created_at,NULL,NULL
  FROM chat_topic_notes n JOIN messages m ON m.id=n.note_id WHERE m.erased_at IS NULL
  ORDER BY m.created_at DESC,n.note_id LIMIT 100)
)
SELECT id::text,topic::text,kind,state,date_trunc('second',started),
       CASE WHEN finished IS NOT NULL THEN greatest(0,round(extract(epoch FROM finished-started)*1000))::bigint END,info
FROM events ORDER BY (state='running') DESC,started DESC,id LIMIT 100`

func (s *Store) Activity(ctx context.Context) (Page, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	now := time.Now().In(s.schedule.zone)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.schedule.zone)
	a := Activity{Day: now.Format(time.DateOnly), TimeZone: s.schedule.zone.String(), ScheduledAI: s.schedule.scheduledAI, ConnectorChecks: s.schedule.connectorChecks, Quiet: s.schedule.quiet(now)}
	p := Page{Mode: ProtocolMode, Messages: []Message{}, Activity: &a}
	err = tx.QueryRow(ctx, `SELECT (SELECT id::text FROM topics WHERE is_chat),
	 (SELECT count(*) FROM chat_entries WHERE state='queued'),
	 `+checkCounts+`,
	 `+noticeCount+`,(SELECT count(*) FROM connector_events WHERE state='queued'),
	coalesce(sum((metrics->>'tokens')::bigint),0),count(metrics->>'tokens'),
	count(*),count(*) FILTER(WHERE outcome='busy'),
	count(*) FILTER(WHERE outcome='returned'),count(*) FILTER(WHERE outcome='failed'),count(*) FILTER(WHERE outcome='unknown'),
	count(*) FILTER(WHERE kind<>'part' AND EXISTS(SELECT FROM inference_attempts earlier
	 WHERE earlier.job_id=i.job_id AND earlier.kind=i.kind AND earlier.started_at<i.started_at)),
	count(*) FILTER(WHERE outcome NOT IN ('busy','pending') AND NOT metrics?'tokens'),
	count(*) FILTER(WHERE recovered),count(*) FILTER(WHERE kind='triage'),
	(SELECT count(DISTINCT message_id) FROM notice_decisions WHERE released_at>=$1),
	(SELECT count(*) FROM push_attempts WHERE started_at>=$1),
	(SELECT count(*) FROM push_attempts WHERE started_at>=$1 AND outcome='accepted')
	FROM inference_attempts i WHERE started_at>=$1`, start).Scan(&p.ChatID, &a.WaitingInputs, &a.ScheduleRuns, &a.ConnectorRuns, &a.UpdatesUsed, &a.PendingWakes,
		&a.Tokens, &a.Reported, &a.Calls.Attempts, &a.Calls.Busy, &a.Calls.Returned, &a.Calls.Failed, &a.Calls.Uncertain, &a.Calls.Retries,
		&a.Calls.Unknown, &a.Calls.Recovered, &a.Calls.Screenings, &a.Calls.Notices, &a.Calls.PushAttempts, &a.Calls.Accepted)
	if err != nil {
		return Page{}, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE received_at>=$1),count(*) FILTER(WHERE finished_at>=$1 AND NOT counted AND started_at IS NULL AND state IN ('silent','deferred')),count(*) FILTER(WHERE received_at>=$1 AND critical),coalesce(sum(triage_tokens) FILTER(WHERE triage_at>=$1),0)
 FROM connector_events WHERE received_at>=$1 OR finished_at>=$1 OR triage_at>=$1`, start).Scan(&a.Received, &a.ScreenedOut, &a.Direct, &a.TriageTokens)
	if err != nil {
		return Page{}, err
	}
	if err := a.assessmentStats(ctx, tx, start); err != nil {
		return Page{}, err
	}
	a.BackgroundRuns = a.ScheduleRuns + a.ConnectorRuns
	coverage, err := tx.Query(ctx, `SELECT a.id,a.seen_at>now()-interval '90 seconds',date_trunc('second',a.read_at),coalesce(c.status,'snapshot'),
 coalesce(jsonb_array_length(c.expected),0),coalesce(c.filtered,0),a.gaps,a.last_gap,date_trunc('second',a.gap_at)
 FROM connector_accounts a LEFT JOIN connector_sync c ON c.connector=a.id AND c.account=a.account ORDER BY a.id`)
	if err != nil {
		return Page{}, err
	}
	a.Sources, err = pgx.CollectRows(coverage, pgx.RowToStructByPos[SourceHealth])
	if err != nil {
		return Page{}, err
	}
	rows, err := tx.Query(ctx, recentActivity)
	if err != nil {
		return Page{}, err
	}
	a.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ActivityItem])
	for _, item := range a.Items {
		if item.Details != nil {
			item.Details.Role = turn.Role(item.Details.Role.Work())
		}
	}
	return p, err
}

func (a *Activity) assessmentStats(ctx context.Context, tx pgx.Tx, start time.Time) error {
	rows, err := tx.Query(ctx, `SELECT kind,count(*),count(metrics->>'tokens'),coalesce(sum((metrics->>'tokens')::bigint),0),
	  coalesce(sum((metrics->>'reads')::int),0),
	  percentile_disc(0.5) WITHIN GROUP(ORDER BY round(1000*extract(epoch FROM finished_at-started_at))::bigint)
	  FROM inference_attempts WHERE started_at>=$1 AND outcome<>'busy' AND kind IN ('route','investigate') GROUP BY kind`, start)
	if err != nil {
		return err
	}
	var stage turn.ConnectorStage
	var m StageStats
	_, err = pgx.ForEachRow(rows, []any{&stage, &m.Attempts, &m.Reported, &m.Tokens, &m.Reads, &m.MedianMS}, func() error {
		if stage == turn.Route {
			a.Routing = m
		} else {
			a.Investigations = m
		}
		return nil
	})
	if err != nil {
		return err
	}
	var comparison BookingComparison
	err = tx.QueryRow(ctx, `WITH pairs AS (
	 SELECT b.state,f.kind,EXISTS(SELECT FROM connector_events e WHERE e.connector='google' AND e.account=b.account
	    AND e.stage<>'' AND e.state IN ('silent','delivered','deferred') AND b.members @> jsonb_build_array(
	    jsonb_build_object('resource',e.resource_id,'version',e.resource_version))) AS assessed
	 FROM booking_findings b JOIN connector_accounts a ON a.id='google' AND a.account=b.account
	 LEFT JOIN LATERAL (SELECT f.kind FROM event_findings f JOIN connector_events e ON e.id=f.event_id
	   WHERE f.reference=b.reference AND f.generation=b.generation AND e.account=b.account
	   AND f.members @> b.members AND b.members @> f.members LIMIT 1) f ON true
	 WHERE b.mode='shadow' AND b.state IN ('matched','conflict'))
	 SELECT (SELECT count(*) FROM event_findings WHERE created_at>=$1),
	 count(*) FILTER (WHERE state='conflict' AND kind='conflict'),
	 count(*) FILTER (WHERE state='conflict' AND kind IS DISTINCT FROM 'conflict' AND assessed),
	 count(*) FILTER (WHERE state='matched' AND kind='conflict'),
	 count(*) FILTER (WHERE state='conflict' AND kind IS NULL AND NOT assessed)
	 FROM pairs`, start).Scan(&a.Findings, &comparison.Both, &comparison.OnlyRule, &comparison.OnlyModel, &comparison.Unassessed)
	if comparison != (BookingComparison{}) {
		a.Comparison = &comparison
	}
	return err
}
