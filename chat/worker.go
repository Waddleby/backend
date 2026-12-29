package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/turn"
	"waddleby.local/waddleby/widget"
)

type line = turn.Line

// Job is a claimed conversation turn. Its inputs are rechecked at commit.
type Job struct {
	workflow                     *workflowRun
	side                         string
	resume                       string
	returnDepth                  int
	knowledgeSnapshot            []string
	matterSnapshot               []string
	voiceRequest                 bool
	call                         string // The conversation of a spoken request, instead of its topic.
	accounts                     map[string]turn.ToolAccount
	setupRole                    string
	setupNotes                   []string
	independentResearch          bool
	profileRefs, profileVersions []string
	wishRefs                     []string // Saved wishes in the prompt.
	identityRev                  int64
	attentionRev                 int64
	questions                    []openQuestion
	day                          *DayPlan
	records                      []turn.SnapshotItem
	reviewID                     string
	priceCheck                   *agenttools.QuoteRequest
	scenarios                    []ProjectScenario
	costVersions                 map[string]int64
	limitsRev                    int64
	limits                       ProjectLimits
	monitor                      *WebMonitor
	observedMonitors             []WebMonitor
	comparisons                  []agenttools.Comparison
	observedWatches              []SignalSource
	editingDocuments             bool
	projectWork                  []projectWork
	links                        []Link
	file                         *turn.Attachment
	private                      *privateJob
	lease, asOf                  time.Time
	attempt                      string
	critical                     bool
	workerRevs                   map[string]int64
	callback                     string
	routes                       map[string]eventTarget
	commitmentRevs               map[string]int64
	documentRevs                 map[string]int64
	team                         bool
	saved                        teamState
	notes                        string // Research that no report covers. The document keeps it.
	parts                        []string
	connectors                   []connector.Account
	event                        bool
	stage                        turn.ConnectorStage
	investigation                *investigation
	memoryVersion                int64
	events                       []wakeItem
	names                        handles
	checkBack                    bool
	metrics                      turn.Metrics
	reason                       string
	seq                          int64
	accepted                     []int64
	overflowAt                   int64
	meetingWork                  []pendingPromise
	owner                        string
	research, noResearch         bool
	called                       bool // Research that a caller asked for.
	retried                      bool
	lost                         []string // Parts of a finished answer that a check refused.
	refused                      bool     // The provider itself reported that this turn failed.
	unasked                      bool     // The provider gave no answer and none can still arrive.
	busy                         bool     // No slot was free. The provider was never asked.
	suspect                      bool     // The provider worked until this turn and may fail only for it.
	tried                        bool     // A probe had just been answered when this turn was refused.
	probe                        turn.Role
	probeScope                   string
	admissionExpired             bool
	interactive                  bool
	scheduled                    bool
	check                        *assistantCheck
	cards                        map[string]*widget.Widget
	browse                       *browserRun
	browserRuns                  []string
	browsed                      []string
	fact                         bool
	zone                         string
	scheduleRevs                 map[string]int64
	consulted                    []string
	id, topic                    string
	began                        time.Time
	beside                       bool // It left its conversation and has a lane of its own.
	release                      func()
	running                      []string // Replies beside this conversation.
	main                         bool
	task                         string
	targets                      map[string]int64
	taskTargets                  map[string]int64
	proposals                    []agenttools.Proposal
	history                      []line
}

// Only the inference boundary renders a prompt decision as input. The
// original assistant entry anchors the Job and any streamed follow-up.
// The task title is needed only for the currently executing task.
const turnInput = `CASE WHEN cb.message_id IS NOT NULL THEN cb.body WHEN m.author='system' AND EXISTS(SELECT FROM chat_schedule_runs WHERE turn_id=m.id) THEN 'Earlier scheduled check: '||m.body WHEN r.response_seq IS NULL THEN m.body ELSE
    concat(CASE WHEN task.id IS NOT NULL THEN 'Continue the task “'||task.title||'”. ' END,
        'Response to “',r.proposal->>'detail','”. ',
        CASE WHEN r.state='answered' THEN 'Feedback: '||r.answer ELSE 'Decision: '||r.state END) END`

