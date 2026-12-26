package chat

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

// Resolve visible conversation text and opened memory revisions on demand.
// They must never be copied into inference_attempts.
type MessageTrace struct {
	Input    string         `json:"input,omitempty"`
	Output   string         `json:"output,omitempty"`
	Message  string         `json:"messageId"`
	Topic    string         `json:"topicId"`
	Attempts []TraceAttempt `json:"attempts"`
}

type TraceAttempt struct {
	Profiles    []string     `json:"profiles,omitempty"`
	Kind        string       `json:"kind"`
	Outcome     string       `json:"outcome"`
	Disposition string       `json:"disposition"`
	Recovered   bool         `json:"recovered"`
	Started     time.Time    `json:"startedAt"`
	Offset      int64        `json:"offsetMs"`
	Duration    *int64       `json:"durationMs,omitempty"`
	Metrics     turn.Metrics `json:"metrics"`
	Steps       []turn.Step  `json:"steps"`
	Actions     []string     `json:"actions,omitempty"`
}

func traceSteps(steps []turn.Step) []turn.Step {
	clean := []turn.Step{}
	for _, step := range steps {
		if len(clean) == 128 {
			break
		}
		if step.Valid() {
			clean = append(clean, step)
		}
	}
	return clean
}

func (s *Store) Trace(ctx context.Context, id string) (Page, error) {
	if !ValidID(id) {
		return Page{}, ErrWorkInvalid
	}
	trace := MessageTrace{Message: id}
	page := Page{Mode: ProtocolMode, Messages: []Message{}, Trace: &trace}
	err := s.db.QueryRow(ctx, `WITH visible AS (
        SELECT m.id,m.topic_id,m.reply_to,e.steered_into,m.author,
               CASE WHEN m.author='owner' THEN coalesce(e.steered_into,m.id) ELSE m.reply_to END trigger_id
        FROM messages m
        JOIN chat_entries e ON e.message_id=m.id JOIN topics t ON t.id=m.topic_id
        WHERE m.id=$1 AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL AND m.author IN ('owner','assistant')
        AND NOT EXISTS(SELECT FROM chat_requests WHERE legacy_turn_id=m.id)
        AND (t.is_chat OR t.in_workspace AND t.codex_visible)
        AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=m.id)
    ), conversation AS (
        SELECT m.author,m.body,e.seq FROM visible v JOIN messages m ON m.topic_id=v.topic_id
        JOIN chat_entries e ON e.message_id=m.id
        WHERE m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
          AND NOT EXISTS(SELECT FROM attention_waiting WHERE message_id=m.id)
          AND NOT EXISTS(SELECT FROM chat_requests WHERE legacy_turn_id=m.id)
          AND ((m.author='owner' AND (m.id=v.trigger_id OR e.steered_into=v.trigger_id))
            OR (m.author='assistant' AND (m.id=v.id OR v.author='owner' AND m.reply_to=v.trigger_id)))
    ), jobs AS (
        SELECT id FROM visible UNION SELECT reply_to FROM visible
        UNION SELECT steered_into FROM visible
        UNION SELECT r.turn_id FROM visible v JOIN chat_schedule_runs r ON r.message_id=v.id
        JOIN chat_schedules s ON s.id=r.schedule_id AND s.topic_id=v.topic_id
        UNION SELECT coalesce(e.batch_id,e.id) FROM visible v JOIN connector_events e
          ON e.message_id=v.id AND e.topic_id=v.topic_id
    ), runs AS (
        SELECT a.*,e.run_info->'actions' actions,min(a.started_at) OVER () first
        FROM jobs j JOIN inference_attempts a ON a.job_id=j.id
        LEFT JOIN chat_entries e ON e.message_id=j.id AND a.disposition='committed'
    )
    SELECT (SELECT id::text FROM topics WHERE is_chat),v.topic_id::text,
      coalesce((SELECT string_agg(body,E'\n\n' ORDER BY seq) FROM conversation WHERE author='owner'),''),
      coalesce((SELECT body FROM conversation WHERE author='assistant' ORDER BY seq LIMIT 1),''),
      (SELECT coalesce(jsonb_agg(jsonb_build_object(
        'kind',kind,'outcome',outcome,'disposition',disposition,'recovered',recovered,
        'startedAt',date_trunc('second',started_at),'offsetMs',floor(extract(epoch FROM started_at-first)*1000),
        'durationMs',floor(extract(epoch FROM finished_at-started_at)*1000),
        'profiles',coalesce(inputs->'profiles','[]'::jsonb),'metrics',metrics,'steps',
        coalesce((SELECT jsonb_agg(CASE WHEN step->>'name'='memory_read' AND step#>>'{output,status}'='ok' THEN
            jsonb_set(step,'{output,note}',to_jsonb(coalesce((
                SELECT n.content_key FROM memory_reads r JOIN memory_records n USING(ref) JOIN topics t ON t.id=n.book
                WHERE r.attempt=runs.id AND r.opened AND r.ref::text=step#>>'{input,ref}'
                  AND n.revision::text=step#>>'{output,revision}' AND NOT n.disputed
                  AND (n.expires_at IS NULL OR n.expires_at>now()) AND t.state='active'
                  AND (t.is_chat OR t.id=v.topic_id AND t.in_workspace AND t.codex_visible)
            ),'This revision is no longer available.')))
            ELSE step END ORDER BY pos) FROM jsonb_array_elements(steps) WITH ORDINALITY AS entries(step,pos)), '[]'::jsonb),
        'actions',coalesce(actions,'[]'::jsonb))
        ORDER BY started_at,id),'[]'::jsonb) FROM runs)
    FROM visible v`, id).Scan(&page.ChatID, &trace.Topic, &trace.Input, &trace.Output, &trace.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return Page{}, ErrWorkChanged
	}
	if err != nil {
		return Page{}, err
	}
	for _, a := range trace.Attempts {
		for _, step := range a.Steps {
			if step.Name == "memory_search" {
				if err := s.searchedNotes(ctx, trace.Topic, step.Output); err != nil {
					return Page{}, err
				}
			}
			if step.Name == "memory_read" && step.Output["status"] == "ok" {
				key := step.Output["note"]
				if key != "" && key != withdrawnNote {
					if err := content.Memory.Load(&key); err != nil {
						return Page{}, err
					}
					step.Output["note"] = key
				}
			}
		}
	}
	trace.describeSteps()
	return page, nil
}

