package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/telemetry"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Recovery needs to know which inputs were visible, never a second copy of
// them. Rebuild the prompt at the original clock and compare its fingerprint.
type inputRevision struct {
	Profiles     []string       `json:"profiles,omitempty"`
	Observations int            `json:"observations,omitzero"`
	Sources      map[string]int `json:"sources,omitempty"` // Events of each connector in a mixed batch.
	Reads        []string       `json:"reads,omitempty"`
	At           time.Time      `json:"at"`
	Zone         string         `json:"zone,omitempty"`
	Sequence     int64          `json:"sequence,omitempty"`
	Initial      []int64        `json:"initial,omitempty"`
	Overflow     int64          `json:"overflow,omitempty"`
	Interactive  bool           `json:"interactive,omitempty"`
	NoTools      bool           `json:"noTools,omitempty"`
	CheckBack    bool           `json:"checkBack,omitempty"`
	Hash         string         `json:"hash"`
}

func (j *Job) revision(history []line) (inputRevision, error) {
	v := inputRevision{Profiles: j.profileVersions, Observations: len(j.events), Sources: j.sources(), At: j.asOf, Zone: j.zone, Sequence: j.seq, Initial: j.accepted, Overflow: j.overflowAt, Interactive: j.Interactive(), CheckBack: j.checkBack}
	h := sha256.New()
	// Include revisions even for resources never shown in the initial prompt
	// (for instance an entity accessed by a snapshot lookup during a turn).
	for _, input := range []any{history, j.profileRefs, j.profileVersions, j.connectors, j.targets, j.taskTargets, j.documentRevs, j.scheduleRevs} {
		if err := json.MarshalWrite(h, input, json.Deterministic(true)); err != nil {
			return v, err
		}
	}
	for _, w := range j.projectWork {
		if err := json.MarshalWrite(h, w.version); err != nil {
			return v, err
		}
	}
	if len(j.links) > 0 {
		if err := json.MarshalWrite(h, j.links); err != nil {
			return v, err
		}
	}
	if len(j.records) > 0 {
		if err := json.MarshalWrite(h, j.records); err != nil {
			return v, err
		}
	}
	if j.file != nil {
		if err := json.MarshalWrite(h, j.file); err != nil {
			return v, err
		}
	}
	for _, item := range j.events {
		if err := json.MarshalWrite(h, item.version); err != nil {
			return v, err
		}
		for _, ref := range item.refs {
			if err := json.MarshalWrite(h, [4]string{ref.service, ref.account, ref.key, ref.rev}); err != nil {
				return v, err
			}
		}
	}
	if j.private != nil {
		if err := json.MarshalWrite(h, []any{j.private.revision, j.private.version, j.private.refs}); err != nil {
			return v, err
		}
	}
	if j.stage != "" {
		if err := json.MarshalWrite(h, j.memoryVersion); err != nil {
			return v, err
		}
	}
	if j.investigation != nil && len(j.investigation.generations) > 0 {
		if err := json.MarshalWrite(h, j.investigation.generations, json.Deterministic(true)); err != nil {
			return v, err
		}
	}
	v.Hash = hex.EncodeToString(h.Sum(nil))
	return v, nil
}

func (j *Job) kind(r turn.Request) string {
	switch {
	case j.private != nil:
		return j.private.kind
	case j.browse != nil:
		return "browse"
	case j.critical:
		return "critical"
	case j.stage != "":
		return string(j.stage)
	case j.event:
		return "connector"
	case j.grouped():
		if r.Research {
			return "part"
		}
		return "merge"
	case j.research:
		return "research"
	case j.scheduled:
		return "schedule"
	case j.task != "":
		return "task"
	default:
		return "chat"
	}
}

// work names the job within its kind. It tells apart what shares a role, so that
// each can be measured and get a model of its own.
func (j *Job) work(r turn.Request) string {
	switch p := j.private; {
	case p == nil && r.Team != "":
		return string(r.Team)
	case p == nil && j.fact:
		return "fact"
	case p == nil && j.side != "":
		return "side"
	case p == nil && j.meeting():
		return "meeting-notes"
	case p == nil && j.reviewID != "":
		return "project-review"
	case p == nil:
		return ""
	case p.classifiesDay():
		return "day"
	case p.judgesRequests():
		return "requests"
	case p.ranking():
		return "ranking"
	case p.picksArticles():
		return "articles"
	case p.kind == "reflection":
		return p.version
	}
	return ""
}

