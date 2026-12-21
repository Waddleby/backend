package chat

import (
	"context"
	"crypto/sha256"
	"errors"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Reminders do not need the inference slot. They can arrive during a long turn.
func (s *Store) Reminders(ctx context.Context) {
	learn := time.NewTimer(time.Minute)
	defer learn.Stop()
	expiry := time.NewTicker(15 * time.Second)
	defer expiry.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if _, err := s.dispatch(ctx, time.Now(), true); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("reminder", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-learn.C:
			if err := s.adapt(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("preferences", err)
			}
			learn.Reset(30 * time.Minute)
		case <-expiry.C:
			if err := s.releaseQuestions(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("area", err)
			}
			if err := s.resumeSnoozes(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("snooze", err)
			}
			if err := s.checkConnections(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("connections", err)
			}
			if _, err := s.db.Exec(ctx, "DELETE FROM chat_file_parts WHERE created_at<now()-interval '24 hours'"); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("uploads", err)
			}
			if err := s.followCommitments(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("commitments", err)
			}
			if err := s.expireMonitors(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("monitors", err)
			}
			if err := s.advancePlans(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("planning", err)
			}
			if err := s.advancePriceChecks(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("prices", err)
			}
			if err := s.advanceDocuments(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("documents", err)
			}
			if err := s.reviewProjects(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("reviews", err)
			}
			if err := s.prepareBriefs(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("preparation", err)
			}
			if err := s.morningBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("morning", err)
			}
			if err := s.namedBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("schedule", err)
			}
			if err := s.eveningBrief(ctx, time.Now()); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("evening", err)
			}
			if err := s.expireConnectors(ctx); err != nil && ctx.Err() == nil {
				s.Metrics.Warn("expiry", err)
			}
		case <-ticker.C:
		}
	}
}

// Schedules reserve a daily allowance. Count each actual connector
// attempt once, even when only part of a batch goes on to investigation.
const scheduledChecks = `(SELECT coalesce(sum(reserved),0) FROM chat_schedule_runs WHERE turn_id IS NOT NULL AND started_at >= $1)`
const checkCounts = scheduledChecks + `,
 count(*) FILTER (WHERE kind IN ('route','investigate','connector','critical') AND outcome<>'busy')`

const dueSchedule = ` FROM chat_schedules s JOIN topics t ON t.id=s.topic_id
 WHERE (s.assistant_check IS NULL OR (
 (SELECT initiative<>'Quiet' FROM chat_automation)
 AND NOT EXISTS(SELECT FROM chat_requests cr WHERE cr.topic_id=s.topic_id AND cr.state='pending' AND cr.proposal->>'tool'='ask_feedback')
 AND attention_allowed(coalesce(s.assistant_check->>'area',''),timezone(s.zone,$2::timestamptz),false)))
 AND (s.kind='reminder')=$1 AND s.due_at <= $2 AND t.state='active' AND (t.is_chat OR t.in_workspace)
 AND (s.expires_at IS NULL OR (s.expires_at>$2 AND s.checks_left>0 AND (SELECT initiative='Proactive' FROM chat_automation)))
 AND ($1 OR NOT EXISTS (SELECT FROM chat_entries busy WHERE busy.conversation=s.topic_id AND busy.state IN ('running','queued')
 AND NOT (busy.independent_research AND s.kind='research'
   AND NOT EXISTS(SELECT FROM task_plans WHERE schedule_id=s.id)
   AND NOT EXISTS(SELECT FROM scenario_checks WHERE schedule_id=s.id))))
 AND NOT (SELECT paused FROM chat_automation)
 AND (NOT EXISTS(SELECT FROM record_followups WHERE schedule_id=s.id) OR (SELECT initiative<>'Quiet' FROM chat_automation))
 AND (NOT s.document_update OR (SELECT initiative<>'Quiet' FROM chat_automation))
 AND (s.kind<>'monitor' OR (t.in_workspace AND t.codex_visible AND (SELECT initiative<>'Quiet' FROM chat_automation)
 AND EXISTS(SELECT FROM topic_monitors m WHERE m.schedule_id=s.id AND m.status='active' AND m.ends_at>$2 AND ` + monitorOpen + `)))
 AND ` + noStaleStep + `
 AND NOT EXISTS(SELECT FROM task_plans p WHERE p.schedule_id=s.id AND (p.deadline<=$2 OR (SELECT initiative='Quiet' FROM chat_automation)))
 AND (s.kind<>'research' OR (t.in_workspace AND t.codex_visible AND (SELECT initiative<>'Quiet' FROM chat_automation)))`

