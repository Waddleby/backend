package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Only counts enter a private assessment. No connector payload, workflow
// arguments, recipient, account or private source text is included.
type outcomeTrend struct {
	Kind     string `json:"kind"`
	Current  int    `json:"current"`
	Previous int    `json:"previous"`
}

func outcomes(ctx context.Context, tx pgx.Tx, topic string, end time.Time, days int) ([]outcomeTrend, error) {
	window := time.Duration(days) * 24 * time.Hour
	rows, err := tx.Query(ctx, `SELECT kind,count(*) FILTER(WHERE at>=$1),count(*) FILTER(WHERE at<$1)
 FROM learning_outcomes o JOIN topics t ON t.id=o.topic_id
 WHERE at>=$2 AND at<$3 AND CASE WHEN $4::text='' THEN t.state='active' ELSE o.topic_id=nullif($4::text,'')::uuid END
 GROUP BY kind ORDER BY kind`, end.Add(-window), end.Add(-2*window), end, topic)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[outcomeTrend])
}

type feedbackSummary struct {
	Trends       []outcomeTrend `json:"trends,omitempty"`
	Helpful      int            `json:"helpful"`
	Dismissed    int            `json:"dismissed"`
	UsefulSkills int            `json:"usefulSkills"`
	PausedSkills int            `json:"pausedSkills"`
	Replies      int            `json:"replies"`
	Tokens       int64          `json:"tokens"`
	Reported     int            `json:"reported"`
	MedianMS     *int           `json:"medianMs,omitempty"`
}

// The lab only reads past decisions. It has no runner, connector or publisher.
type Lab struct {
	Feedback     feedbackSummary `json:"feedback"`
	Silent       map[string]int  `json:"silent,omitempty"`
	Timing       *TimingTrial    `json:"timing,omitempty"`
	Busy         *BusyTrial      `json:"busy,omitempty"`
	Evaluation   Evaluation      `json:"evaluation"`
	Days         int             `json:"days"`
	Observations int             `json:"observations"`
	Replaced     int             `json:"replaced"`
	Direct       int             `json:"direct"`
	Flagged      int             `json:"flagged"`
	Compared     int             `json:"compared"`
	Scored       int             `json:"scored"`
	Calls        int             `json:"calls"`
	Reported     int             `json:"reported"`
	Tokens       int64           `json:"tokens"`
	Screening    int64           `json:"screening"`
	FirstMs      *int64          `json:"medianMs,omitempty"`
	Baseline     Trial           `json:"baseline"`
	Adaptive     Trial           `json:"adaptive"`
	Scorer       Trial           `json:"scorer"`
	Limits       []LimitTrial    `json:"limits,omitempty"`
	Recent       []LabEvent      `json:"recent"`
	Next         string          `json:"next,omitempty"`
	// Since starts the period. Misses are the newest of Scorer.Risks, and
	// Modes what the screening model was allowed to do. Only on the first page.
	Since  *time.Time      `json:"since,omitempty"`
	Modes  []ScreeningMode `json:"modes,omitempty"`
	Misses []LabEvent      `json:"misses,omitempty"`
}

