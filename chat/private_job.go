package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Private jobs share admission, telemetry, read leases and final-answer
// recovery. They cannot speak, invoke action tools or acquire a chat turn.
type privateJob struct {
	trends                        []outcomeTrend
	role                          turn.Role
	kind, objective, key, version string
	revision                      int64
	refs                          []string
	due, expires                  time.Time
	inputs                        []byte
}

func (p *privateJob) scope() *turn.MemoryScope {
	if p.classifiesDay() || p.judgesRequests() || p.ranking() || strings.HasPrefix(p.key, "conflict:") || p.onboarding() || p.memoryReview() || p.version == threadSummary || p.version == "call-summary" || p.version == "call-picture" {
		return nil
	}
	switch p.role {
	case turn.Owl:
		// Source refs are specific candidates. The only general search is
		// for a possibly conflicting or duplicate global fact.
		return &turn.MemoryScope{Books: []string{"global"}, Categories: noteCategories, Refs: p.refs}
	case turn.Lark:
		return &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"agenda", "delivery"}}
	default:
		return nil
	}
}

// writesBrief tells whether the owner reads the words of this job. The choice
// of articles has none.
func (p *privateJob) writesBrief() bool {
	return p.kind == "meeting" || p.briefPlanner() && !p.picksArticles()
}

func (p *privateJob) picksArticles() bool {
	return p.briefPlanner() && strings.HasPrefix(p.objective, selectArticles)
}

// sorts tells whether the job only picks. A ranking also writes suggestions.
func (p *privateJob) sorts() bool {
	return p.classifiesDay() || p.judgesRequests() || p.picksArticles()
}

func (p *privateJob) active(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, j *Job) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_jobs j JOIN topics t ON t.id=j.topic_id
       WHERE j.id=$1 AND j.state='running' AND j.claimed_at=$2 AND j.claimed_at>now()-interval '3 minutes'
       AND j.expires_at>now() AND (t.is_chat OR t.in_workspace)
       AND NOT EXISTS(SELECT FROM unnest(j.refs) r WHERE NOT EXISTS
         (SELECT FROM memory_records m WHERE m.ref=r AND NOT m.disputed AND (m.expires_at IS NULL OR m.expires_at>now())))
       AND (j.kind='reflection' OR t.state='active') AND NOT (SELECT paused OR initiative='Quiet' FROM chat_automation))`, j.id, j.lease).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrWorkChanged
	}
	return nil
}

// cancelJobs redacts what the jobs were about together with their state.
func cancelJobs(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE agent_jobs SET state='cancelled',claimed_at=NULL,revision=revision+1,
 result='',inputs='{}',objective='',refs='{}',updated_at=now() WHERE id=ANY($1::uuid[])`, ids)
	return err
}

func fingerprint(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func privateRole(kind string) turn.Role {
	switch kind {
	case "morning", "meeting":
		return turn.Lark
	case "reflection":
		return turn.Owl
	default:
		return turn.Kite
	}
}

// NextPrivate is called only when a background slot is free. Avoid the
// clock lock on idle ticks. Expired leases are uncertain, never replayed.
// Without scheduled work, only the care of notes goes on.
func (s *Store) NextPrivate(ctx context.Context) (*Job, error) {
	var due bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM agent_jobs j WHERE
        (state='queued' AND (kind='reflection' OR $1) AND `+modelReady(jobRole)+` AND ready_at<=now() AND NOT (SELECT paused OR initiative='Quiet' FROM chat_automation))
        OR (state='running' AND claimed_at<now()-interval '3 minutes')
        OR (expires_at<=now() AND state<>'cancelled'))`, s.schedule.runsAI()).Scan(&due)
	if err != nil || !due {
		return nil, err
	}
	var j *Job
	var expiredLeases int
	err = s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var expired []string
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT id::text FROM agent_jobs
            WHERE expires_at<=now() AND state<>'cancelled' ORDER BY expires_at LIMIT 100)`).Scan(&expired); err != nil {
			return false, err
		}
		if err := cancelJobs(ctx, tx, expired); err != nil {
			return false, err
		}
		// An expired lease has an uncertain outcome. Never retry it.
		lost, err := tx.Exec(ctx, `UPDATE agent_jobs SET state='failed',claimed_at=NULL,inputs='{}',result='',objective='',refs='{}',updated_at=now()
            WHERE state='running' AND claimed_at<now()-interval '3 minutes'`)
		if err != nil {
			return false, err
		}
		expiredLeases = int(lost.RowsAffected())
		changed := len(expired) > 0 || expiredLeases > 0
		var id string
		var lease time.Time
		err = tx.QueryRow(ctx, `UPDATE agent_jobs SET state='running',claimed_at=clock_timestamp(),updated_at=now()
        WHERE id=(SELECT j.id FROM agent_jobs j JOIN topics t ON t.id=j.topic_id
          WHERE j.state='queued' AND j.ready_at<=now() AND j.expires_at>now() AND `+modelReady(jobRole)+`
          AND NOT (SELECT paused OR initiative='Quiet' FROM chat_automation)
          AND (t.is_chat OR t.in_workspace)
          AND (j.kind='reflection' OR t.state='active' AND $1)
          ORDER BY j.due_at NULLS LAST,j.prioritized DESC,j.ready_at,j.id LIMIT 1)
        RETURNING id::text,claimed_at`, s.schedule.runsAI()).Scan(&id, &lease)
		if errors.Is(err, pgx.ErrNoRows) {
			return changed, nil
		}
		if err != nil {
			return false, err
		}
		j, err = s.readPrivate(ctx, tx, id, lease)
		if errors.Is(err, ErrWorkChanged) || errors.Is(err, ErrWorkInvalid) {
			j = nil
			err = cancelJobs(ctx, tx, []string{id})
		}
		return true, err
	})
	if err == nil {
		s.Metrics.AddFailures("settlement", expiredLeases)
	}
	return j, err
}

