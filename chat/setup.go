package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

// SetupPlan contains only choices the owner reviewed in the setup conversation.
// Apply them in the same transaction as identity and the work receipt. Setup
// prose cannot create a schedule, change notification delivery or grant access.
type SetupPlan struct {
	Priority     string            `json:"priority,omitempty"`
	Guidance     string            `json:"guidance,omitempty"`
	ReplyExample string            `json:"replyExample,omitempty"`
	OwnerName    string            `json:"ownerName,omitempty"`
	FirstDay     map[string]string `json:"firstDay,omitempty"`
	Adaptive     bool              `json:"adaptive,omitzero"`
	Personality  string            `json:"personality,omitempty"`
	Workflows    []string          `json:"workflows"`
	Days         []string          `json:"days"`
	Start        string            `json:"start"`
	End          string            `json:"end"`
	WorkOnly     bool              `json:"workOnly"`
	HoldPersonal bool              `json:"holdPersonal"`
	AttentionRev int64             `json:"attentionRev"`
}

func (p SetupPlan) apply(ctx context.Context, tx pgx.Tx, policy SchedulePolicy, chatID string) (string, error) {
	if len(p.Priority)+len(p.Guidance) > maxNoteBytes || strings.ContainsRune(p.Priority+p.Guidance, 0) || currentOnly(p.Priority) || currentOnly(p.Guidance) || len(p.ReplyExample) > maxNoteBytes || strings.ContainsRune(p.ReplyExample, 0) || currentOnly(p.ReplyExample) || p.OwnerName != "" && (!agenttools.Text(p.OwnerName, 48) || strings.ContainsAny(p.OwnerName, "[]<>*_`")) || len(p.Workflows) > 3 || len(p.Personality) > maxNoteBytes || strings.ContainsRune(p.Personality, 0) {
		return "", ErrWorkInvalid
	}
	if len(p.FirstDay) > 0 && policy.scheduleLimit > 0 {
		for route, rev := range p.FirstDay {
			if !agenttools.Text(route, 128) || !agenttools.Text(rev, 128) {
				return "", ErrWorkInvalid
			}
		}
		if err := queueCheck(ctx, tx, policy, policy.now(), "Suggest ways to help based on recent activity", &assistantCheck{Slot: "welcome", Routes: p.FirstDay}); err != nil {
			return "", err
		}
	}
	if p.Adaptive {
		var cfg Attention
		if err := tx.QueryRow(ctx, "SELECT "+attentionJSON).Scan(&cfg); err != nil {
			return "", err
		}
		if cfg.Rev != p.AttentionRev {
			return "", ErrWorkChanged
		}
		p.Start, p.End, p.Days = cfg.Start, cfg.End, cfg.Days
		if _, err := tx.Exec(ctx, "UPDATE attention_settings SET learn=true"); err != nil {
			return "", err
		}
	}
	hours := p.WorkOnly || p.HoldPersonal || slices.Contains(p.Workflows, "morning") || slices.Contains(p.Workflows, "followup")
	if hours {
		interval := agenttools.AttentionEdit{Mode: "hours", Days: p.Days, Start: p.Start, End: p.End}
		if !interval.Valid() {
			return "", ErrWorkInvalid
		}
		if p.WorkOnly || p.HoldPersonal {
			rev := p.AttentionRev
			var edits []agenttools.AttentionEdit
			if !p.Adaptive {
				edits = append(edits, interval)
			}
			if p.WorkOnly {
				edits = append(edits, agenttools.AttentionEdit{Mode: "work", Area: "work"})
			}
			if p.HoldPersonal {
				edits = append(edits, agenttools.AttentionEdit{Mode: "personal", Area: "personal", Digest: "After work"})
			}
			for _, edit := range edits {
				if err := changeAttention(ctx, tx, rev, edit); err != nil {
					return "", err
				}
				rev++
			}
		}
	}
	flows := slices.Clone(p.Workflows)
	if p.HoldPersonal {
		flows = append(flows, "personal")
	}
	var priorities []string
	for i, id := range flows {
		if slices.Contains(flows[:i], id) {
			return "", ErrWorkInvalid
		}
		spec := agenttools.Brief{Action: "create", Window: "today", At: p.Start, Days: p.Days, Trigger: "schedule", Delivery: "changes"}
		switch id {
		case "morning":
			spec.Title = "Start my day"
			spec.Sections = []string{"calendar", "deadlines", "decisions", "tasks", "follow_up", "updates"}
			spec.Focus = "Lead with the next meeting or time constraint, then the most useful action. Mention new requests and commitments only when supported. Keep it to two sentences."
			priorities = append(priorities, "plan my day")
		case "meeting":
			spec.Title = "Meeting prep"
			spec.Focus = "Brief me on the purpose and any decision or update I owe. If I'm hosting or presenting, suggest a focused opening or talking point grounded in the agenda and related work. Otherwise keep it to a short reminder. Never guess my role."
			spec.Trigger = "meeting"
			spec.At = ""
			spec.Days = nil
			spec.Sections = []string{"calendar", "tasks", "decisions"}
			priorities = append(priorities, "prepare for meetings")
		case "followup":
			spec.Title = "Follow-ups"
			spec.At = p.End
			spec.Sections = []string{"follow_up", "deadlines", "reminders"}
			priorities = append(priorities, "keep track of promises")
		case "personal":
			if i < len(p.Workflows) {
				return "", ErrWorkInvalid
			}
			spec.Title = "After work"
			spec.At = p.End
			spec.Area = "personal"
			spec.Sections = []string{"updates", "decisions", "tasks"}
			priorities = append(priorities, "catch up on personal updates after work")
		default:
			return "", ErrWorkInvalid
		}
		if err := changeBrief(ctx, tx, policy, chatID, spec); err != nil {
			return "", err
		}
		if id == "morning" || p.Adaptive {
			anchor := ""
			if p.Adaptive && id != "meeting" {
				anchor = "end"
				if id == "morning" {
					anchor = "start"
				}
			}
			if _, err := tx.Exec(ctx, "UPDATE brief_plans SET morning=$3,anchor=$4 WHERE topic_id=$1 AND title=$2", chatID, spec.Title, id == "morning", anchor); err != nil {
				return "", err
			}
		}
	}
	if len(priorities) == 0 {
		return "Help me organize my day and follow through on what matters.", nil
	}
	return "Help me " + strings.Join(priorities, ", ") + ".", nil
}