// ScreeningMode is shadow (votes change nothing) or filter (votes are applied),
// with the first and last request to the screening model in this mode.
type ScreeningMode struct {
	Mode     string    `json:"mode"`
	Requests int       `json:"requests"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
}

type Trial struct {
	Kept       int `json:"kept"`
	Groups     int `json:"groups"`
	Risks      int `json:"risks"`
	Unverified int `json:"unverified"`
}

// LimitTrial is what one confidence limit would have dropped, with no other
// change. Risks turned out useful. Nobody assessed the unverified ones.
type LimitTrial struct {
	Confidence float64 `json:"confidence"`
	Dropped    int     `json:"dropped"`
	Risks      int     `json:"risks"`
	Unverified int     `json:"unverified"`
}

// BusyTrial counts what updates did when
// they reached a conversation in the middle of an exchange. Wrong counts
// interruptions the owner marked as less useful.
type BusyTrial struct {
	Queue          int `json:"queue"`
	Note           int `json:"note"`
	Interrupt      int `json:"interrupt"`
	InterruptRight int `json:"interruptRight"`
	InterruptWrong int `json:"interruptWrong"`
}

type LabEvent struct {
	ID           string    `json:"id"`
	Source       string    `json:"source"`
	Resource     string    `json:"resource"`
	At           time.Time `json:"at"`
	State        string    `json:"state"`
	Reason       string    `json:"reason"`
	Pattern      string    `json:"pattern"`
	Examples     int       `json:"examples"`
	Vote         string    `json:"vote"`
	Critical     bool      `json:"critical"`
	Priority     bool      `json:"priority"`
	Marked       bool      `json:"marked"`
	CanMark      bool      `json:"canMark"`
	Group        int       `json:"group"`
	Latency      *int64    `json:"elapsedMs,omitempty"`
	Instructions int       `json:"instructionBytes"`
	Context      int       `json:"contextBytes"`
	Tools        int       `json:"toolBytes"`
}

const recentMiss = `EXISTS(SELECT FROM missed_updates missed WHERE missed.connector=e.connector AND missed.account=e.account
 AND missed.subject=p.subject AND missed.recorded_at>now()-interval '30 days')`

func (c WorkChange) markMiss(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Status != "" || c.Title != "" || c.At != "" || c.Cooldown != "" || c.Rev != 0 || c.Answer != "" {
		return ErrWorkInvalid
	}
	if c.Action == "clear_missed" {
		_, err := tx.Exec(ctx, "DELETE FROM missed_updates WHERE event_id=$1", c.Target)
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO missed_updates(event_id,connector,account,subject)
 SELECT e.id,e.connector,e.account,p.subject FROM connector_events e JOIN wake_preferences p USING(id)
 JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account WHERE e.id=$1 AND p.subject<>'' AND NOT e.critical
 AND p.choice<>'mute' AND e.state IN ('silent','failed','deferred') AND e.received_at>now()-interval '30 days'
 ON CONFLICT DO NOTHING`, c.Target)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrWorkChanged
	}
	return err
}

// Each variant sees the same intake groups. Group counts are a lower
// bound: a large encoded payload can require multiple inference calls.
const trialCases = `WITH cases AS (
 SELECT e.id,e.trial,e.connector,e.account,e.pattern='familiar' AS learned,e.shadow_skip AS screened,
 e.triage_vote<>'' AS scored,e.triage_eligible AS eligible,e.triage_confidence AS confidence,
 (m.event_id IS NOT NULL OR e.state IN ('delivered','deferred') OR e.reason IN ('worker_updated','triage_context') OR f.rating='helpful') IS TRUE AS useful,
 e.started_at IS NULL OR e.state='failed' AS unknown
 FROM connector_events e LEFT JOIN missed_updates m ON m.event_id=e.id LEFT JOIN delivery_feedback f ON f.event_id=e.id
 WHERE e.received_at>=$1 AND e.trial IS NOT NULL AND e.state NOT IN ('queued','running')
 AND NOT e.priority AND NOT e.critical AND e.watch_id IS NULL AND e.reason NOT IN ('replaced','expired','held_too_long','dropped','paused','superseded','inactive')
)
`

const comparisons = trialCases + `SELECT count(*),count(*) FILTER(WHERE scored),count(DISTINCT (trial,connector,account)),
 count(*) FILTER (WHERE NOT learned),count(DISTINCT (trial,connector,account)) FILTER(WHERE NOT learned),
 count(*) FILTER(WHERE learned AND useful),count(*) FILTER(WHERE learned AND unknown),
 count(*) FILTER(WHERE NOT screened),count(DISTINCT (trial,connector,account)) FILTER(WHERE NOT screened),
 count(*) FILTER(WHERE screened AND useful),count(*) FILTER(WHERE screened AND unknown)
FROM cases`

// A vote without a score has no place on this scale.
const limitTrials = trialCases + `SELECT l,count(*),count(*) FILTER(WHERE useful),count(*) FILTER(WHERE unknown)
FROM unnest(ARRAY[0.5,0.6,0.7,0.8,0.9,0.95,0.99]::float8[]) l JOIN cases ON eligible AND confidence>=l GROUP BY l ORDER BY l`

