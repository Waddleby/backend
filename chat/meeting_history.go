package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

type meetingPoint struct {
	Replaces string `json:"replaces,omitempty"`
	Text     string `json:"text"`
	Quote    string `json:"quote"`
}
type meetingNotes struct {
	Summary   string   `json:"summary"`
	Decisions []string `json:"decisions"`
	Agenda    []string `json:"agenda"`
}

// Require an excerpt from the authorized file. Neither the transcript nor
// speaker identities are copied into the recurring meeting index.
func (c *assistantCheck) supported(points []meetingPoint) []string {
	var result []string
	for _, p := range points {
		if len(result) >= 3 {
			break
		}
		p.Text, p.Quote = agenttools.OneLine(p.Text), agenttools.OneLine(p.Quote)
		if !agenttools.Text(p.Text, 220) || !agenttools.Text(p.Quote, 320) || len(strings.Fields(p.Quote)) < 3 {
			continue
		}
		found := false
		c.notes.Range(func(text, _ any) bool { found = agenttools.Quotes(text.(string), p.Quote); return !found })
		if found {
			result = append(result, strings.Join(strings.Fields(p.Text), " "))
		}
	}
	return result
}
func (c *assistantCheck) keepMeeting(ctx context.Context, tx pgx.Tx, turn, raw string, zone *time.Location) error {
	event, ok := parseAppointment(c.Event, zone)
	if !ok || !c.read.Load() {
		return nil
	}
	var answer struct {
		Summary   string         `json:"summary"`
		Decisions []meetingPoint `json:"decisions"`
		Agenda    []meetingPoint `json:"agenda"`
	}
	if json.Unmarshal([]byte(raw), &answer) != nil {
		return nil
	}
	summary := []rune(strings.Join(strings.Fields(answer.Summary), " "))
	notes := meetingNotes{string(summary[:min(len(summary), 280)]), c.supported(answer.Decisions), c.supported(answer.Agenda)}
	_, err := tx.Exec(ctx, `INSERT INTO meeting_history(run_id,series,slot,occurred,notes)
 SELECT id,$2,$3,$4,$5 FROM chat_schedule_runs WHERE turn_id=$1 AND outcome='running'
 ON CONFLICT DO NOTHING`, turn, c.Series, c.Slot, event.start, notes)
	return err
}

// The current occurrence must still be in the fresh, permitted inventory.
// Only earlier, delivered recaps on the same conversation can contribute.
const priorMeetings = `SELECT h.* FROM meeting_history h
 JOIN chat_schedule_runs r ON r.id=h.run_id AND r.outcome='delivered'
 JOIN messages m ON m.id=r.message_id AND m.topic_id=$1 AND m.erased_at IS NULL
 JOIN chat_entries entry ON entry.message_id=m.id
 WHERE h.series=$2 AND h.occurred<$3 AND h.occurred>=$3::timestamptz-interval '90 days'
 AND entry.seq>coalesce((SELECT context_floor FROM chat_memory WHERE chat_id=m.topic_id),0)
 ORDER BY h.occurred DESC LIMIT 6`

func (b *MessageBrief) continueSeries(ctx context.Context, tx pgx.Tx, topic string, m *meetingPlan, now time.Time) error {
	if m == nil || m.source.Meeting == nil {
		return nil
	}
	if len(m.source.Meeting.Contacts) > 0 {
		var labels []string
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT label FROM people_projection WHERE guest<>'' AND guest=ANY($1) ORDER BY label LIMIT 8)`, m.source.Meeting.Contacts).Scan(&labels); err != nil {
			return err
		}
		if len(labels) > 0 {
			b.note("Invited contacts · "+m.title, strings.Join(labels, ", "))
		}
	}
	if m.source.Meeting.Series == "" {
		return nil
	}
	var notes meetingNotes
	var last time.Time
	var tasks []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		State string `json:"state"`
		Next  string `json:"next"`
		Work  string `json:"work"`
	}
	err := tx.QueryRow(ctx, `WITH prior AS MATERIALIZED (`+priorMeetings+`)
 SELECT notes,occurred,(SELECT coalesce(jsonb_agg(x),'[]') FROM (
 SELECT c.id,c.title,c.state,c.next_step AS next,
 (SELECT a.title FROM commitment_assignments a WHERE a.commitment=c.id ORDER BY a.id LIMIT 1) AS work
 FROM chat_commitments c
 WHERE c.topic_id=$1 AND EXISTS(SELECT FROM commitment_sources s JOIN prior p ON p.slot=s.meeting_slot WHERE s.commitment=c.id)
 AND (c.state IN ('waiting','due') OR c.state='done' AND c.updated_at>=(SELECT max(occurred) FROM prior))
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=c.id AND sn.resume_at>$4)
 ORDER BY c.state='done',c.due_at,c.id LIMIT 5) x)
 FROM prior ORDER BY occurred DESC LIMIT 1`, topic, m.source.Meeting.Series, m.start, now).Scan(&notes, &last, &tasks)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	heading := m.title + " · " + last.In(now.Location()).Format("Jan 2")
	if len(notes.Decisions) == 0 {
		b.note("Last time · "+heading, notes.Summary)
	}
	for _, v := range notes.Decisions {
		b.note("Decisions · "+heading, v)
	}
	for _, task := range tasks {
		if task.State == "done" {
			b.note("Completed since then", task.Title)
			continue
		}
		text := task.Title
		if task.Next != "" {
			text += " · " + task.Next
		}
		if task.Work != "" {
			text += " · Linked work: " + task.Work
		}
		b.add("Still open · "+m.title, briefItem{id: task.ID, topic: topic, kind: "obligation", body: text})
	}
	// Only exact issue links from this series can bring in newer reports.
	var updates []string
	err = tx.QueryRow(ctx, `WITH prior AS MATERIALIZED (`+priorMeetings+`)
 SELECT ARRAY(SELECT left(r.summary,200) FROM visible_reports r JOIN known_nodes n ON n.id=r.issue
 JOIN connector_events e ON e.id=r.event_id
 WHERE r.topic_id=$1 AND r.observed>$4 AND NOT r.duplicate AND attention_allowed(e.notice_area,$5::text::timestamp,false)
 AND EXISTS(SELECT FROM commitment_sources s JOIN prior p ON p.slot=s.meeting_slot
 WHERE strpos(s.ref,'/')>0 AND (s.ref=n.ref OR s.ref='github/'||lower(n.ref)))
 ORDER BY r.observed DESC LIMIT 3)`, topic, m.source.Meeting.Series, m.start, last, wall(now)).Scan(&updates)
	if err != nil {
		return err
	}
	for _, text := range updates {
		b.note("Since then · "+m.title, text)
	}
	for _, v := range notes.Agenda {
		b.note("Discuss next · "+m.title, v)
	}
	return nil
}

func (c *assistantCheck) earlierDecisions(ctx context.Context, tx pgx.Tx, topic string, zone *time.Location) ([]string, error) {
	if c.Series == "" || c.Calendar == "" {
		return nil, nil
	}
	a, ok := parseAppointment(c.Event, zone)
	if !ok {
		return nil, nil
	}
	var prior []string
	err := tx.QueryRow(ctx, `WITH prior AS (`+priorMeetings+`)
 SELECT ARRAY(SELECT decision FROM prior p CROSS JOIN LATERAL jsonb_array_elements_text(
 CASE WHEN jsonb_typeof(notes->'decisions')='array' THEN notes->'decisions' ELSE '[]'::jsonb END) decision
 GROUP BY decision ORDER BY max(occurred) DESC,decision LIMIT 6)`, topic, c.Series, a.start).Scan(&prior)
	return prior, err
}
