package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type briefSource struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

func morningSources(plan, items []briefItem) []briefSource {
	var sources []briefSource
	for i, v := range slices.Concat(plan, items) {
		// Reserve room for incoming evidence even on calendar-heavy days.
		// Keep the original row IDs so a starter still points to its task.
		if len(sources) >= 16 {
			break
		}
		if i < len(plan) && i >= 16-min(4, len(items)) {
			continue
		}
		label := v.body
		if v.taskRev > 0 {
			v.kind = "ready_task"
			if !strings.Contains(label, v.taskTitle) {
				label = v.taskTitle + " · " + label
			}
		}
		if v.kind == "approval" {
			label = "Pending review"
		}
		if v.kind == "event" && (!v.main || v.review != nil) {
			label = "Topic update"
		}
		if v.kind == "schedule" && !v.main {
			label = "Scheduled result in topic"
		}
		if len(label) > 320 {
			label = string([]rune(label)[:min(len([]rune(label)), 80)])
		}
		sources = append(sources, briefSource{fmt.Sprintf("S%d", i+1), v.kind, label})
	}
	return sources
}

// Use short anonymous source handles in model input. Include the immutable
// source identities in the fingerprint so identical labels cannot hide edits.
func morningVersion(plan, items []briefItem) string {
	h := strings.Builder{}
	for _, v := range slices.Concat(plan, items) {
		fmt.Fprintf(&h, "%d\x00%s\x00", v.taskRev, v.taskTitle)
		h.WriteString(v.kind + "\x00" + v.id + "\x00" + v.body + "\x00" + v.topic + "\x00")
	}
	return fingerprint(h.String())
}

func (s *Store) prepareBriefs(ctx context.Context, now time.Time) error {
	now = now.In(s.schedule.zone)
	if now.Second() < 15 {
		if err := s.collectContent(ctx); err != nil {
			return err
		}
		if err := s.expireMemory(ctx); err != nil {
			return err
		}
	}
	due := s.schedule.nextMorning(now)
	preflight := due.Sub(now) <= 15*time.Minute
	var enabled, calendar, automatic bool
	if err := s.db.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet',NOT EXISTS(SELECT FROM brief_plans WHERE morning),
       EXISTS(SELECT FROM connector_accounts WHERE id='google' AND jsonb_path_exists(resources,'$[*] ? (exists(@.meeting))'))
       OR EXISTS(SELECT FROM agent_jobs WHERE kind IN ('preparation','meeting') AND state IN('queued','running','ready'))
       FROM chat_automation`).Scan(&enabled, &automatic, &calendar); err != nil || !enabled {
		return err
	}
	if preflight && automatic {
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, due) }); err != nil {
			return err
		}
	}
	if calendar && s.schedule.connectorLimit != 0 {
		if err := s.planMeetings(ctx, now); err != nil {
			return err
		}
	}
	// One small, idle-only batch at a time. An owner turn always wins
	// admission. Pausing background work also pauses consolidation.
	if now.Second() >= 15 {
		return nil
	}
	// Reminders ticks every 15 seconds, with an arbitrary phase. Reuse
	// the entire first tick window so a late start cannot skip every scan.
	if err := s.queuePriorities(ctx, now); err != nil {
		return err
	}
	if err := s.checkDocuments(ctx, now); err != nil {
		return err
	}
	return s.queueMemoryReviews(ctx, now)
}

func prepareMorning(ctx context.Context, tx pgx.Tx, due time.Time) (bool, error) {
	day := due.Format(time.DateOnly)
	key := "morning:" + day
	var needed bool
	if err := tx.QueryRow(ctx, `SELECT NOT paused AND coalesce(last_brief::text,'')<$1
        AND NOT EXISTS(SELECT FROM agent_jobs WHERE job_key=$2) FROM chat_automation`, day, key).Scan(&needed); err != nil || !needed {
		return false, err
	}
	plan, err := agendaAt(ctx, tx, due)
	if err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT b.source_id::text,b.kind,b.topic_id::text,b.body,t.is_chat,b.draft
        FROM brief_items b JOIN topics t ON t.id=b.topic_id LEFT JOIN wake_status v ON v.id=b.source_id AND b.kind='event'
        WHERE b.area='' AND attention_allowed(topic_area(b.topic_id),$2::text::timestamp,b.important) AND (release_at IS NULL OR release_at<=$1) AND t.state='active' AND coalesce(v.reason,'')=''
        ORDER BY b.saved_at,b.source_id LIMIT 100`, due, wall(due))
	if err != nil {
		return false, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
		var b briefItem
		err := row.Scan(&b.id, &b.kind, &b.topic, &b.body, &b.main, &b.review)
		return b, err
	})
	if err != nil || len(items) == 0 && !hasBriefItems(plan) {
		return false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO agent_jobs(job_key,kind,topic_id,objective,inputs,version,due_at,expires_at)
        SELECT $1,'morning',id,'Connect today’s time constraints with unresolved commitments and incoming updates. Recommend the most useful next step and prepare an unsent draft or checklist when supported.',$2,$3,$4,$5 FROM topics WHERE is_chat`,
		key, morningSources(plan, items), morningVersion(plan, items), due, due.Add(3*time.Hour))
	return err == nil, err
}

func preparedMorning(ctx context.Context, tx pgx.Tx, day string, plan, items []briefItem) (string, error) {
	if day == "" {
		return "", nil
	}
	for _, b := range items {
		if !b.active || b.kind == "approval" && !b.pending {
			return "", nil
		}
	}
	var intro string
	err := tx.QueryRow(ctx, `UPDATE agent_jobs j SET state='done',result='',inputs='{}',claimed_at=NULL,updated_at=now()
        FROM (SELECT id,result,state,version FROM agent_jobs WHERE job_key=$1) old
        WHERE j.id=old.id AND j.state IN ('queued','running','ready')
        RETURNING CASE WHEN old.version=$2 AND old.state='ready' AND (SELECT initiative<>'Quiet' FROM chat_automation)
        AND NOT EXISTS(SELECT FROM inference_attempts a JOIN memory_reads r ON r.attempt=a.id LEFT JOIN memory_records m ON r.ref=m.ref
            WHERE a.job_id=j.id AND r.opened AND (m.id IS NULL OR m.disputed OR m.expires_at<=now()))
        THEN old.result ELSE '' END`, "morning:"+day, morningVersion(plan, items)).Scan(&intro)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil || !strings.HasPrefix(intro, "{") {
		return intro, err
	}
	var prepared morningAnswer
	if json.Unmarshal([]byte(intro), &prepared) != nil || prepared.Starter == "" || len(prepared.Sources) == 0 {
		return "", nil
	}
	for i, v := range plan {
		if v.taskRev == 0 || prepared.Sources[0] != fmt.Sprintf("S%d", i+1) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO morning_starters(task_id,task_rev,day,body) VALUES($1,$2,$3::text::date,$4)
 ON CONFLICT(task_id) DO UPDATE SET task_rev=excluded.task_rev,day=excluded.day,body=excluded.body`, v.id, v.taskRev, day, prepared.Starter); err != nil {
			return "", err
		}
		return prepared.Summary + "\n\nPrepared · " + v.taskTitle + "\n" + prepared.Starter, nil
	}
	return "", nil
}