// No text of an event is read here, only where it came from and what happened.
const labEvent = `SELECT e.id::text,e.connector,CASE WHEN e.connector='homeassistant' THEN e.resource_id ELSE '' END,
 date_trunc('second',e.received_at),e.state,e.reason,e.pattern,e.examples,e.triage_vote,e.critical,e.priority,m.event_id IS NOT NULL,
 a.account=e.account AND p.choice<>'mute' AND p.subject<>'' AND NOT e.critical AND e.state IN ('silent','failed','deferred'),
 e.group_size,CASE WHEN e.finished_at IS NOT NULL THEN greatest(0,round(1000*extract(epoch FROM e.finished_at-e.received_at)))::bigint END,
 coalesce((i.metrics->>'instructionBytes')::int,0),coalesce((i.metrics->>'contextBytes')::int,0),coalesce((i.metrics->>'toolBytes')::int,0)
 FROM connector_events e JOIN wake_preferences p USING(id) JOIN connector_accounts a ON a.id=e.connector LEFT JOIN missed_updates m ON m.event_id=e.id
 LEFT JOIN LATERAL (SELECT metrics FROM inference_attempts WHERE job_id=e.batch_id AND kind IN ('route','connector','critical','investigate') ORDER BY started_at DESC LIMIT 1)i ON true`

func labEvents(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]LabEvent, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[LabEvent])
}