func (p *privateJob) briefPlanner() bool {
	return p.kind == "morning" && (p.daily() || strings.HasPrefix(p.key, "digest:") || strings.HasPrefix(p.key, meetingDigest))
}

func (s *Store) resolveBrief(ctx context.Context, tx pgx.Tx, p *privateJob, topic string) error {
	if strings.HasPrefix(p.key, "morning:") || strings.HasPrefix(p.key, "evening:") {
		return s.resolveDaily(ctx, tx, p)
	}
	return s.currentDigestInput(ctx, tx, p, topic)
}

func (s *Store) readPrivate(ctx context.Context, tx pgx.Tx, id string, lease time.Time) (*Job, error) {
	p := &privateJob{}
	j := &Job{id: id, lease: lease, asOf: lease, private: p}
	var due *time.Time
	err := tx.QueryRow(ctx, `SELECT topic_id::text,job_key,kind,revision,
        objective,refs::text[],version,inputs,due_at,expires_at
        FROM agent_jobs WHERE id=$1 AND state='running' AND claimed_at=$2`, id, lease).
		Scan(&j.topic, &p.key, &p.kind, &p.revision, &p.objective, &p.refs, &p.version, &p.inputs, &due, &p.expires)
	if err != nil {
		return nil, err
	}
	if due != nil {
		p.due = *due
	}
	p.role = privateRole(p.kind)
	if p.kind == "meeting" || p.kind == "preparation" {
		if err = s.checkMeeting(ctx, tx, p); err != nil {
			return nil, err
		}
	}
	if p.briefPlanner() {
		if err := s.resolveBrief(ctx, tx, p, j.topic); err != nil {
			return nil, err
		}
	}
	if p.ranking() {
		if err := s.currentPriorities(ctx, tx, p, j.topic); err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(p.key, "conflict:") {
		now := s.schedule.now().In(s.schedule.zone)
		pairs, e := conflictPairs(ctx, tx, now)
		if e != nil {
			return nil, e
		}
		valid := false
		for _, v := range pairs {
			if v.Job == p.key && v.Topic == j.topic {
				valid = true
			}
		}
		if !valid || s.schedule.quiet(now) {
			return nil, ErrWorkChanged
		}
	}
	if p.classifiesDay() {
		if err := p.resolveDay(ctx, tx, s.schedule.now().In(s.schedule.zone)); err != nil {
			return nil, err
		}
	}
	if p.judgesRequests() {
		if err := p.resolveRequests(ctx, tx, s.schedule.now().In(s.schedule.zone)); err != nil {
			return nil, err
		}
	}
	if p.kind == "morning" && !p.due.After(time.Now()) {
		return nil, ErrWorkChanged
	}
	if err = j.active(ctx, tx); err != nil {
		return nil, err
	}
	var ok bool
	if err = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM unnest($1::uuid[]) x WHERE NOT EXISTS
        (SELECT FROM memory_records n JOIN topics t ON n.book=t.id WHERE n.ref=x AND NOT n.disputed AND (t.is_chat OR n.book=$2) AND (n.expires_at IS NULL OR n.expires_at>now())))`, p.refs, j.topic).Scan(&ok); err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrWorkChanged
	}
	// The lease time, unlike a fresh clock read, is stable on recovery.
	data := map[string]any{"objective": p.objective, "evidence": jsontext.Value(p.inputs),
		"localTime": lease.In(s.schedule.zone).Format(time.RFC3339), "zone": s.schedule.zone.String()}
	if p.onboarding() {
		data["memoryTask"] = p.version
	} else if p.version == "call-summary" && p.kind == "reflection" {
		text, ended, e := j.callEvidence(ctx, tx, s.schedule.zone)
		if e != nil {
			return nil, e
		}
		data["localTime"] = ended.Format(time.RFC3339)
		data["memoryTask"] = p.version
		data["evidence"] = text
	} else if p.version == "call-picture" && p.kind == "reflection" {
		said, e := j.loadPicture(ctx, tx)
		if e != nil {
			return nil, e
		}
		data["memoryTask"] = p.version
		data["evidence"] = map[string]string{"spokenNearby": said}
	} else if p.version == threadSummary && p.kind == "reflection" {
		in, _, _, _, e := j.summaryEvidence(ctx, tx)
		if e != nil {
			return nil, e
		}
		data["memoryTask"] = p.version
		data["evidence"] = in
	} else if p.memoryReview() {
		if p.version == dreamer {
			var meta []byte
			if err := tx.QueryRow(ctx, `SELECT jsonb_strip_nulls(jsonb_build_object(
 'title',CASE WHEN is_chat THEN 'Main Chat' ELSE name END,'finished',state='archived',
 'goal',nullif(goal,''),'status',nullif(status_line,''),'next',nullif(next_step,''),
 'outcomes',(SELECT jsonb_object_agg(state,n) FROM (SELECT state,count(*) n FROM chat_tasks WHERE topic_id=t.id GROUP BY state) x)))
 FROM topics t WHERE id=$1`, j.topic).Scan(&meta); err != nil {
				return nil, err
			}
			data["conversation"] = jsontext.Value(meta)
			p.trends, err = outcomes(ctx, tx, j.topic, lease, 7)
			if err != nil {
				return nil, err
			}
			if len(p.trends) > 0 {
				data["feedbackWeeks"] = p.trends
			}
		}
		src, e := j.reviewEvidence(ctx, tx)
		if e != nil {
			return nil, e
		}
		data["memoryTask"] = p.version
		data["evidence"] = src
	} else if p.kind == "reflection" {
		src, e := j.reflectionSources(ctx, tx)
		if e != nil {
			return nil, e
		}
		if len(src) == 0 {
			return nil, ErrWorkChanged
		}
		data["evidence"] = src
	}
	if p.writesBrief() {
		wishes, err := j.savedWishes(ctx, tx, "communication", "delivery")
		if err != nil {
			return nil, err
		}
		if len(wishes) > 0 {
			data["wishes"] = wishes
		}
	}
	b, err := json.Marshal(data, json.Deterministic(true))
	if err != nil || len(b) > 16<<10 {
		return nil, ErrWorkInvalid
	}
	j.history = []line{{Author: "owner", Body: string(b)}}
	return j, nil
}

// monitorPrivate stops a job whose grants or topic changed while the model works.
func (s *Store) monitorPrivate(ctx context.Context, j *Job, cancel context.CancelFunc) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		watch := s.Watch()
		if err := j.private.active(ctx, s.db, j); err != nil {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-watch:
		}
	}
}

func (s *Store) processPrivate(ctx context.Context, j *Job, run turn.Runner) {
	live, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.monitorPrivate(live, j, cancel) }()
	var a turn.Answer
	var runErr error
	if j.private.briefPlanner() {
		// The queued job may have waited for execution after its claim.
		runErr = pgx.BeginTxFunc(live, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := j.active(live, tx); err != nil {
				return err
			}
			claimed := j.private.inputs
			if err := s.resolveBrief(live, tx, j.private, j.topic); err != nil {
				return err
			}
			if !bytes.Equal(claimed, j.private.inputs) {
				return ErrWorkChanged
			}
			return nil
		})
	}
	if runErr == nil {
		a, runErr = run(live, turn.Request{History: j.history}, nil, nil)
	}
	cancel()
	<-done
	save, stop := saveContext(ctx, 5*time.Second)
	defer stop()
	var outcome string
	if err := s.connectorChange(save, func(tx pgx.Tx) (bool, error) {
		var err error
		outcome, err = s.finishPrivate(save, tx, j, a, runErr)
		return outcome != "", err
	}); err != nil {
		s.Metrics.Warn("settlement", err)
	} else if outcome != "" {
		s.Metrics.Count("settlement", outcome)
		s.reportLost(j)
	}
}

// reportLost makes model output visible that was refused after it was paid for.
func (s *Store) reportLost(j *Job) {
	for _, part := range j.lost {
		s.Metrics.Refused(part)
	}
}

func (s *Store) finishPrivate(ctx context.Context, tx pgx.Tx, j *Job, a turn.Answer, runErr error) (string, error) {
	p := j.private
	j.lost = nil
	var rev int64
	err := tx.QueryRow(ctx, "SELECT revision FROM agent_jobs WHERE id=$1 AND state='running' AND claimed_at=$2", j.id, j.lease).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", j.settle(ctx, tx, "superseded")
	}
	if err != nil {
		return "", err
	}
	if err = j.active(ctx, tx); err != nil && !errors.Is(err, ErrWorkChanged) {
		return "", err
	}
	if err == nil {
		err = j.checkReads(ctx, tx)
	}
	if err != nil {
		if !errors.Is(err, ErrWorkChanged) && !errors.Is(err, errNewInput) {
			return "", err
		}
		if err = cancelJobs(ctx, tx, []string{j.id}); err != nil {
			return "", err
		}
		return "discarded", j.settle(ctx, tx, "discarded")
	}
	if errors.Is(runErr, turn.ErrBusy) || runErr == nil && rev != p.revision {
		_, err = tx.Exec(ctx, `UPDATE agent_jobs SET state='queued',claimed_at=NULL,ready_at=now()+interval '2 seconds' WHERE id=$1`, j.id)
		if err != nil {
			return "", err
		}
		return "retry", j.settle(ctx, tx, "superseded")
	}
	_, blocked := turn.Trouble(runErr)
	if blocked {
		// Wait for the provider, until the job expires. Give up after three
		// failures that may be the job's own fault.
		tag, err := tx.Exec(ctx, `UPDATE agent_jobs SET state='queued',claimed_at=NULL,failures=failures+$2,
 ready_at=now()+interval '30 seconds' WHERE id=$1 AND failures+$2<3`, j.id, blamed(j.suspect || j.tried))
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 1 {
			return "retry", j.settle(ctx, tx, "discarded")
		}
	}
	p.revision = rev
	state, result, disposition := "failed", "", "discarded"
	if runErr == nil && len(a.Proposals) == 0 {
		// Stage the entire result atomically. A rejected model output must
		// leave no memory suggestion or delivery behind.
		err = pgx.BeginFunc(ctx, tx, func(batch pgx.Tx) error {
			var e error
			switch p.kind {
			case "reflection":
				state = "done"
				if p.onboarding() {
					e = j.finishOnboarding(ctx, batch, a.Final)
				} else if p.version == "call-summary" {
					e = j.finishCallSummary(ctx, batch, s.schedule.zone, a.Final)
				} else if p.version == "call-picture" {
					e = j.finishPicture(ctx, batch, a.Final)
				} else if p.version == threadSummary {
					e = j.finishSummary(ctx, batch, a.Final)
				} else if p.memoryReview() {
					e = j.finishReview(ctx, batch, a.Final)
				} else {
					e = j.reflect(ctx, batch, a.Final)
				}
			default:
				if p.briefPlanner() {
					if e := s.resolveBrief(ctx, batch, p, j.topic); e != nil {
						return e
					}
				}
				if p.ranking() {
					if e := s.currentPriorities(ctx, batch, p, j.topic); e != nil {
						return e
					}
				}
				if p.classifiesDay() {
					state = "done"
					result, e = p.finishDay(ctx, batch, s.schedule.now().In(s.schedule.zone), a.Final)
					return e
				}
				if p.judgesRequests() {
					state = "done"
					return p.finishRequests(ctx, batch, s.schedule.now().In(s.schedule.zone), a.Final)
				}
				state, result, e = j.briefResult(a.Final)
			}
			return e
		})
		switch {
		case err == nil:
			disposition = "committed"
		case errors.Is(err, ErrWorkInvalid), errors.Is(err, ErrWorkChanged):
			state, result = "failed", ""
			if errors.Is(err, ErrWorkInvalid) {
				j.lost = []string{"answer"}
			}
		default:
			return "", err
		}
	}
	// A completed but invalid read-only answer gets one repair. Never
	// repeat an ambiguous provider call or revive a revoked assignment.
	if state == "failed" && p.onboarding() && errors.Is(err, ErrWorkInvalid) && runErr == nil {
		tag, e := tx.Exec(ctx, `UPDATE agent_jobs SET state='queued',claimed_at=NULL,ready_at=now(),
        inputs=inputs||'{"retryReport":true}'::jsonb WHERE id=$1 AND NOT inputs ? 'retryReport'`, j.id)
		if e != nil {
			return "", e
		}
		if tag.RowsAffected() == 1 {
			return "retry", j.settle(ctx, tx, "discarded")
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE agent_jobs SET state=$2,result=$3,claimed_at=NULL,updated_at=now(),
 inputs=CASE WHEN version IN ('setup-memory','setup-settings') THEN '{}'::jsonb ELSE inputs END WHERE id=$1`, j.id, state, result); err != nil {
		return "", err
	}
	outcome := "ok"
	switch state {
	case "queued":
		outcome = "retry"
	case "failed":
		outcome = "failed"
	}
	return outcome, j.settle(ctx, tx, disposition)
}