const withdrawnNote = "This revision is no longer available."

// searchedNotes replaces each reference with the note's current text, if the
// conversation can still see the same revision.
func (s *Store) searchedNotes(ctx context.Context, topic string, output map[string]string) error {
	for key, value := range output {
		label, ref, ok := strings.Cut(value, turn.NoteMark)
		if !ok || !strings.HasPrefix(key, "match ") {
			continue
		}
		note := withdrawnNote
		_, revision, _ := strings.Cut(label, "revision ")
		if ValidID(ref) {
			var body string
			err := s.db.QueryRow(ctx, `SELECT n.content_key FROM memory_records n JOIN topics t ON t.id=n.book
 WHERE n.ref=$1 AND n.revision::text=$2 AND NOT n.disputed AND (n.expires_at IS NULL OR n.expires_at>now())
 AND t.state='active' AND (t.is_chat OR t.id=$3 AND t.in_workspace AND t.codex_visible)`, ref, revision, topic).Scan(&body)
			if err == nil {
				err = content.Memory.Load(&body)
				note = body
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		output[key] = label + " · " + note
	}
	return nil
}

// Estimate public text API rates only on retrieval. Plan quota is not an API
// invoice. A tool's result tokens count toward the following model call.
func roundEstimate(model, tier string, input, cached, output int64) string {
	if input < 0 || cached < 0 || cached > input || output < 0 || input+output == 0 {
		return "Unavailable"
	}
	var rate float64
	switch model {
	case "gpt-6.3-astra", "gpt-6.2-astra":
		rate = 8
	case "gpt-6.2-sol":
		rate = 2
	default:
		return "Unavailable"
	}
	switch tier {
	case "default", "standard", "":
	case "priority", "fast":
		rate *= 2
	case "ultrafast":
		if model == "gpt-6.3-astra" {
			return "Unavailable"
		}
		rate *= 6
	default:
		return "Unavailable"
	}
	in, out := rate, rate*5
	if input > 272000 {
		in *= 2
		out *= 1.5
	}
	usd := (float64(input-cached)*in + float64(cached)*in/20 + float64(output)*out) / 1e6
	return fmt.Sprintf("≈ US$%.6f", usd)
}

func (t *MessageTrace) describeSteps() {
	for idx := range t.Attempts {
		a := &t.Attempts[idx]
		previous := -1
		for i := range a.Steps {
			s := &a.Steps[i]
			if s.Kind == "phase" {
				continue
			}
			if s.Output == nil {
				s.Output = map[string]string{}
			}
			if s.Kind != "model" {
				s.Output["usage"] = "No separate model usage reported. Tool results count when read by the model."
				continue
			}
			if s.Input == nil {
				s.Input = map[string]string{}
			}
			input, ein := strconv.ParseInt(s.Input["input tokens"], 10, 64)
			cached, ec := strconv.ParseInt(s.Input["cached tokens"], 10, 64)
			output, eout := strconv.ParseInt(s.Output["output tokens"], 10, 64)
			if ein == nil && ec == nil && eout == nil && input >= cached && cached >= 0 && output >= 0 && input+output > 0 {
				s.Output["round tokens"] = strconv.FormatInt(input+output, 10)
				s.Output["estimated API cost"] = roundEstimate(a.Metrics.Model, a.Metrics.Tier, input, cached, output)
			} else {
				s.Output["usage"] = "Not reported"
			}
			s.Input["model"] = a.Metrics.Model
			if previous < 0 && t.Input != "" && a.Kind == "chat" {
				s.Input["message"] = t.Input
			}
			var calls []string
			for _, step := range a.Steps[previous+1 : i] {
				if step.Kind == "tool" || step.Kind == "web" {
					name := step.Name
					if tool := step.Input["tool"]; tool != "" {
						name = tool
					}
					calls = append(calls, name)
				}
			}
			if len(calls) > 0 {
				names := strings.Join(calls, ", ")
				s.Input["tool results"] = names
				if previous >= 0 {
					a.Steps[previous].Output["requested tools"] = names
				}
			}
			previous = i
		}
		if previous >= 0 && t.Output != "" && a.Kind == "chat" && a.Disposition == "committed" {
			a.Steps[previous].Output["reply"] = t.Output
		}
	}
}