func (s *Store) DecisionLab(ctx context.Context, days int, before string) (Page, error) {
	if days != 1 && days != 7 && days != 30 || before != "" && !ValidID(before) {
		return Page{}, ErrWorkInvalid
	}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	var chat string
	var since time.Time
	if err := tx.QueryRow(ctx, "SELECT id::text,now()-$1::int*interval '24 hours' FROM topics WHERE is_chat", days).Scan(&chat, &since); err != nil {
		return Page{}, err
	}
	lab := Lab{Days: days, Evaluation: evaluatePolicies()}
	// Count a reply once even when it used several procedures. The tokens
	// and time belong to the whole turn and do not imply a causal saving.
	q := &lab.Feedback
	q.Trends, err = outcomes(ctx, tx, "", since.Add(time.Duration(days)*24*time.Hour), days)
	if err != nil {
		return Page{}, err
	}
	if err := tx.QueryRow(ctx, `SELECT
	 (SELECT count(*) FROM delivery_feedback WHERE rated_at>=$1 AND rating='helpful'),
	 (SELECT count(*) FROM delivery_feedback WHERE rated_at>=$1 AND rating='dismissed'),
	 (SELECT count(*) FROM skill_feedback WHERE rated_at>=$1 AND helpful),
	 (SELECT count(*) FROM skill_feedback WHERE rated_at>=$1 AND NOT helpful),
	 count(*),count(nullif(metrics->>'tokens','0')),coalesce(sum((metrics->>'tokens')::bigint),0),
	 percentile_disc(0.5) WITHIN GROUP (ORDER BY (extract(epoch FROM (finished_at-started_at))*1000)::int)
	 FROM inference_attempts a WHERE finished_at>=$1 AND disposition='committed'
	 AND EXISTS(SELECT FROM skill_reads r WHERE r.attempt=a.id)`, since).Scan(&q.Helpful, &q.Dismissed, &q.UsefulSkills, &q.PausedSkills, &q.Replies, &q.Reported, &q.Tokens, &q.MedianMS); err != nil {
		return Page{}, err
	}
	// Count settled decisions over the entire window, independent of pagination.
	if err := tx.QueryRow(ctx, `SELECT jsonb_object_agg(why,total) FROM (
 SELECT coalesce(nullif(reason,''),'unclassified') AS why,count(*) AS total FROM connector_events
 WHERE received_at>=$1 AND watch_id IS NULL AND state='silent' GROUP BY 1) counts`, since).Scan(&lab.Silent); err != nil {
		return Page{}, err
	}
	if err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE e.reason='replaced'),count(*) FILTER(WHERE e.critical),count(m.event_id)
 FROM connector_events e LEFT JOIN missed_updates m ON m.event_id=e.id WHERE e.received_at>=$1 AND e.watch_id IS NULL`, since).Scan(&lab.Observations, &lab.Replaced, &lab.Direct, &lab.Flagged); err != nil {
		return Page{}, err
	}
	if err = tx.QueryRow(ctx, comparisons, since).Scan(&lab.Compared, &lab.Scored, &lab.Baseline.Groups, &lab.Adaptive.Kept, &lab.Adaptive.Groups, &lab.Adaptive.Risks, &lab.Adaptive.Unverified, &lab.Scorer.Kept, &lab.Scorer.Groups, &lab.Scorer.Risks, &lab.Scorer.Unverified); err != nil {
		return Page{}, err
	}
	lab.Baseline.Kept = lab.Compared
	limits, err := tx.Query(ctx, limitTrials, since)
	if err != nil {
		return Page{}, err
	}
	if lab.Limits, err = pgx.CollectRows(limits, pgx.RowToStructByPos[LimitTrial]); err != nil {
		return Page{}, err
	}
	if lab.Timing, err = s.timingTrial(ctx, tx, since); err != nil {
		return Page{}, err
	}
	var busy BusyTrial
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE busy_action='queue'),count(*) FILTER(WHERE busy_action='note'),count(*) FILTER(WHERE busy_action='interrupt'),
 count(*) FILTER(WHERE busy_action='interrupt' AND f.rating='helpful'),count(*) FILTER(WHERE busy_action='interrupt' AND f.rating='dismissed')
 FROM connector_events e LEFT JOIN delivery_feedback f ON f.event_id=e.id WHERE e.received_at>=$1 AND busy_action<>''`, since).
		Scan(&busy.Queue, &busy.Note, &busy.Interrupt, &busy.InterruptRight, &busy.InterruptWrong); err != nil {
		return Page{}, err
	}
	if busy != (BusyTrial{}) {
		lab.Busy = &busy
	}
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE kind<>'triage'),count(metrics->>'tokens') FILTER(WHERE kind<>'triage'),
 coalesce(sum((metrics->>'tokens')::bigint) FILTER(WHERE kind<>'triage'),0)::bigint,
 coalesce(sum((metrics->>'tokens')::bigint) FILTER(WHERE kind='triage'),0)::bigint,
 percentile_disc(.5) WITHIN GROUP(ORDER BY round(1000*extract(epoch FROM finished_at-started_at))::bigint)
 FILTER(WHERE outcome='returned' AND kind<>'triage')
 FROM inference_attempts WHERE started_at>=$1 AND outcome<>'busy' AND kind IN ('connector','critical','route','investigate','triage')`, since).Scan(&lab.Calls, &lab.Reported, &lab.Tokens, &lab.Screening, &lab.FirstMs); err != nil {
		return Page{}, err
	}
	if lab.Recent, err = labEvents(ctx, tx, labEvent+`
 WHERE e.received_at >= $1 AND e.watch_id IS NULL AND ($2='' OR (e.received_at,e.id)<(SELECT received_at,id FROM connector_events WHERE id=nullif($2,'')::uuid))
 ORDER BY e.received_at DESC,e.id DESC LIMIT 31`, since, before); err != nil {
		return Page{}, err
	}
	if len(lab.Recent) > 30 {
		lab.Next = lab.Recent[29].ID
		lab.Recent = lab.Recent[:30]
	}
	if before == "" {
		lab.Since = &since
		modes, err := tx.Query(ctx, `SELECT inputs->>'mode',count(*),date_trunc('second',min(started_at)),date_trunc('second',max(started_at))
 FROM inference_attempts WHERE kind='triage' AND started_at>=$1 AND inputs->>'mode' IN ('shadow','filter') GROUP BY 1 ORDER BY 3`, since)
		if err != nil {
			return Page{}, err
		}
		if lab.Modes, err = pgx.CollectRows(modes, pgx.RowToStructByPos[ScreeningMode]); err != nil {
			return Page{}, err
		}
		if lab.Misses, err = labEvents(ctx, tx, trialCases+labEvent+`
 WHERE e.id IN (SELECT id FROM cases WHERE screened AND useful) ORDER BY e.received_at DESC,e.id DESC LIMIT 100`, since); err != nil {
			return Page{}, err
		}
	}
	return Page{ChatID: chat, Mode: ProtocolMode, Messages: []Message{}, Lab: &lab}, tx.Commit(ctx)
}