type morningAnswer struct {
	Summary string   `json:"summary"`
	Sources []string `json:"sources"`
	Starter string   `json:"starter,omitempty"`
}

// Lark never decides when or whether to publish. Even a valid empty result
// is useful: the deterministic agenda and calendar still work without it.
func (j *Job) briefResult(final string) (string, string, error) {
	if j.private.ranking() {
		return j.private.priorityResult(final)
	}
	var answer morningAnswer
	var sources []briefSource
	if json.Unmarshal(j.private.inputs, &sources) != nil || json.Unmarshal([]byte(final), &answer, json.RejectUnknownMembers(true)) != nil ||
		len(answer.Sources) > len(sources) || answer.Summary != "" && (!agenttools.Text(answer.Summary, 440) || len(answer.Sources) == 0 || strings.ContainsAny(answer.Summary, "@<>") || strings.Contains(answer.Summary, "://")) {
		return "", "", ErrWorkInvalid
	}
	for i, id := range answer.Sources {
		if slices.Contains(answer.Sources[:i], id) || !slices.ContainsFunc(sources, func(b briefSource) bool { return b.ID == id }) {
			return "", "", ErrWorkInvalid
		}
	}
	if answer.Summary != "" {
		if (j.private.kind == "meeting" || j.private.kind == "preparation") && !slices.Contains(answer.Sources, "event") {
			return "", "", ErrWorkInvalid
		}
		if strings.HasPrefix(j.private.key, meetingDigest) && (answer.Starter != "" || !slices.ContainsFunc(sources, func(src briefSource) bool { return src.Kind == "calendar" && slices.Contains(answer.Sources, src.ID) })) {
			return "", "", ErrWorkInvalid
		}
	}
	if strings.HasPrefix(j.private.key, "conflict:") {
		if answer.Summary != "" && (!slices.Contains(answer.Sources, "S1") || !slices.Contains(answer.Sources, "S2") || answer.Starter != "") {
			return "", "", ErrWorkInvalid
		}
		return "ready", answer.Summary, nil
	}
	if answer.Starter != "" {
		if j.private.kind != "morning" || answer.Summary == "" || len(answer.Sources) == 0 || !agenttools.Text(answer.Starter, 640) || strings.ContainsAny(answer.Starter, "@<>") || strings.Contains(answer.Starter, "://") {
			return "", "", ErrWorkInvalid
		}
		for _, src := range sources {
			if src.ID != answer.Sources[0] {
				continue
			}
			switch src.Kind {
			case "ready_task":
				return "ready", strings.TrimSpace(final), nil
			case "calendar", "obligation", "task", "event", "deadline":
				if src.Label == "Topic update" {
					return "", "", ErrWorkInvalid
				}
				return "ready", answer.Summary + "\n\nFor your review · Unsent\n" + answer.Starter, nil
			}
		}
		return "", "", ErrWorkInvalid
	}
	return "ready", answer.Summary, nil
}