const turnSource = ` FROM chat_entries e JOIN messages m ON m.id=e.message_id
    LEFT JOIN chat_requests r ON r.message_id=m.id AND r.response_seq IS NOT NULL
    LEFT JOIN agent_callbacks cb ON cb.message_id=m.id
    LEFT JOIN chat_tasks task ON task.turn_id=e.message_id `

const eligibleTurn = ` (m.author='owner' OR (m.author='system' AND m.quiet) OR (m.author='assistant' AND r.response_seq IS NOT NULL))
    AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL `

func (s *Store) NextJob(ctx context.Context, interactiveOnly bool) (*Job, error) {
	if j, err := s.nextSide(ctx); err != nil || j != nil {
		return j, err
	}
	// Avoid taking the global write lock on idle ticks. Recheck under
	// the clock lock whenever there might be a candidate.
	var due, direct bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM chat_entries WHERE (state='queued' AND (admit_after IS NULL OR admit_after<=now()))
 OR (state='running' AND coalesce(renewed_at,claimed_at)<now()-interval '3 minutes')), EXISTS(SELECT FROM connector_events WHERE state='queued' AND critical AND (retry_at IS NULL OR retry_at<=now()))`).Scan(&due, &direct)
	if err != nil {
		return nil, err
	}
	if direct && due && !interactiveOnly {
		// Do not let a backlog of ordinary work delay an incident.
		if j, err := s.dispatchDue(ctx, time.Now(), false, true); err != nil || j != nil {
			return j, err
		}
	}
	if !due {
		if interactiveOnly {
			return nil, nil
		}
		return s.dispatch(ctx, time.Now(), false)
	}
	var next *Job
	changed := false
	err = s.withClock(ctx, "claim", func(tx pgx.Tx) error {
		var j Job
		var seq int64
		var state, text string
		var expired bool
		// Direct messages and inline answers are interactive in any conversation.
		// Only a manual task launch has a client receipt for its system turn.
		// Prioritize across conversations only. Within one conversation a
		// correction must still be available to steer the task it follows.
		err := tx.QueryRow(ctx, `SELECT m.id::text,m.topic_id::text,coalesce(r.response_seq,e.seq),e.state,`+turnInput+`,
            COALESCE(coalesce(e.renewed_at,e.claimed_at) < now()-interval '3 minutes',false), t.is_chat,coalesce(task.id::text,''),
            (e.setup_role IS NOT NULL OR m.author='owner' OR r.response_seq IS NOT NULL OR
                (task.id IS NOT NULL AND EXISTS (SELECT FROM chat_work_receipts WHERE id=m.id))), now(),coalesce(cb.action,''),e.retried,coalesce(e.setup_role::text,''),
            e.busy_delay>0 AND e.run_started IS NOT NULL AND e.run_started<=now()-interval '15 minutes'`+
			turnSource+` JOIN topics t ON t.id=m.topic_id
            WHERE e.state IN ('queued','running') AND (NOT $1 OR NOT e.voice_request OR e.conversation<>m.topic_id) AND `+eligibleTurn+` AND (e.setup_role IS NULL OR NOT `+setupPending+`)
            AND (t.is_chat OR t.in_workspace)
            AND ((e.state='running' AND coalesce(e.renewed_at,e.claimed_at) < now()-interval '3 minutes') OR
                (e.state='queued' AND (e.admit_after IS NULL OR e.admit_after<=now())
                  AND NOT EXISTS (SELECT FROM chat_entries busy WHERE busy.conversation=e.conversation AND busy.state='running'
                    AND NOT busy.independent_research)
                  AND NOT EXISTS (
                    SELECT FROM chat_entries earlier
                    LEFT JOIN chat_requests prev ON prev.message_id=earlier.message_id AND prev.response_seq IS NOT NULL
                    WHERE earlier.conversation=e.conversation AND earlier.state='queued'
                      AND coalesce(prev.response_seq,earlier.seq)<coalesce(r.response_seq,e.seq))
                  AND (NOT $1 OR e.setup_role IS NOT NULL OR m.author='owner' OR r.response_seq IS NOT NULL OR
                       (task.id IS NOT NULL AND EXISTS (SELECT FROM chat_work_receipts WHERE id=m.id)))))
            ORDER BY (e.state='running') DESC,9 DESC,coalesce(r.response_seq,e.seq) LIMIT 1`, interactiveOnly).
			Scan(&j.id, &j.topic, &seq, &state, &text, &expired, &j.main, &j.task, &j.interactive, &j.lease, &j.callback, &j.retried, &j.setupRole, &j.admissionExpired)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if state == "running" {
			// A crash leaves the provider outcome unknown. Don't spend a second turn.
			if !expired {
				return nil
			}
			changed = true
			if err := transition(ctx, tx, j.id, "running", "failed"); err != nil {
				return err
			}
			j.reason = "lease_expired"
			if err := j.recordActivity(ctx, tx, false); err != nil {
				return err
			}
			if err := j.tellAnswer(ctx, tx, j.id); err != nil {
				return err
			}
			// Research continues from its saved reports.
			return continueResearch(ctx, tx, j.id)
		}
		if err := transition(ctx, tx, j.id, "queued", "running"); err != nil {
			return err
		}
		j.noResearch = !s.schedule.scheduledAI
		j.zone = s.schedule.zone.String()
		j.seq = seq
		j.owner = text
		j.asOf = s.schedule.now()
		if err := j.loadConversation(ctx, tx); err != nil {
			return err
		}
		next = &j
		changed = true
		return nil
	})
	if err == nil && changed {
		if next == nil {
			s.Metrics.Count("settlement", "failed")
		}
		s.changes.notify()
	}
	if next == nil && err == nil && !changed && !interactiveOnly {
		return s.dispatch(ctx, time.Now(), false)
	}
	return next, err
}

// Claims and recovery must reconstruct the same owner and continuation scope.
// A voice request uses a background slot but remains an interactive owner turn.
func (j *Job) loadConversation(ctx context.Context, tx pgx.Tx) error {
	err := tx.QueryRow(ctx, `SELECT e.voice_request,CASE WHEN e.conversation NOT IN (m.topic_id,m.id) THEN e.conversation::text ELSE '' END,e.conversation=m.id,coalesce(r.origin::text,''),coalesce(r.depth,0)
 FROM chat_entries e JOIN messages m ON m.id=e.message_id LEFT JOIN review_returns r ON r.message_id=e.message_id
 WHERE e.message_id=$1`, j.id).Scan(&j.voiceRequest, &j.call, &j.beside, &j.resume, &j.returnDepth)
	if err != nil {
		return err
	}
	j.interactive = j.interactive || j.voiceRequest
	j.history, err = j.followupHistory(ctx, tx, j.owner)
	return err
}

// Select complete, explicitly model-enabled exchanges in owner submission order.
// Never send legacy unsent messages, failed turns, other topics or call transcripts.
// A call reads the conversation it started in. That one only gets the recap.
func prior(ctx context.Context, tx pgx.Tx, topic, call string, seq int64, text string, workspace string) ([]line, error) {
	if currentOnly(text) {
		return []line{{Author: "owner", Body: text}}, nil
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(context_floor),0) FROM chat_memory m JOIN topics t ON t.id=m.chat_id WHERE t.is_chat OR t.id=$1`, topic).Scan(&floor); err != nil {
		return nil, err
	}
	// If an owner took over a callback, keep their input and the public
	// answer in future history. The original private report never returns.
	rows, err := tx.Query(ctx, `SELECT CASE WHEN cb.message_id IS NOT NULL THEN '' WHEN EXISTS(SELECT FROM review_returns rr WHERE rr.message_id=m.id) THEN 'Earlier approval results' ELSE `+turnInput+` END||coalesce((SELECT string_agg(E'\n'||sm.body,'' ORDER BY se.seq)
 FROM chat_entries se JOIN messages sm ON sm.id=se.message_id WHERE se.steered_into=m.id AND sm.author='owner' AND sm.erased_at IS NULL AND se.seq>$3 AND se.seq<$1),''),coalesce(a.body,'Declined.'),
        EXISTS(SELECT FROM chat_schedule_runs done JOIN chat_schedules plan ON plan.id=done.schedule_id WHERE done.message_id=a.id AND plan.kind='research')
        `+turnSource+`
        LEFT JOIN messages a ON a.reply_to=m.id AND a.topic_id=m.topic_id AND a.author='assistant'
            AND a.modality='text' AND a.call_id IS NULL AND a.erased_at IS NULL
        LEFT JOIN chat_entries response ON response.message_id=a.id
        WHERE coalesce(r.response_seq,e.seq)<$1 AND coalesce(r.response_seq,e.seq)>$3
        AND (cb.message_id IS NULL OR EXISTS(SELECT FROM chat_entries se JOIN messages sm ON sm.id=se.message_id
            WHERE se.steered_into=m.id AND sm.author='owner' AND sm.erased_at IS NULL AND se.seq>$3 AND se.seq<$1))
        AND NOT e.memory_command AND NOT e.private_input AND m.topic_id=$2 AND `+eligibleTurn+`
        AND (e.conversation::text=$4 OR NOT `+hiddenInCall("coalesce(response.seq,r.response_seq,e.seq)")+`)
        AND ((e.state='completed' AND response.message_id IS NOT NULL)
            OR (e.state IS NULL AND r.state='declined' AND r.task_id IS NULL))
        ORDER BY coalesce(r.response_seq,e.seq) DESC LIMIT 15`, seq, topic, floor, call)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := []line{{Author: "owner", Body: text}}
	left := (64 << 10) - len(text) - len(workspace)
	for rows.Next() {
		var q, a string
		var research bool
		if err := rows.Scan(&q, &a, &research); err != nil {
			return nil, err
		}
		if research {
			if short := researchSummary(a); short != a {
				a = short
				q += "\n(Only the summary of the report follows. search_context with kind research finds the whole report.)"
			}
		}
		left -= len(q) + len(a)
		if left < 0 {
			break
		}
		history = append(history, line{Author: "assistant", Body: a}, line{Author: "owner", Body: q})
	}
	if workspace != "" {
		history = append(history, line{Author: "workspace", Body: workspace})
	}

	slices.Reverse(history)
	return history, rows.Err()
}