func attemptID() string { return strings.ReplaceAll(newID(), "-", "") }

// track assigns the delivery ID before publishing on the bus. Parallel
// research children have distinct records and no independent commit right.
func (s *Store) track(j *Job, run turn.Runner) turn.Runner {
	return func(ctx context.Context, r turn.Request, updates <-chan turn.Update, preview func(string)) (turn.Answer, error) {
		rev, err := j.revision(r.History)
		if err != nil {
			return turn.Answer{}, err
		}
		r.ID = attemptID()
		r.Role = j.role()
		r.Call = j.voiceRequest || j.call != "" || j.called
		// A task goes on without the owner, and a website asks for a fact by itself.
		r.Waited = r.Call || (j.interactive || j.resume != "") && j.task == "" && !j.meeting() && !j.fact
		if j.meeting() || j.voiceRequest && r.Interactive || j.team && !r.Research || j.reviewID != "" && len(r.History) > 0 && len(r.History[0].Body) > 4096 {
			r.Difficult = true
		}
		r.Review = j.reviewID != ""
		r.File = j.file
		if j.private != nil {
			r.Private = true
			r.Preparation = j.private.kind == "preparation"
			r.Sorts = j.private.sorts()
		}
		if j.stage == turn.Investigate {
			r.Difficult = j.complexInvestigation()
		}
		if scope := j.memoryScope(); scope != nil {
			r.Memory = scope
			r.Recall = s.recall(ctx, j, r.ID)
		}
		kind := j.kind(r)
		rev.NoTools = !r.Tools && (kind == "chat" || kind == "task")
		// A note in the prompt counts as opened. An edit then also reaches a brief
		// that waits for delivery.
		_, err = s.db.Exec(ctx, `WITH attempt AS (INSERT INTO inference_attempts(id,job_id,kind,lease_at,inputs) VALUES($1,$2,$3,$4,$5) RETURNING id)
 INSERT INTO memory_reads(attempt,ref,opened) SELECT id,ref,true FROM attempt,unnest($6::uuid[]) ref`, r.ID, j.id, kind, j.lease, rev, j.wishRefs)
		if err != nil {
			return turn.Answer{}, err
		}
		if !j.grouped() {
			j.attempt = r.ID
		}
		if j.investigation != nil {
			r.Lookup = s.investigationLookup(ctx, j)
		} else if r.Context {
			snapshot := r.Lookup
			r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
				if strings.HasPrefix(q.Source, "context/") {
					return s.contextPage(ctx, j, r.ID, q)
				}
				if snapshot == nil {
					return turn.SnapshotPage{}, ErrWorkInvalid
				}
				return snapshot(q)
			}
		}
		if r.MCP {
			r.Resume = j.resume != ""
			var state sync.Mutex // Reads run beside each other. The job does not.
			r.Invoke = func(q turn.ToolQuery) (string, error) {
				if q.Action != "list_mcp_tools" && q.Action != "inspect_mcp_tool" && q.Action != "call_mcp_tool" && q.Action != "mcp_result" && q.Action != turn.Withdraw {
					return "", ErrWorkInvalid
				}
				scope := turn.Scope{ReadOnly: j.side != "", Scheduled: j.scheduled, Topic: j.topic, Origin: j.id, Resume: j.resume, Depth: j.returnDepth}
				if j.workflow != nil {
					if q.Ahead {
						return "", turn.OutOfTurn // Each step of a plan has its place.
					}
					read, err := j.workflow.invoke(ctx, s.Gateway, scope, q)
					return read.Text, err
				}
				if j.check != nil {
					scope.Routes = j.check.Routes
					scope.Calendar = j.check.Calendar
					// Only the worker may resolve the fixed calendar occurrence.
					if j.check.Meet != nil && q.Action != "list_mcp_tools" {
						return "", ErrWorkInvalid
					}
					if scope.Calendar != "" && q.Action == "call_mcp_tool" && q.Tool == "read_file_content" && !j.check.discovered(q.Arguments) {
						return "", ErrWorkInvalid
					}
				}
				read, err := s.Gateway(ctx, scope, q)
				state.Lock()
				defer state.Unlock()
				result := read.Text
				if j.check != nil && err == nil && q.Action == "call_mcp_tool" {
					j.check.observe(q.Tool, result)
				}
				if err == nil && q.Action == "list_mcp_tools" {
					return s.accountCatalog(ctx, j, result)
				}
				if err == nil && q.Action == "call_mcp_tool" {
					result += j.holdViews(read.Views)
				}
				return result, err
			}
			if j.interactive && !j.scheduled && j.resume == "" && j.workflow == nil {
				r.Offers = s.offers(ctx, j, turn.Scope{ReadOnly: j.side != "", Topic: j.topic, Origin: j.id})
			}
		}
		span := s.Metrics.Begin("turn")
		a, err := run(ctx, r, updates, preview)
		span.End(telemetry.Reason(err))
		s.observe(ctx, j, err)
		a.Metrics.Role, a.Metrics.Work = r.Role, j.work(r)
		cleanMetrics(&a.Metrics)
		outcome, disposition := "returned", ""
		switch {
		case errors.Is(err, turn.ErrBusy):
			outcome, disposition = "busy", "discarded"
		case kind == "chat" && errors.Is(err, turn.ErrOverloaded):
			// Keep the durable refusal recoverable until SQL records the
			// retry or final failure in the same transaction as settlement.
			outcome = "failed"
		case errors.Is(err, turn.ErrFailed), errors.Is(err, turn.ErrOverloaded):
			outcome, disposition = "failed", "discarded"
		case err != nil:
			outcome = "unknown"
		}
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if _, e := s.db.Exec(save, `UPDATE inference_attempts SET outcome=$2,finished_at=now(),metrics=$3,disposition=$4,steps=$5 WHERE id=$1 AND disposition=''`, r.ID, outcome, a.Metrics, disposition, traceSteps(a.Steps)); e != nil {
			slog.Warn("attempt outcome unavailable", "attempt", r.ID)
		}
		return a, err
	}
}

