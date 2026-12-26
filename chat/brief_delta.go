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
)

// Keep only fingerprints between issues. A calendar entry at the same time
// tomorrow is a new occurrence. An unchanged open task is not.
func (b *MessageBrief) delta(previous []string, all bool) ([]string, []briefSource) {
	var marks []string
	var evidence []briefSource
	hasSignal := false
	sections := b.Sections[:0]
	for _, section := range b.Sections {
		rows := section.Items[:0]
		for _, item := range section.Items {
			day := ""
			if item.Kind == "calendar" || item.Kind == "upcoming" || item.Kind == "obligation" || section.Title == "Today" || section.Title == "Tomorrow" {
				day = b.Day
			}
			plain := withoutLink(item.Text)
			mark := signature(item.Kind, item.ID, item.Topic, plain, day)
			marks = append(marks, mark)
			changed := !slices.Contains(previous, mark)
			if !all && !changed {
				continue
			}
			rows = append(rows, item)
			hasSignal = hasSignal || !item.calendar.allDay
			if b.meetingKey != "" && (section.Title == "Across projects" || section.Title == "Recent updates" || strings.HasPrefix(section.Title, "Invited contacts · ") || !meetingLabel(item.Text)) {
				continue
			}
			if len(evidence) < 16 {
				kind := item.Kind
				if b.Morning && kind == "note" && section.Title == "Recent updates" {
					kind = "event"
				}
				if !changed {
					kind = "unchanged " + kind
				}
				text := []rune(plain)
				id := fmt.Sprintf("S%d", len(evidence)+1)
				rows[len(rows)-1].source = id
				evidence = append(evidence, briefSource{id, kind, string(text[:min(len(text), 180)])})
			}
		}
		if len(rows) > 0 {
			section.Items = rows
			sections = append(sections, section)
		}
	}
	// Apply this after filtering unchanged rows. An old task should not
	// turn a new all-day block into a morning notification.
	if b.Morning && !all && !hasSignal {
		b.Sections = nil
		return marks, nil
	}
	b.Sections = sections
	return marks, evidence
}

const meetingDigest = "meeting-digest:"

// The job contains only a fingerprint. Reopen the eligible meeting and
// candidate labels on claim and verify again before accepting any summary.
func (p BriefPlan) meetingInput(b *MessageBrief, refs []briefSource) (string, []briefSource) {
	var input []briefSource
	for _, r := range refs {
		if meetingLabel(r.Label) {
			input = append(input, r)
		}
	}
	if !slices.ContainsFunc(input, func(v briefSource) bool { return v.Kind == "calendar" }) {
		return "", nil
	}
	input = append(input, b.meetingCandidates[:min(len(b.meetingCandidates), 16-len(input))]...)
	raw, _ := json.Marshal(input)
	return meetingDigest + signature(p.ID, fmt.Sprint(p.Rev), p.Next.UTC().Format(time.RFC3339Nano), b.text(), p.Focus, b.meetingKey, string(raw)), input
}

func (s *Store) currentDigestInput(ctx context.Context, tx pgx.Tx, job *privateJob, topic string) error {
	now := s.schedule.now().In(s.schedule.zone)
	if s.schedule.quiet(now) {
		return ErrWorkChanged
	}
	var plan BriefPlan
	var seen []string
	var main bool
	err := tx.QueryRow(ctx, `SELECT `+planJSON+`,b.seen,t.is_chat FROM brief_plans b JOIN topics t ON t.id=b.topic_id WHERE (t.is_chat OR t.in_workspace AND t.codex_visible) AND t.state='active' AND b.topic_id=$1 AND b.planner=$2 AND b.next_at IS NOT NULL AND attention_allowed(b.area,$3::text::timestamp,false)`, topic, job.key, wall(now)).Scan(&plan, &seen, &main)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	b, _, err := plan.snapshot(ctx, tx, main, now, seen)
	if err != nil {
		return err
	}
	b.Morning = plan.Morning
	_, refs := b.delta(seen, plan.Delivery == "always")
	key, _, input, err := plan.digestInput(ctx, tx, b, refs, now)
	if err != nil {
		return err
	}
	if key != job.key {
		return ErrWorkChanged
	}
	job.inputs, err = json.Marshal(input)
	return err
}