// Hatched gives the locked screen one bit without loading any profile data.
func (s *Store) Hatched(ctx context.Context) (bool, error) {
	var ready bool
	err := s.db.QueryRow(ctx, `SELECT identity_rev > 0 AND NOT EXISTS (
 SELECT FROM chat_entries e WHERE setup_role IS NOT NULL AND `+setupPending+`) FROM chat_automation`).Scan(&ready)
	return ready, err
}

// SetupStage follows only work created by the first identity transaction.
// Unrelated jobs, recurring routines and later chat turns cannot hold up setup.
func (s *Store) SetupStage(ctx context.Context) (string, error) {
	var stage string
	err := s.db.QueryRow(ctx, `WITH intro AS (
 SELECT message_id,state FROM chat_entries WHERE setup_role IS NOT NULL ORDER BY seq DESC LIMIT 1
), notes AS (
 SELECT j.state FROM intro i JOIN memory_records n ON n.sources=ARRAY[i.message_id]
 JOIN agent_jobs j ON j.job_key='condense:'||n.ref
), review AS (
 SELECT s.due_at, r.outcome FROM chat_schedules s LEFT JOIN chat_schedule_runs r ON r.schedule_id=s.id
 WHERE s.assistant_check->>'slot'='welcome' AND NOT s.cancelled
)
SELECT CASE
 WHEN identity_rev=0 THEN 'unconfigured'
 WHEN EXISTS(SELECT FROM chat_entries e WHERE setup_role IS NOT NULL AND `+setupPending+`) THEN 'preparing'
 WHEN EXISTS(SELECT FROM agent_jobs a JOIN intro ON a.origin_id=intro.message_id WHERE a.version IN ('setup-memory','setup-settings') AND a.state<>'done') THEN 'incomplete'
 WHEN EXISTS(SELECT FROM intro WHERE state IN ('queued','running')) THEN 'introduction'
 WHEN EXISTS(SELECT FROM notes WHERE state IN ('queued','running')) AND NOT paused AND initiative<>'Quiet' THEN 'memory'
 WHEN EXISTS(SELECT FROM review WHERE outcome='running') THEN 'apps'
 WHEN EXISTS(SELECT FROM review WHERE outcome IS NULL AND due_at IS NOT NULL)
  AND NOT paused AND initiative<>'Quiet' AND NOT EXISTS(
   SELECT FROM chat_requests q JOIN topics t ON t.id=q.topic_id WHERE t.is_chat AND q.state='pending' AND q.proposal->>'tool'='ask_feedback'
  ) THEN 'apps'
 WHEN EXISTS(SELECT FROM intro WHERE state='failed') OR EXISTS(SELECT FROM notes WHERE state='failed')
  OR EXISTS(SELECT FROM review WHERE outcome='failed') THEN 'incomplete'
 WHEN EXISTS(SELECT FROM review WHERE outcome IS NULL AND due_at IS NOT NULL)
  OR EXISTS(SELECT FROM notes WHERE state IN ('queued','running')) THEN 'deferred'
 ELSE 'ready' END FROM chat_automation`).Scan(&stage)
	return stage, err
}