func transition(ctx context.Context, tx pgx.Tx, id, from, to string) error {
	tag, err := tx.Exec(ctx, `UPDATE chat_entries SET state=$3,reply_seq=(SELECT head+1 FROM sync_clock),
        setup_example=CASE WHEN $3 IN ('queued','running') THEN setup_example END,
        claimed_at=CASE WHEN $3='running' THEN now() END,renewed_at=NULL,
        admit_after=NULL, busy_delay=CASE WHEN $3 IN ('completed','failed') THEN 0 ELSE busy_delay END,
        run_started=CASE WHEN $3='running' THEN coalesce(run_started,now())
                         WHEN $3='queued' AND $2='failed' THEN NULL ELSE run_started END,
        run_finished=CASE WHEN $3 IN ('failed','completed') THEN clock_timestamp() END,
        conversation=CASE WHEN moved_at IS NOT NULL THEN (SELECT topic_id FROM messages WHERE id=$1) ELSE conversation END,
        moved_at=CASE WHEN $3 IN ('failed','completed') THEN moved_at END
        WHERE message_id=$1 AND state=$2`, id, from, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("turn no longer active")
	}
	if _, err := tx.Exec(ctx, "UPDATE messages SET rev=rev+1 WHERE id=$1", id); err != nil {
		return err
	}
	if to == "failed" {
		if err := failQuestion(ctx, tx, id); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET outcome='failed' WHERE turn_id=$1 AND outcome='running'", id); err != nil {
			return err
		}
	}
	if to == "completed" {
		return nil
	} // Batched with the reply below.
	if _, err = tx.Exec(ctx, `UPDATE chat_tasks SET state=$2,rev=rev+1,updated_at=now() WHERE turn_id=$1`, id, to); err != nil {
		return err
	}
	_, err = publish(ctx, tx, id, nil)
	return err
}