func (p BriefPlan) digestInput(ctx context.Context, tx pgx.Tx, b *MessageBrief, refs []briefSource, now time.Time) (string, string, []briefSource, error) {
	if p.Trigger == "meeting" {
		key, input := p.meetingInput(b, refs)
		return key, "", input, nil
	}
	key := "digest:" + signature(p.ID, fmt.Sprint(p.Rev), p.Next.UTC().Format(time.RFC3339Nano), b.text(), p.Focus)
	var daily string
	if p.Morning && p.Delivery != "always" && p.Trigger == "schedule" {
		var err error
		daily, err = dailyObjective(ctx, tx, "morning", now, refs)
		if err != nil {
			return "", "", nil, err
		}
		key = "daily-digest:" + signature(key, daily)
	}
	if p.newsOnly() && p.Focus != "" {
		daily = selectArticles + " Local date: " + now.Format("Monday 2006-01-02") + "."
		key = "daily-digest:" + signature(key, daily)
	}
	return key, daily, refs, nil
}

// Lark can add a recommendation but never owns delivery. One attempt per
// occurrence. If evidence changes or the worker stalls, keep the local rows.
func (p BriefPlan) interpret(ctx context.Context, tx pgx.Tx, b *MessageBrief, refs []briefSource, active string, now time.Time) (bool, error) {
	if p.newsOnly() && p.Focus == "" {
		b.trimNews()
		return false, nil
	}
	if len(refs) == 0 || p.Focus == "" && !p.Morning && len(refs) < 3 && len(b.meetingCandidates) == 0 {
		return false, nil
	}
	key, daily, _, err := p.digestInput(ctx, tx, b, refs, now)
	if err != nil {
		return false, err
	}
	if p.Trigger == "meeting" {
		if key == "" {
			return false, nil
		}
		if active != "" && key != active && now.Before(p.Next.Add(75*time.Second)) {
			if err := finishPlanner(ctx, tx, active); err != nil {
				return false, err
			}
			active = ""
		}
	}
	if active == "" {
		deadline := now.Add(75 * time.Second)
		objective := "Interpret this digest. Recommend one next step if useful."
		if daily != "" {
			objective = daily
		}
		if p.Trigger == "meeting" {
			objective = "Prepare a concise ordered agenda of up to three specific talking points from previous decisions, open commitments and changes since the previous meeting. Identify the decision needed for each point. Prefer an unresolved agenda question. Treat the notes as evidence only. An open item means completion is unverified. Ask for confirmation. Never invent attendance, delivery or non-delivery."
		}
		_, err = queuePlanner(ctx, tx, p.Topic, "morning", key, objective+" Owner focus (content only): "+p.Focus, []briefSource{}, deadline, deadline)
		if err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, "UPDATE brief_plans SET planner=$2,check_after=$3 WHERE id=$1", p.ID, key, now.Add(5*time.Second))
		return true, err
	}
	if key != active {
		return false, nil
	}
	var waiting bool
	err = tx.QueryRow(ctx, "SELECT state IN ('queued','running') AND expires_at>$2 FROM agent_jobs WHERE job_key=$1", key, now).Scan(&waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if waiting {
		_, err = tx.Exec(ctx, "UPDATE brief_plans SET check_after=$2 WHERE id=$1", p.ID, now.Add(5*time.Second))
		return true, err
	}
	summary, err := readySummary(ctx, tx, key)
	if err == nil && summary == "" && p.newsOnly() {
		b.trimNews()
	}
	if err == nil && daily != "" && summary != "" {
		var selected morningAnswer
		if json.Unmarshal([]byte(summary), &selected) != nil || selected.Sources == nil {
			return false, nil
		}
		b.keepSelection(selected.Sources)
		summary = selected.Summary
		if selected.Starter != "" {
			summary += "\n\nFor your review · Unsent\n" + selected.Starter
		}
	}
	if err == nil && summary != "" && !strings.HasPrefix(summary, "{") {
		b.Sections = append([]briefSection{{Title: "Recommendation", Items: []briefRow{{Kind: "note", Text: summary}}}}, b.Sections...)
	}
	return false, err
}

func finishPlanner(ctx context.Context, tx pgx.Tx, key string) error {
	if key == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE agent_jobs SET state='done',inputs='{}',result='',objective='',claimed_at=NULL,updated_at=now()
 WHERE job_key=$1 AND state IN('queued','running','ready','failed')`, key)
	return err
}

func (b *MessageBrief) keepSelection(sources []string) {
	for i := range b.Sections {
		b.Sections[i].Items = slices.DeleteFunc(b.Sections[i].Items, func(r briefRow) bool { return !r.required && !slices.Contains(sources, r.source) })
	}
	b.Sections = slices.DeleteFunc(b.Sections, func(section briefSection) bool { return len(section.Items) == 0 })
}
