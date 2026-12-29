package chat

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

type resultLookup func(context.Context, string, bool) (turn.Answer, bool, error)

type orphan struct {
	ID, Job, Kind string
	Lease         time.Time
	Revision      inputRevision
}

// Recovery snapshots the prior worker's open admissions before accepting new
// ones. The returned loop belongs to the worker group. It never starts a new
// model call. A partial parallel report cannot substitute for the final answer.
func (s *Store) Recovery(ctx context.Context, lookup resultLookup) (func() error, error) {
	rows, err := s.db.Query(ctx, `SELECT id,job_id::text,kind,lease_at,inputs FROM inference_attempts
	WHERE disposition='' AND lease_at>now()-interval '3 minutes' AND kind NOT IN ('part','merge','triage')
	ORDER BY (kind='critical') DESC,started_at`)
	if err != nil {
		return nil, err
	}
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByPos[orphan])
	if err != nil {
		return nil, err
	}
	return func() error {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for len(pending) > 0 && ctx.Err() == nil {
			next := pending[:0]
			for _, o := range pending {
				if ctx.Err() != nil {
					return nil
				}
				read, stop := context.WithTimeout(ctx, 2*time.Second)
				answer, found, err := lookup(read, o.ID, !o.Revision.NoTools && (o.Kind == "chat" || o.Kind == "task"))
				stop()
				if found {
					err = s.recoverOne(ctx, o, answer, err)
					if err == nil {
						continue
					}
					s.Metrics.Warn("recovery", err)
				} else if err != nil && ctx.Err() == nil {
					s.Metrics.Warn("recovery_lookup", err)
				}
				if time.Since(o.Lease) < 3*time.Minute {
					next = append(next, o)
				}
			}
			pending = next
			if len(pending) == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
			}
		}
		return nil
	}, nil
}

func (s *Store) recoverOne(ctx context.Context, o orphan, a turn.Answer, readErr error) error {
	cleanMetrics(&a.Metrics)
	var recovered bool
	var operation, result string
	var finished *Job
	err := s.withClock(ctx, "recovery", func(tx pgx.Tx) error {
		outcome := "returned"
		if readErr != nil {
			outcome = "failed"
		}
		tag, err := tx.Exec(ctx, `UPDATE inference_attempts SET recovered=true,outcome=$2,metrics=metrics||$3::jsonb,steps=$4,
		 finished_at=coalesce(finished_at,now()) WHERE id=$1 AND disposition='' AND lease_at>now()-interval '3 minutes'`, o.ID, outcome, a.Metrics, traceSteps(a.Steps))
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		recovered = true
		operation, result = "settlement", "discarded"
		if o.event() {
			operation = "event"
		}
		j, err := s.restore(ctx, tx, o)
		if j != nil && j.event && errors.Is(err, ErrWorkChanged) {
			// We still own this lease, but a read was withdrawn or the
			// configured scope changed. Retire the exact batch now.
			readErr, err = err, nil
		}
		if errors.Is(err, ErrWorkChanged) || errors.Is(err, pgx.ErrNoRows) || j == nil && err == nil {
			_, err = tx.Exec(ctx, "UPDATE inference_attempts SET disposition='discarded' WHERE id=$1", o.ID)
			return err
		}
		if err != nil {
			return err
		}
		j.attempt = o.ID
		inputs, err := j.revision(j.history)
		if err != nil {
			return err
		}
		stale := inputs.Hash != o.Revision.Hash
		if j.private != nil {
			if stale && readErr == nil {
				// A verified result for the old assignment cannot settle a
				// newer correction. Reclaim the corrected revision as usual.
				readErr = ErrWorkChanged
				if prev := o.Revision.WorkerRevision; o.Kind == "worker" && prev > 0 && j.private.revision > prev {
					readErr = errNewInput
				}
			}
			result, err = s.finishPrivate(ctx, tx, j, a, readErr)
			finished = j
			return err
		}
		if j.event {
			if errors.Is(readErr, ErrWorkChanged) {
				result = "failed"
				if _, err = tx.Exec(ctx, `UPDATE connector_events SET state='failed',finished_at=now(),body='',reason='recovery_stale' WHERE batch_id=$1 AND state='running' AND started_at=$2`, o.Job, o.Lease); err != nil {
					return err
				}
				if err = j.settle(ctx, tx, "discarded"); err != nil {
					return err
				}
			} else if _, blocked := turn.Trouble(readErr); blocked {
				if result, err = s.holdEvents(ctx, tx, j); err != nil {
					return err
				}
			} else {
				var decisions map[string]decision
				if !stale && readErr == nil {
					decisions = classify(j.events, a.Final)
				}
				if result, err = s.finishEvents(ctx, tx, j, a, decisions, false, lostOutcome(readErr)); err != nil {
					return err
				}
			}
			return publishWork(ctx, tx)
		}
		result = turnSettlement(a.Final)
		j.metrics = a.Metrics
		j.refused = confirmedFailure(readErr)
		j.unasked = notRun(readErr)
		_, blocked := turn.Trouble(readErr)
		j.busy = !blocked
		if j.retryCallback() {
			result = "retry"
			return j.requeue(ctx, tx, readErr)
		}
		if errors.Is(readErr, turn.ErrOverloaded) {
			if j.retryOverload(readErr) {
				result = "retry"
				return j.requeue(ctx, tx, readErr)
			}
			result, j.reason = "failed", "overloaded"
			return s.finishTurn(ctx, tx, j, "")
		}
		j.proposals = a.Proposals
		j.accepted = append(j.accepted, a.Accepted...)
		if stale || readErr != nil {
			result, j.reason = "discarded", "recovery_stale"
			return s.finishTurn(ctx, tx, j, "")
		}
		if j.check != nil {
			// A scheduled check's read receipts, transcript and retry evidence
			// live only in its worker. Never infer a quiet result from their loss.
			result, j.reason = "discarded", "recovery_evidence"
			return s.finishTurn(ctx, tx, j, "")
		}
		if j.research {
			if _, err := mergeResearch(ctx, tx, j.id, a.Sites, a.Queries); err != nil {
				return err
			}
		}
		// A stale proposal may be rejected after earlier tools have run. Roll
		// back the whole batch before deciding the fate of the original turn.
		err = pgx.BeginFunc(ctx, tx, func(batch pgx.Tx) error { return s.finishTurn(ctx, batch, j, a.Final) })
		if errors.Is(err, errNewInput) && !j.scheduled && j.overflowAt == 0 {
			result = "retry"
			return j.requeue(ctx, tx, err)
		}
		if errors.Is(err, ErrWorkChanged) || errors.Is(err, ErrWorkInvalid) || errors.Is(err, ErrWorkBusy) || errors.Is(err, errNewInput) {
			result, j.reason = "discarded", "recovery_stale"
			return s.finishTurn(ctx, tx, j, "")
		}
		return err
	})
	// A broker result can outlive its lease. Only the worker that committed
	// the recovery owns the notification and the resulting job outcome.
	if err == nil && recovered {
		s.Metrics.Count("recovery", "recovered")
		if result != "" {
			s.Metrics.Count(operation, result)
		}
		if finished != nil {
			s.reportLost(finished)
		}
		s.changes.notify()
	}
	return err
}