func (s *Store) finish(ctx context.Context, j *Job, body string) error {
	err := s.withClock(ctx, "finish", func(tx pgx.Tx) error {
		return s.finishTurn(ctx, tx, j, body)
	})
	if err == nil {
		s.changes.notify()
	}
	return err
}

func turnSettlement(body string) string {
	if strings.TrimSpace(body) == "" {
		return "failed"
	}
	return "ok"
}

func (s *Store) finishTurn(ctx context.Context, tx pgx.Tx, j *Job, body string) error {
	if err := j.active(ctx, tx); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		if err := transition(ctx, tx, j.id, "running", "failed"); err != nil {
			return err
		}
		if j.refused {
			if err := j.spendCallbacks(ctx, tx); err != nil {
				return err
			}
		}
		if j.scheduled && j.unasked {
			if err := j.rearm(ctx, tx, !j.busy); err != nil {
				return err
			}
		}
		if err := j.tellAnswer(ctx, tx, j.id); err != nil {
			return err
		}
		return j.recordActivity(ctx, tx, false)
	}
	if j.meeting() {
		summary, doc, err := j.recap(body)
		if err != nil {
			return err
		}
		body = summary
		j.proposals = []agenttools.Proposal{doc}
	}
	if j.workflow == nil && !j.scheduled && j.callback == "" && !j.meeting() {
		if err := j.checkLimits(ctx, tx); err != nil {
			return err
		}
	}
	again := false
	err := j.checkOwner(ctx, tx)
	if err == nil {
		err = j.completeInputs(ctx, tx)
	}
	if err == nil {
		err = j.checkReads(ctx, tx)
	}
	if err == nil && j.main && j.attempt != "" && (!j.beside || len(j.proposals) > 0) {
		err = j.checkDay(ctx, tx, s.schedule.now())
	}
	if errors.Is(err, errNewInput) {
		var e error
		if again, e = j.repeatFollowup(ctx, tx); e != nil {
			return e
		}
	}
	if again {
		body, j.reason = "NO_UPDATE", "superseded"
	} else if err != nil {
		return err
	}
	if err := transition(ctx, tx, j.id, "running", "completed"); err != nil {
		return err
	}
	if j.scheduled {
		if err := s.finishScheduled(ctx, tx, j, body, s.schedule.quiet(s.schedule.now())); err != nil {
			return err
		}
		return j.recordActivity(ctx, tx, !again)
	}
	if j.callback != "" && len(j.proposals) == 0 && strings.TrimSpace(body) == "NO_UPDATE" {
		return j.recordActivity(ctx, tx, true)
	}
	id := newID()
	if _, err := appendMessage(ctx, tx, j.topic, id, body, nil, &j.id); err != nil {
		return err
	}
	if j.setupRole != "" {
		if err := j.finishSetup(ctx, tx, id); err != nil {
			return err
		}
		return j.recordActivity(ctx, tx, true)
	}
	if j.meeting() && len(j.meetingWork) > 0 {
		if err := savePromises(ctx, tx, j.topic, id, "", j.meetingWork); err != nil {
			return err
		}
	}
	if j.resume != "" {
		if err := queueAlert(ctx, tx, id, "update"); err != nil {
			return err
		}
	}
	waiting, err := j.applyTools(ctx, tx, id, s.schedule)
	if err != nil {
		return err
	}
	for _, other := range j.consulted {
		if err = linkTopic(ctx, tx, id, other); err != nil {
			return err
		}
	}
	if len(j.proposals) > 0 {
		if _, err = withdrawStalePlans(ctx, tx); err != nil {
			return err
		}
	}
	if j.task != "" {
		err = j.settleTask(ctx, tx, id, body, waiting)
	} else {
		err = j.tellAnswer(ctx, tx, id)
	}
	if err != nil {
		return err
	}
	return j.recordActivity(ctx, tx, true)
}

// NextIncident only spends the emergency background slot.
func (s *Store) NextIncident(ctx context.Context) (*Job, error) {
	return s.dispatchDue(ctx, time.Now(), false, true)
}
func (j *Job) Incident() bool { return j.event && j.critical }