// Foreground work wins. Reserve the occurrence, move its clock and publish
// either the reminder or a hidden running turn in the same transaction.
func (s *Store) dispatch(ctx context.Context, now time.Time, reminder bool) (*Job, error) {
	return s.dispatchDue(ctx, now, reminder, false)
}

func (s *Store) dispatchDue(ctx context.Context, now time.Time, reminder, criticalOnly bool) (*Job, error) {
	policy := s.schedule
	if !reminder && policy.scheduleLimit == 0 && policy.connectorLimit == 0 {
		return nil, nil
	}
	var due bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+dueSchedule+") OR (NOT $1 AND NOT (SELECT paused FROM chat_automation) AND EXISTS(SELECT FROM connector_events WHERE state='queued' AND (retry_at IS NULL OR retry_at<=now()) AND triage NOT IN ('pending','checking')))", reminder, now).Scan(&due); err != nil || !due {
		return nil, err
	}
	var next *Job

	changed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockClock(ctx, tx); err != nil {
			return err
		}
		remaining := 0
		canSchedule, canCheckConnector := true, false
		if !reminder {
			local := now.In(policy.zone)
			midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, policy.zone)
			canCheckConnector = policy.connectorLimit != 0
			if canCheckConnector {
				var err error
				next, err = s.claimEvent(ctx, tx, policy, now, true)
				if err != nil || next != nil {
					changed = next != nil
					return err
				}
			}
			if criticalOnly {
				return nil
			}
			var schedules int
			if err := tx.QueryRow(ctx, "SELECT "+scheduledChecks, midnight).Scan(&schedules); err != nil {
				return err
			}
			remaining = policy.scheduleLimit - schedules
			canSchedule = remaining > 0
			if !canSchedule && !canCheckConnector {
				return nil
			}
		}
		var id, topic, detail, cadence, zone, msg, kind, stopWhen string
		var scheduled, anchor time.Time
		var main, editingDocuments, reviewing bool
		var parts []string
		err := tx.QueryRow(ctx, `SELECT s.id::text,s.topic_id::text,s.detail,s.cadence,s.zone,s.due_at,s.anchor,t.is_chat,s.kind,s.stop_when,s.research_parts,s.document_update,s.project_review,gen_random_uuid()::text`+
			dueSchedule+" AND $3 ORDER BY s.due_at,s.id LIMIT 1", reminder, now, canSchedule).Scan(&id, &topic, &detail, &cadence, &zone, &scheduled, &anchor, &main, &kind, &stopWhen, &parts, &editingDocuments, &reviewing, &msg)
		if errors.Is(err, pgx.ErrNoRows) {
			if canCheckConnector {
				next, err = s.claimEvent(ctx, tx, policy, now, false)
				changed = next != nil
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		if reminder {
			// Suppress overdue or superseded document reminders before
			// reserving an occurrence, including after long pauses.
			tag, err := tx.Exec(ctx, `UPDATE chat_schedules sc SET cancelled=true,due_at=NULL,rev=rev+1
                WHERE sc.id=$1 AND EXISTS(SELECT FROM record_followups WHERE schedule_id=sc.id)
                  AND (NOT `+recordAlertCurrent+` OR NOT EXISTS(SELECT FROM record_followups WHERE schedule_id=sc.id AND cutoff>$2))`, id, now)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				changed = true
				return publishWork(ctx, tx)
			}
		}
		if reviewing {
			facts, err := currentReview(ctx, tx, topic, id)
			if err != nil {
				return err
			}
			if len(facts) == 0 {
				if err = cancelReview(ctx, tx, id); err != nil {
					return err
				}
				changed = true
				return publishWork(ctx, tx)
			}
		}
		if kind == "research" {
			tag, err := tx.Exec(ctx, `UPDATE chat_schedules s SET cancelled=true,due_at=NULL,rev=rev+1
				WHERE s.id=$1 AND s.rev=1 AND NOT EXISTS(SELECT FROM chat_schedule_links WHERE schedule_id=$1)
 AND NOT EXISTS(SELECT FROM topics rt WHERE rt.id=s.topic_id AND `+delegatedResearch+`)
 AND NOT EXISTS(SELECT FROM task_plans WHERE schedule_id=$1) AND NOT EXISTS(SELECT FROM scenario_checks WHERE schedule_id=$1)`, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 0 {
				// Legacy idle scans had no confirming chat turn.
				changed = true
				return publishWork(ctx, tx)
			}
		}
		loc, err := time.LoadLocation(zone)
		if err != nil {
			return err
		}
		dueAt := nextOccurrence(anchor, now, cadence, loc)
		// A lost result must never replay the same occurrence. Reserve a
		// conservative next check now and refine it with the observed value.
		if kind == "monitor" {
			dueAt = new(now.Add(24 * time.Hour))
		}
		var alreadyRun bool
		err = tx.QueryRow(ctx, `UPDATE chat_schedules SET due_at=$2,checks_left=greatest(0,checks_left-1),rev=rev+1 WHERE id=$1
			RETURNING EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND scheduled_for=$3)`,
			id, dueAt, scheduled).Scan(&alreadyRun)
		if err != nil {
			return err
		}
		changed = true
		if alreadyRun {
			// Repair a pre-fix DST duplicate under the clock lock. Retrying the
			// reservation would roll back the advance and block later schedules.
			return publishWork(ctx, tx)
		}
		if reminder {
			open, e := attentionAllowed(ctx, tx, topic, "", now.In(policy.zone), true)
			if e != nil {
				return e
			}
			if policy.quiet(now) || !open {
				if _, err = tx.Exec(ctx, "INSERT INTO chat_schedule_runs(id,schedule_id,scheduled_for,started_at,detail,outcome) VALUES($1,$2,$3,$4,$5,'deferred')", msg, id, scheduled, now, detail); err != nil {
					return err
				}
				reason := "quiet_hours"
				if !open {
					reason = "area_hours"
				}
				if err = recordNotice(ctx, tx, msg, "reminder", "deferred", reason, nil); err != nil {
					return err
				}
				if err = holdForBrief(ctx, tx, msg, "schedule", topic, detail, nil); err != nil {
					return err
				}
				return publishWork(ctx, tx)
			}
			if _, err = appendMessage(ctx, tx, topic, msg, detail, nil, nil); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO chat_schedule_runs(id,schedule_id,detail,scheduled_for,started_at,outcome,message_id)
    VALUES($5,$1,$2,$3,$4,'delivered',$5)`, id, detail, scheduled, now, msg)
			if err != nil {
				return err
			}
			if err = recordNotice(ctx, tx, msg, "reminder", "delivered", "due", &msg); err != nil {
				return err
			}
			return queueAlert(ctx, tx, msg, "update")
		}
		if _, err = tx.Exec(ctx, `INSERT INTO messages(id,topic_id,author,body,quiet) VALUES($1,$2,'system',$3,true)`, msg, topic, detail); err != nil {
			return err
		}
		seq, err := publish(ctx, tx, msg, nil)
		if err != nil {
			return err
		}
		var lease time.Time
		// Only standalone public briefs are independent. A task, scenario,
		// monitor or other scheduled job still owns the conversation lease.
		var independent bool
		if err = tx.QueryRow(ctx, `INSERT INTO chat_entries(message_id,seq,state,claimed_at,run_started,independent_research)
           VALUES($1,$2,'running',now(),now(),$3 AND NOT EXISTS(SELECT FROM task_plans WHERE schedule_id=$4)
             AND NOT EXISTS(SELECT FROM scenario_checks WHERE schedule_id=$4))
           RETURNING claimed_at,independent_research`, msg, seq, kind == "research", id).Scan(&lease, &independent); err != nil {
			return err
		}
		// Reserve the entire group before handing off any work. A limited
		// day still permits a single search using the original complete brief.
		if len(parts) > 0 {
			var upcoming int
			var constrained bool
			err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM chat_schedules q JOIN topics t ON t.id=q.topic_id
 WHERE q.id<>$1 AND NOT q.cancelled AND NOT q.superseded AND q.kind<>'reminder'
 AND t.state='active' AND q.due_at<$2),
 (SELECT learn FROM attention_settings) AND EXISTS(SELECT FROM research_signals WHERE topic_id=$3 AND prefer_brief)`,
				id, nextDayStart(now.In(policy.zone)), topic).Scan(&upcoming, &constrained)
			if err != nil {
				return err
			}
			parts = budgetResearch(parts, remaining, upcoming, constrained)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO chat_schedule_runs(schedule_id,detail,scheduled_for,started_at,outcome,turn_id,reserved,limits_rev)
    VALUES($1,$2,$3,$4,'running',$5,$6,(SELECT limits_rev FROM topics WHERE id=$7))`, id, detail, scheduled, now, msg, len(parts)+1, topic); err != nil {
			return err
		}
		next = &Job{independentResearch: independent, seq: seq, id: msg, topic: topic, scheduled: true, editingDocuments: editingDocuments, main: main, zone: zone, lease: lease, asOf: now, research: kind == "research"}
		if kind == "monitor" {
			next.research = true
			next.monitor = &WebMonitor{}
		}
		if next.research {
			next.parts = parts
			changed = true
		}
		if err := next.scheduledHistory(ctx, tx, loc, detail, stopWhen); err != nil {
			return err
		}
		return next.resumeParts(ctx, tx, id)
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.changes.notify()
	}
	return next, nil
}

// Rebuild from the reserved occurrence on recovery, including its task
// instructions. A change in the research scope also changes the input hash.
func (j *Job) scheduledHistory(ctx context.Context, tx pgx.Tx, loc *time.Location, detail, stopWhen string) error {
	var loadErr error
	j.limits, j.limitsRev, loadErr = loadLimits(ctx, tx, j.topic)
	if loadErr != nil {
		return loadErr
	}
	if j.monitor != nil {
		return j.monitorHistory(ctx, tx)
	}
	if j.editingDocuments {
		var err error
		j.history, _, err = readEditBatch(ctx, tx, j)
		return err
	}
	if !j.research && !j.main {
		if err := j.reviewHistory(ctx, tx); err != nil || j.reviewID != "" {
			return err
		}
	}
	if j.main && !j.research {
		if err := tx.QueryRow(ctx, `SELECT sc.assistant_check FROM chat_schedule_runs r JOIN chat_schedules sc ON r.schedule_id=sc.id WHERE r.turn_id=$1`, j.id).Scan(&j.check); err != nil {
			return err
		}
		if j.check != nil {
			if len(j.check.Routes) == 0 {
				return ErrWorkInvalid
			}
			j.check.prior, loadErr = j.check.earlierDecisions(ctx, tx, j.topic, loc)
			if loadErr != nil {
				return loadErr
			}
			j.history = []line{{Author: "owner", Body: j.check.prompt(j.asOf.In(loc))}}
			return nil
		}
	}
	now, zone := j.asOf, j.zone
	prompt := "Scheduled check at " + now.In(loc).Format(time.RFC3339) + " (" + zone + "). Complete this work using available context and explicitly permitted MCP reads if needed. Never claim a check you did not perform. If already resolved or there is no useful update, reply exactly NO_UPDATE. Otherwise give the useful follow-up directly. Task: " + detail
	if j.research {
		if err := j.priceHistory(ctx, tx, loc); err != nil || j.priceCheck != nil {
			return err
		}
		var proactive bool
		if err := tx.QueryRow(ctx, "SELECT initiative='Proactive' FROM chat_automation").Scan(&proactive); err != nil {
			return err
		}
		scope := "Focus on the most useful immediate decision. Give a short recommendation with at most three options. Skip adjacent investigations."
		if proactive {
			scope = "Cover the planned decision and at most one closely related tradeoff that would change the next step."
		}
		j.history = []line{{Author: "owner", Body: "Date: " + now.In(loc).Format(time.DateOnly) + ". " + scope + " Public brief: " + detail + j.limits.publicScope()}}
		return nil
	}
	if stopWhen != "" {
		j.checkBack = true
		prompt += "\nReassess the current topic goal, progress, unanswered questions, next step and open tasks against recent messages. Suggest one concrete next step only if something meaningful changed. No external actions. Stop condition: " + stopWhen + ". If resolved, obsolete, cancelled, or there is no good reason to revisit this, reply exactly NO_UPDATE. Only if a later check may materially help, reply exactly CHECK_AGAIN to revisit tomorrow. Otherwise give the useful update and stop."
	}

	var err error
	j.history, err = j.followupHistory(ctx, tx, prompt)
	return err
}

func (j *Job) followupHistory(ctx context.Context, tx pgx.Tx, prompt string) ([]line, error) {
	if err := j.loadWorkflow(ctx, tx); err != nil {
		return nil, err
	}
	if j.workflow != nil {
		return []line{{Author: "owner", Body: j.workflow.prompt()}}, nil
	}
	if j.setupRole != "" {
		return j.setupHistory(ctx, tx)
	}
	workspace, err := j.context(ctx, tx)
	if err != nil {
		return nil, err
	}
	if j.meeting() {
		return []line{{Author: "owner", Body: "Summarize the supplied meeting transcript."}}, nil
	}
	return prior(ctx, tx, j.topic, j.seq, prompt, workspace)
}

// A rejected attempt hasn't used the provider. Rebuild the scoped history
// at the original sequence so a retry respects intervening deletions.
func (s *Store) retryHistory(ctx context.Context, j *Job) ([]line, error) {
	history := j.history
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var running bool
		if err := tx.QueryRow(ctx, "SELECT state='running' FROM chat_entries WHERE message_id=$1", j.id).Scan(&running); err != nil {
			return err
		}
		if !running {
			return ErrWorkChanged
		}
		if err := j.checkLimits(ctx, tx); err != nil {
			return err
		}
		if j.reviewID != "" {
			facts, err := currentReview(ctx, tx, j.topic, j.reviewID)
			if err == nil && len(facts) == 0 {
				return ErrWorkChanged
			}
			return err
		}
		if j.monitor != nil {
			return j.checkMonitor(ctx, tx)
		}
		if j.editingDocuments {
			var err error
			history, _, err = readEditBatch(ctx, tx, j)
			if err != nil {
				return err
			}
			if history[0].Body != j.history[0].Body {
				return ErrWorkChanged
			}
			return nil
		}
		if j.check != nil {
			return nil
		}
		if !j.research {
			var err error
			history, err = j.followupHistory(ctx, tx, j.history[len(j.history)-1].Body)
			return err
		}
		return nil
	})
	return history, err
}

func (s *Store) finishScheduled(ctx context.Context, tx pgx.Tx, j *Job, body string, quiet bool) error {
	if err := j.checkLimits(ctx, tx); errors.Is(err, errNewInput) {
		j.reason = "superseded"
		j.comparisons = nil
		body = "NO_UPDATE"
	} else if err != nil {
		return err
	}
	var reviewFacts []ReviewItem
	var focus *ReviewItem
	if j.reviewID != "" {
		facts, err := currentReview(ctx, tx, j.topic, j.reviewID)
		reviewFacts = facts
		if err != nil {
			return err
		}
		if len(facts) == 0 || len(j.proposals) != 0 || len(body) > 1600 {
			body = "NO_UPDATE"
			j.reason = "superseded"
		} else {
			if saved, e := saveMilestones(ctx, tx, j.topic, body, facts); e != nil {
				return e
			} else if saved {
				body = "NO_UPDATE"
				j.reason = "prepared"
			} else if queued, e := s.investigatePrice(ctx, tx, body, facts); e != nil {
				return e
			} else if queued {
				body = "NO_UPDATE"
				j.reason = "prepared"
			} else if saved, e := savePreparation(ctx, tx, j.reviewID, body, facts); e != nil {
				return e
			} else if saved {
				body = "NO_UPDATE"
				j.reason = "prepared"
			} else if again, e := revisitReview(ctx, tx, j.reviewID, body, facts); e != nil {
				return e
			} else if again {
				body = "NO_UPDATE"
				j.reason = "revisit"
			}
			if intervention := managedIntervention(body, facts); intervention != "" {
				body = intervention
			} else {
				body, focus = reviewSelection(body, facts)
			}
			if focus != nil && focus.Kind == "dependency" {
				if _, err = tx.Exec(ctx, `UPDATE project_reviews SET focus=$2,rev=rev+1 WHERE schedule_id=$1`, j.reviewID, focus.ID); err != nil {
					return err
				}
			}
		}
	}
	if j.editingDocuments {
		return j.finishEdits(ctx, tx, body)
	}
	var question *agenttools.Proposal
	var promises []pendingPromise
	if j.check != nil && j.reason != "superseded" {
		latest, e := j.check.earlierDecisions(ctx, tx, j.topic, s.schedule.zone)
		if e != nil {
			return e
		}
		if !slices.Equal(latest, j.check.prior) {
			body = "NO_UPDATE"
		}
		raw := body
		body, question = j.check.render(body)
		// When the timer wins but the provider is still generating the file,
		// keep this same occurrence eligible for a late event and one retry.
		if j.check.Meet != nil && j.check.waitingForTranscript.Load() && !j.check.read.Load() && j.reason == "" {
			if _, err := tx.Exec(ctx, `UPDATE chat_schedules s SET due_at=$2, rev=rev+1
              FROM chat_schedule_runs r WHERE r.turn_id=$1 AND r.schedule_id=s.id AND NOT s.cancelled AND s.due_at IS NULL
              AND NOT EXISTS (SELECT FROM chat_schedule_runs old WHERE old.schedule_id=s.id AND old.id<>r.id)`, j.id, s.schedule.now().Add(30*time.Minute)); err != nil {
				return err
			}
		}
		if j.check.Calendar != "" && body != "NO_UPDATE" {
			promises = j.check.meetingPromises(raw, s.schedule.now().In(s.schedule.zone))
			if j.check.Series != "" {
				for i := range promises {
					promises[i].Slot = j.check.Slot
				}
				if err := j.check.keepMeeting(ctx, tx, j.id, raw, s.schedule.zone); err != nil {
					return err
				}
			}
		}
	}
	if j.monitor != nil && j.reason != "superseded" {
		var err error
		body, err = j.recordObservation(ctx, tx, body)
		if err != nil {
			return err
		}
	}
	if j.priceCheck != nil && j.reason != "superseded" {
		var err error
		body, err = j.recordQuote(ctx, tx, body)
		if err != nil {
			return err
		}
	}
	if j.research && j.monitor == nil && j.priceCheck == nil {
		var c *agenttools.Comparison
		body, c = splitComparison(body)
		j.comparisons = appendComparison(j.comparisons, c)
		body = projectedResults(body, j.comparisons, j.limits)
	}
	hash := sha256.Sum256([]byte(body))
	var duplicate, planned, stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM task_plans WHERE schedule_id=r.schedule_id),EXISTS(SELECT FROM plan_readiness p WHERE p.schedule_id=r.schedule_id AND (`+staleStep+` OR (SELECT paused OR initiative='Quiet' FROM chat_automation))),EXISTS(SELECT FROM chat_schedule_runs previous LEFT JOIN messages m ON previous.message_id=m.id
   WHERE previous.schedule_id=r.schedule_id AND coalesce(previous.result_hash=$3,m.body=$2,false) AND previous.started_at>=r.started_at-interval '7 days')
   FROM chat_schedule_runs r WHERE turn_id=$1 AND outcome='running'`, j.id, body, hash[:]).Scan(&planned, &stale, &duplicate)
	if err != nil {
		return err
	}
	if j.monitor != nil {
		duplicate = false
	}
	var result *string
	outcome := "silent"
	var release *time.Time
	if stale {
		body = "NO_UPDATE"
		j.reason = "superseded"
	}
	discretionary := planned || j.checkBack || j.research || j.reviewID != ""
	if j.checkBack {
		var active bool
		err = tx.QueryRow(ctx, `SELECT NOT s.cancelled AND expires_at>now() AND (SELECT initiative='Proactive' FROM chat_automation)
   FROM chat_schedules s JOIN chat_schedule_runs r ON r.schedule_id=s.id WHERE r.turn_id=$1`, j.id).Scan(&active)
		if err != nil {
			return err
		}
		if !active {
			body = "NO_UPDATE"
			j.reason = "expired"
		}
		if strings.TrimSpace(body) == "CHECK_AGAIN" {
			tag, err := tx.Exec(ctx, `UPDATE chat_schedules s SET due_at=greatest(r.scheduled_for,now())+interval '24 hours',rev=rev+1
   FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.turn_id=$1 AND s.checks_left>0
   AND greatest(r.scheduled_for,now())+interval '24 hours'<s.expires_at AND NOT s.cancelled`, j.id)
			if err != nil {
				return err
			}
			j.reason = "check_limit"
			if tag.RowsAffected() == 1 {
				j.reason = "check_again"
			}
			body = "NO_UPDATE"
		}
	}
	learned := false
	open, e := attentionAllowed(ctx, tx, j.topic, "", s.schedule.now().In(s.schedule.zone), false)
	if e != nil {
		return e
	}
	if j.check != nil {
		open, e = attentionAllowed(ctx, tx, j.topic, j.check.Area, s.schedule.now().In(s.schedule.zone), false)
		if e != nil {
			return e
		}
	}
	silentDelivery := j.check != nil && quiet && open
	quiet = quiet && !silentDelivery || !open
	if discretionary && !quiet {
		now := s.schedule.now()
		limited, err := s.schedule.limited(ctx, tx, now)
		if err != nil {
			return err
		}
		morning := s.schedule.nextMorning(now)
		// Re-read timing feedback at publication. A review near a deadline,
		// requested research and explicit schedules retain their normal timing.
		if !limited && len(reviewFacts) > 0 {
			signals, err := recentResearch(ctx, tx, j.topic)
			if err != nil {
				return err
			}
			learned = signals.Brief && !slices.ContainsFunc(reviewFacts, func(f ReviewItem) bool {
				return f.Due != nil && !f.Due.After(morning)
			})
		}
		if limited || learned {
			release = &morning
		}
	}
	if !duplicate && strings.TrimSpace(body) != "NO_UPDATE" {
		if j.research && j.monitor == nil && j.priceCheck == nil {
			if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET source_links=research_links($2) WHERE turn_id=$1 AND outcome='running'", j.id, body); err != nil {
				return err
			}
		}
		if len(j.comparisons) > 0 {
			if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET comparisons=$2 WHERE turn_id=$1 AND outcome='running'", j.id, j.comparisons); err != nil {
				return err
			}
		}
		if quiet || release != nil {
			j.reason = "quiet_hours"
			if !open {
				j.reason = "area_hours"
			}
			if learned {
				j.reason = "research_brief"
			} else if release != nil {
				j.reason = "update_limit"
			}
			var run string
			if err := tx.QueryRow(ctx, "UPDATE chat_schedule_runs SET outcome='deferred',result_hash=$2 WHERE turn_id=$1 AND outcome='running' RETURNING id::text", j.id, hash[:]).Scan(&run); err != nil {
				return err
			}
			if err := recordNotice(ctx, tx, run, "schedule", "deferred", j.reason, nil); err != nil {
				return err
			}
			if err := holdForBrief(ctx, tx, run, "schedule", j.topic, body, release); err != nil {
				return err
			}
			if err := queuePromises(ctx, tx, run, promises); err != nil {
				return err
			}
			return publishWork(ctx, tx)
		}
		id := newID()
		if _, err := appendMessage(ctx, tx, j.topic, id, body, nil, &j.id); err != nil {
			return err
		}
		if err := savePromises(ctx, tx, j.topic, id, "", promises); err != nil {
			return err
		}
		if question != nil {
			if _, err = tx.Exec(ctx, `INSERT INTO chat_requests(topic_id,message_id,proposal,target_rev) VALUES($1,$2,$3,0)`, j.topic, id, question); err != nil {
				return err
			}
		}
		if focus != nil && focus.Related != "" && focus.Related != j.topic {
			if err = linkTopic(ctx, tx, id, focus.Related); err != nil {
				return err
			}
		}
		if j.research || planned {
			if err := saveResearch(ctx, tx, j.id, id, body); err != nil {
				return err
			}
		}
		if discretionary {
			if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET notice_at=now() WHERE turn_id=$1", j.id); err != nil {
				return err
			}
		}
		if !silentDelivery {
			if err = queueAlert(ctx, tx, id, "update"); err != nil {
				return err
			}
		}
		outcome, result = "delivered", &id
	} else {
		if duplicate {
			j.reason = "duplicate"
		} else if j.reason == "" {
			j.reason = "no_update"
		}
		if err := publishWork(ctx, tx); err != nil {
			return err
		}
	}
	var run string
	if err = tx.QueryRow(ctx, "UPDATE chat_schedule_runs SET outcome=$2,message_id=$3 WHERE turn_id=$1 RETURNING id::text", j.id, outcome, result).Scan(&run); err != nil {
		return err
	}
	if result != nil && planned {
		if err := completePlan(ctx, tx, run, *result); err != nil {
			return err
		}
	}
	return recordNotice(ctx, tx, run, "schedule", outcome, j.reason, result)
}

// A single pass still receives the entire approved brief. Parallel work
// must leave a slot for each other scheduled check due today. Decide once
// under the clock lock so recovery reuses the persisted reservation.
func budgetResearch(parts []string, remaining, upcoming int, preferBrief bool) []string {
	if preferBrief || remaining-upcoming < len(parts)+1 {
		return nil
	}
	return parts
}
