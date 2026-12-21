package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Only attach invitations after the delta, so a recommendation cannot cause
// repeat delivery. The client owns the wording and opens an unsent draft.
// No provider commands or destinations are accepted from generated text.
func (b *MessageBrief) morningActions() {
	if len(b.Sections) == 0 {
		return
	}
	b.Morning = true
	var first, conflict string
	var meetings, decisions, followups int
	seen := map[string]bool{}
	hasIntro := false
	for i := range b.Sections {
		section := &b.Sections[i]
		if section.Title == "Overview" || section.Title == "Recommendation" {
			hasIntro = true
		}
		for j := range section.Items {
			row := &section.Items[j]
			action := ""
			switch row.Kind {
			case "calendar":
				meetings++
				if conflict == "" && strings.Contains(row.Text, " · Overlap with “") {
					conflict = "Resolve the scheduling conflict first. " + row.Text
				}
				if first == "" {
					first = row.Text
				}
				action = "prepare_meeting"
			case "decision":
				decisions++
			case "task":
				action = "plan_task"
			case "obligation":
				followups++
				action = "draft_followup"
			case "note":
				if section.Title == "Recent updates" || section.Title == "Since your last brief" {
					action = "review_update"
				}
			}
			if action != "" && !seen[action] && len(seen) < 3 {
				row.Action = action
				seen[action] = true
			}
		}
	}
	if hasIntro {
		return
	}
	var sentences []string
	if conflict != "" {
		sentences = append(sentences, conflict)
	} else if meetings > 0 {
		when, _, ok := strings.Cut(first, "  ")
		if !ok || len(when) < 5 || when[2] != ':' {
			when = ""
		}
		if meetings == 1 {
			sentences = append(sentences, "One calendar item coming up")
		} else {
			sentences = append(sentences, fmt.Sprintf("%d calendar items coming up", meetings))
		}
		if when != "" {
			sentences[0] += ", starting at " + when[:5]
		}
	}
	switch {
	case decisions == 1:
		sentences = append(sentences, "One decision needs you")
	case decisions > 1:
		sentences = append(sentences, fmt.Sprintf("%d decisions need you", decisions))
	case followups > 0:
		sentences = append(sentences, "Check your commitments first")
	}
	if len(sentences) > 0 {
		b.Sections = append([]briefSection{{Title: "Overview", Items: []briefRow{{Kind: "note", Text: strings.Join(sentences, ". ") + "."}}}}, b.Sections...)
	}
}

// Preview resolves the current plan on the server. It never calls a model,
// queues a push, changes the schedule, or consumes pending notifications.
func previewMorning(ctx context.Context, tx pgx.Tx, main string, policy SchedulePolicy) error {
	var p BriefPlan
	err := tx.QueryRow(ctx, `SELECT `+planJSON+` FROM brief_plans b WHERE b.topic_id=$1 AND b.morning`, main).Scan(&p)
	if errors.Is(err, pgx.ErrNoRows) {
		p = BriefPlan{Topic: main, Title: "Morning brief", Window: "today", Trigger: "schedule", Sections: []string{"calendar", "deadlines", "decisions", "tasks", "follow_up", "updates"}}
	} else if err != nil {
		return err
	}
	now := policy.now().In(policy.zone)
	if p.Area != "" {
		allowed, err := attentionAllowed(ctx, tx, main, p.Area, now, false)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrWorkInvalid
		}
	}
	p.Title = "Preview · " + p.Title
	b, _, err := p.snapshot(ctx, tx, true, now, nil)
	if err != nil {
		return err
	}
	b.morningActions()
	if len(b.Sections) == 0 {
		b.note("Nothing needs your attention", "No matching items are available right now. Check linked calendars and account sync in Settings.")
	}
	return postBrief(ctx, tx, main, "preview", b)
}
