package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A brief is a snapshot. Opening an item still resolves its current state
// through the same workspace as the original task or question.
type MessageBrief struct {
	meetingKey        string
	meetingCandidates []briefSource
	Morning           bool           `json:"morning,omitzero"`
	Area              string         `json:"area,omitempty"`
	Title             string         `json:"title"`
	Day               string         `json:"day"`
	Sections          []briefSection `json:"sections"`
}
type briefSection struct {
	Title string     `json:"title"`
	Items []briefRow `json:"items"`
}
type briefRow struct {
	source   string
	required bool
	calendar calendarFacts
	Action   string `json:"action,omitempty"`
	Text     string `json:"text"`
	Kind     string `json:"kind"`
	ID       string `json:"id,omitempty"`
	Topic    string `json:"topicId,omitempty"`
}

func newBrief(title string, local time.Time) *MessageBrief {
	return &MessageBrief{Title: title, Day: local.Format(time.DateOnly)}
}

func (b *MessageBrief) add(title string, v briefItem) {
	if v.id != "" {
		for _, s := range b.Sections {
			for _, r := range s.Items {
				if r.ID == v.id {
					return
				}
			}
		}
	}
	item := briefRow{required: v.required(), calendar: v.calendar, Text: v.body, Kind: v.kind, ID: v.id, Topic: v.topic}
	if item.Kind == "deadline" {
		item.Kind = "task"
	}
	for i := range b.Sections {
		if b.Sections[i].Title == title {
			b.Sections[i].Items = append(b.Sections[i].Items, item)
			return
		}
	}
	b.Sections = append(b.Sections, briefSection{title, []briefRow{item}})
}

func (b *MessageBrief) note(title, text string) {
	if text != "" {
		b.add(title, briefItem{kind: "note", body: text})
	}
}

func (b *MessageBrief) text() string {
	var out strings.Builder
	date, _ := time.Parse(time.DateOnly, b.Day)
	out.WriteString(b.Title + " · " + date.Format("Monday, Jan 2"))
	for _, s := range b.Sections {
		out.WriteString("\n\n" + s.Title)
		for _, v := range s.Items {
			out.WriteString("\n• " + v.Text)
		}
	}
	return out.String()
}

func (b *MessageBrief) counts(updates, drafts, pending int) {
	for index, c := range []struct {
		count     int
		one, many string
	}{
		{updates, "One update in the linked topic.", "%d updates in your topics."},
		{drafts, "One draft is ready for review in For You.", "%d drafts are ready for review in For You."},
		{pending, "One action needs your approval in For You.", "%d actions need your approval in For You."},
	} {
		if c.count == 0 {
			continue
		}
		text := c.one
		if c.count > 1 {
			text = fmt.Sprintf(c.many, c.count)
		}
		kind := "note"
		if index != 0 {
			kind = "reviewCount"
		}
		b.add("Updates", briefItem{body: text, kind: kind})
	}
}

func publishBrief(ctx context.Context, tx pgx.Tx, message, period string, content *MessageBrief) error {
	if _, err := tx.Exec(ctx, "INSERT INTO chat_briefs(message_id,period,content) VALUES($1,$2,$3)", message, period, content); err != nil {
		return err
	}
	return queueAlert(ctx, tx, message, "brief")
}

func postBrief(ctx context.Context, tx pgx.Tx, topic, period string, b *MessageBrief) error {
	if len(b.Sections) == 0 {
		return nil
	}
	mid := newID()
	if _, err := appendMessage(ctx, tx, topic, mid, b.text(), nil, nil); err != nil {
		return err
	}
	for _, s := range b.Sections {
		for _, v := range s.Items {
			if v.ID != "" {
				if _, err := tx.Exec(ctx, "INSERT INTO brief_sources VALUES($1,$2,$3)", mid, v.ID, v.Kind); err != nil {
					return err
				}
			}
		}
	}
	if period == "preview" {
		_, err := tx.Exec(ctx, "INSERT INTO chat_briefs(message_id,period,content) VALUES($1,'custom',$2)", mid, b)
		return err
	}
	return publishBrief(ctx, tx, mid, period, b)
}

func calendarTitle(tomorrow bool) string {
	if tomorrow {
		return "Tomorrow’s calendar"
	}
	return "On your calendar"
}

// Sections keep the owner's order. Dated entries use the requested window,
// while tasks and decisions always reflect the moment of delivery.
func (b *MessageBrief) agenda(plan []briefItem, sections []string, tomorrow bool) {
	day, calendar := "Today", calendarTitle(tomorrow)
	if tomorrow {
		day = "Tomorrow"
	}
	for _, section := range sections {
		for _, item := range plan {
			switch section {
			case "decisions":
				if item.kind == "decision" {
					b.add("Waiting for you", item)
				}
			case "calendar":
				if item.kind == "calendar" {
					b.add(calendar, item)
				}
			case "reminders":
				switch item.kind {
				case "overnight":
					item.kind = "upcoming"
					b.add("Before morning", item)
				case "upcoming":
					b.add(day, item)
				}
			case "deadlines":
				if item.kind == "deadline" || item.kind == "obligation" {
					b.add(day, item)
				}
			case "completed":
				if item.kind == "progress" {
					b.add("Completed", item)
				}
			case "tasks":
				if item.kind == "task" {
					b.add("Next up", item)
				}
			}
		}
	}
}
