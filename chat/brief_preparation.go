package chat

import (
	"context"
	"encoding/json/v2"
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
			label = "Open question"
		}
		if v.kind == "event" && !v.main {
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
		fmt.Fprintf(&h, "%d\x00%s\x00%v\x00", v.taskRev, v.taskTitle, v.calendar)
		h.WriteString(v.kind + "\x00" + v.id + "\x00" + v.body + "\x00" + v.topic + "\x00")
	}
	return fingerprint(h.String())
}

func (s *Store) prepareBriefs(ctx context.Context, now time.Time) error {
	now = now.In(s.schedule.zone)
	if now.Second() < 15 {
		if err := s.expireMemory(ctx); err != nil {
			return err
		}
	}
	due := s.schedule.nextMorning(now)
	preflight := due.Sub(now) <= 15*time.Minute
	var enabled, calendar, automatic bool
	if err := s.db.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet',NOT EXISTS(SELECT FROM brief_plans WHERE morning),
       EXISTS(SELECT FROM connector_accounts WHERE id ~ `+googleAccounts+` AND jsonb_path_exists(resources,'$[*] ? (exists(@.meeting))'))
       OR EXISTS(SELECT FROM agent_jobs WHERE kind IN ('preparation','meeting') AND state IN('queued','running','ready'))
       FROM chat_automation`).Scan(&enabled, &automatic, &calendar); err != nil || !enabled {
		return err
	}
	if now.Second() < 15 && now.Minute()%3 == 0 {
		if err := s.assessDay(ctx, now); err != nil {
			return err
		}
	}
	if now.Hour() == 17 && now.Minute() >= 45 && !s.schedule.quiet(now) {
		evening := time.Date(now.Year(), now.Month(), now.Day(), 18, 0, 0, 0, now.Location())
		if !s.schedule.quiet(evening) {
			if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return s.prepareEvening(ctx, tx, evening) }); err != nil {
				return err
			}
		}
	}
	if preflight && automatic {
		if err := s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) { return prepareMorning(ctx, tx, due) }); err != nil {
			return err
		}
	}
	if calendar && s.schedule.connectorChecks {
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
	if err := s.queueMemoryReviews(ctx, now); err != nil {
		return err
	}
	return s.queueSummaries(ctx, now)
}

func prepareMorning(ctx context.Context, tx pgx.Tx, due time.Time) (bool, error) {
	day := due.Format(time.DateOnly)
	key := "morning:" + day
	var needed bool
	if err := tx.QueryRow(ctx, `SELECT NOT paused AND coalesce(last_brief::text,'')<$1
        AND NOT EXISTS(SELECT FROM agent_jobs WHERE job_key=$2) FROM chat_automation`, day, key).Scan(&needed); err != nil || !needed {
		return false, err
	}
	plan, items, err := morningInputs(ctx, tx, due)
	if err != nil || len(items) == 0 && !hasBriefItems(plan) {
		return false, err
	}
	return queueDaily(ctx, tx, "morning", due, plan, items)
}

func morningInputs(ctx context.Context, tx pgx.Tx, due time.Time) ([]briefItem, []briefItem, error) {
	plan, err := agendaAt(ctx, tx, due)
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT b.source_id::text,b.kind,b.topic_id::text,b.body,t.is_chat
        FROM brief_items b JOIN topics t ON t.id=b.topic_id LEFT JOIN wake_status v ON v.id=b.source_id AND b.kind='event'
        WHERE b.area='' AND brief_allowed(b,$2::text::timestamp) AND (release_at IS NULL OR release_at<=$1) AND t.state='active' AND coalesce(v.reason,'')=''
        ORDER BY b.saved_at,b.source_id LIMIT 100`, due, wall(due))
	if err != nil {
		return nil, nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
		var b briefItem
		err := row.Scan(&b.id, &b.kind, &b.topic, &b.body, &b.main)
		return b, err
	})
	return plan, items, err
}

type morningAnswer struct {
	Summary string   `json:"summary"`
	Sources []string `json:"sources"`
	Starter string   `json:"starter,omitempty"`
}

// Daily selections retain citations until delivery. Other planners consume text.
func (j *Job) briefResult(final string) (string, string, error) {
	if j.private.ranking() {
		return j.priorityResult(final)
	}
	var answer morningAnswer
	var sources []briefSource
	// Articles need no summary. Only the choice counts.
	articles := strings.HasPrefix(j.private.objective, selectArticles)
	if articles {
		if json.Unmarshal([]byte(final), &answer, json.RejectUnknownMembers(true)) != nil {
			return "", "", ErrWorkInvalid
		}
		answer.Summary, answer.Starter = "", ""
		data, err := json.Marshal(answer)
		if err != nil {
			return "", "", err
		}
		final, answer = string(data), morningAnswer{}
	}
	if json.Unmarshal(j.private.inputs, &sources) != nil || json.Unmarshal([]byte(final), &answer, json.RejectUnknownMembers(true)) != nil || len(answer.Sources) > len(sources) {
		return "", "", ErrWorkInvalid
	}
	// A meeting or a suggestion shows the summary between lines of the app.
	if j.private.kind == "morning" && !strings.HasPrefix(j.private.key, "conflict:") {
		answer.Summary = agenttools.Paragraphs(answer.Summary)
	} else {
		answer.Summary = agenttools.OneLine(answer.Summary)
	}
	if answer.Summary != "" && (len(answer.Sources) == 0 || !briefText(answer.Summary, 440)) {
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
		if strings.HasPrefix(j.private.key, meetingDigest) && !slices.ContainsFunc(sources, func(src briefSource) bool { return src.Kind == "calendar" && slices.Contains(answer.Sources, src.ID) }) {
			return "", "", ErrWorkInvalid
		}
		if strings.HasPrefix(j.private.key, "conflict:") && (!slices.Contains(answer.Sources, "S1") || !slices.Contains(answer.Sources, "S2")) {
			return "", "", ErrWorkInvalid
		}
	}
	daily := j.private.daily()
	if daily && (answer.Sources == nil || !articles && (answer.Summary == "") != (len(answer.Sources) == 0)) {
		return "", "", ErrWorkInvalid
	}
	// The summary is useful without its draft, so a bad draft is only left out.
	answer.Starter = agenttools.Paragraphs(answer.Starter)
	if answer.Starter != "" && !j.private.allowsStarter(answer, sources) {
		answer.Starter = ""
		j.lost = append(j.lost, "starter")
	}
	if daily {
		data, err := json.Marshal(answer)
		return "ready", string(data), err
	}
	if answer.Starter != "" {
		return "ready", answer.Summary + "\n\nFor your review · Unsent\n" + answer.Starter, nil
	}
	return "ready", answer.Summary, nil
}

// briefText accepts plain text without a link, an address or markup.
func briefText(s string, n int) bool {
	return agenttools.Lines(s, n) && !strings.ContainsAny(s, "@<>") && !strings.Contains(s, "://")
}

func (p *privateJob) allowsStarter(answer morningAnswer, sources []briefSource) bool {
	if p.kind != "morning" || answer.Summary == "" || !briefText(answer.Starter, 640) ||
		strings.HasPrefix(p.key, "evening:") || strings.HasPrefix(p.key, "conflict:") || strings.HasPrefix(p.key, meetingDigest) {
		return false
	}
	return slices.ContainsFunc(sources, func(src briefSource) bool {
		return src.ID == answer.Sources[0] && src.Label != "Topic update" &&
			slices.Contains([]string{"ready_task", "calendar", "obligation", "task", "event", "deadline"}, src.Kind)
	})
}