func (o orphan) event() bool {
	return o.Kind == "critical" || o.Kind == "connector" || o.Kind == "route" || o.Kind == "investigate"
}

func (s *Store) restore(ctx context.Context, tx pgx.Tx, o orphan) (*Job, error) {
	v := o.Revision
	j := &Job{id: o.Job, lease: o.Lease, asOf: v.At, zone: v.Zone, seq: v.Sequence, interactive: v.Interactive, overflowAt: v.Overflow,
		event: o.event(), scheduled: o.Kind == "schedule" || o.Kind == "research",
		research: o.Kind == "research", checkBack: v.CheckBack, noResearch: !s.schedule.scheduledAI}
	switch o.Kind {
	case "worker", "morning", "reflection", "meeting", "preparation":
		return s.readPrivate(ctx, tx, j.id, j.lease)
	}
	if err := j.active(ctx, tx); err != nil {
		return nil, err
	}
	if j.event {
		job, err := s.readBatch(ctx, tx, s.schedule, j.asOf, o.Kind == "critical", j.id)
		if err != nil || job == nil {
			return job, err
		}
		if job.kind(turn.Request{}) != o.Kind || job.investigation != nil && !job.investigation.restore(o.Revision.Reads) {
			return job, ErrWorkChanged
		}
		return job, nil
	}
	var seq int64
	err := tx.QueryRow(ctx, `SELECT m.topic_id::text,t.is_chat,coalesce(task.id::text,''),coalesce(r.response_seq,e.seq),coalesce(cb.action,''),e.retried,e.independent_research,coalesce(e.setup_role::text,''),`+turnInput+turnSource+
		` JOIN topics t ON t.id=m.topic_id WHERE e.message_id=$1 AND t.state='active' AND `+eligibleTurn, j.id).Scan(&j.topic, &j.main, &j.task, &seq, &j.callback, &j.retried, &j.independentResearch, &j.setupRole, &j.owner)
	if err != nil {
		return nil, err
	}
	if seq != j.seq {
		return nil, ErrWorkChanged
	}
	if j.scheduled {
		var detail, stopWhen, kind string
		if err = tx.QueryRow(ctx, `SELECT r.detail,s.stop_when,s.document_update,s.kind FROM chat_schedule_runs r JOIN chat_schedules s ON r.schedule_id=s.id
			WHERE r.turn_id=$1 AND r.outcome='running' AND NOT s.cancelled AND s.zone=$2 AND r.detail=s.detail
			AND `+noStaleStep+` AND `+currentLimits+` AND (s.expires_at IS NULL OR s.expires_at>now()) AND NOT (SELECT paused FROM chat_automation)`, j.id, v.Zone).Scan(&detail, &stopWhen, &j.editingDocuments, &kind); err != nil {
			return nil, err
		}
		if kind == "monitor" {
			j.monitor = &WebMonitor{}
		}
		loc, err := time.LoadLocation(v.Zone)
		if err != nil {
			return nil, err
		}
		return j, j.scheduledHistory(ctx, tx, loc, detail, stopWhen)
	}
	if err := j.loadConversation(ctx, tx); err != nil {
		return nil, err
	}
	if len(v.Initial) > 0 {
		rows, err := tx.Query(ctx, inputQuery+" LIMIT 32", j.lane(), j.seq, j.seq, j.id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for len(j.accepted) < len(v.Initial) && rows.Next() {
			var u turn.Update
			if err := rows.Scan(&u.Seq, &u.Body, &u.Note); err != nil {
				return nil, err
			}
			if !j.coalesce(u) {
				break
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if !slices.Equal(v.Initial, j.accepted) {
			return nil, ErrWorkChanged
		}
	}
	return j, nil
}