func (j *Job) active(ctx context.Context, tx pgx.Tx) error {
	if j.private != nil {
		return j.private.active(ctx, tx, j)
	}
	query := `SELECT EXISTS(SELECT FROM chat_entries WHERE message_id=$1 AND state='running' AND claimed_at=$2 AND coalesce(renewed_at,claimed_at)>now()-interval '3 minutes')`
	if j.side != "" {
		query = sideActive
	}
	if j.browse != nil {
		query = browserLive
	}
	if j.event {
		query = `SELECT EXISTS(SELECT FROM connector_events WHERE batch_id=$1 AND state='running' AND started_at=$2 AND started_at>now()-interval '3 minutes')`
	}
	var active bool
	if err := tx.QueryRow(ctx, query, j.id, j.lease).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrWorkChanged
	}
	return nil
}

func (j *Job) settle(ctx context.Context, tx pgx.Tx, disposition string) error {
	if j.attempt == "" && !j.grouped() {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE inference_attempts SET disposition=CASE WHEN outcome='unknown' THEN 'uncertain' ELSE $3 END
	WHERE job_id=$1 AND lease_at=$2 AND disposition='' AND (id=$4 OR kind IN ('part','merge'))`, j.id, j.lease, disposition, j.attempt)
	return err
}

// Only explicit admission refusals age out. Keep all usage windows, any
// reported work, and all uncertain outcomes. Run outside the sync clock.
func (s *Store) pruneRefusals(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM inference_attempts WHERE id IN (
 SELECT id FROM inference_attempts
 WHERE outcome='busy' AND disposition='discarded'
   AND finished_at < now()-interval '31 days'
   AND metrics - 'role' - 'work' = '{}'::jsonb AND steps='[]'::jsonb
 ORDER BY finished_at LIMIT 256 FOR UPDATE SKIP LOCKED)`)
	return err
}
