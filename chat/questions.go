package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type presentation struct {
	Input    string   `json:"input,omitempty"`
	Version  int      `json:"version"`
	Kind     string   `json:"kind"`
	Mode     string   `json:"mode,omitempty"`
	Prompt   string   `json:"prompt,omitempty"`
	Options  []option `json:"options,omitempty"`
	Comment  string   `json:"comment,omitempty"`
	Selected []string `json:"selected,omitempty"`
	// Only for a coding agent that waits in T3 Code.
	Thread    *agenttools.CodingThread    `json:"thread,omitempty"`
	Questions []agenttools.CodingQuestion `json:"questions,omitempty"`
	Outcome   string                      `json:"outcome,omitempty"`
}

// MarshalJSONTo projects the same card for history, pending decisions and sync.
// The model never supplies the component kind, IDs, selection or action.
func (r Request) MarshalJSONTo(enc *jsontext.Encoder) error {
	p := &r.Proposal
	card := presentation{Version: 1, Kind: p.Tool}
	if p.Tool == "ask_feedback" {
		card.Input, p.Input = p.Input, ""
		card.Prompt, card.Mode, card.Selected = p.Detail, "text", r.Selections
		if len(r.Selections) > 0 {
			_, card.Comment, _ = strings.Cut(r.Answer, "\n")
		}
		if len(p.Choices) > 0 {
			card.Mode = "single"
			if p.Multiple != nil && *p.Multiple {
				card.Mode = "multiple"
			}
			for i, label := range p.Choices {
				id := strconv.Itoa(i + 1)
				card.Options = append(card.Options, option{id, label})
				p.Detail += "\n" + id + ". " + label
			}
		}
	}
	if c := r.Coding; c != nil {
		card.Thread, card.Questions, card.Outcome = c.Thread, c.Questions, c.Outcome
	}
	p.Choices, p.Multiple, r.Selections, r.Coding = nil, nil, nil, nil
	type wire Request
	return json.MarshalEncode(enc, struct {
		wire
		Presentation presentation `json:"presentation"`
	}{wire(r), card})
}

// Accept IDs in display order. An owner can also type a different answer.
func feedbackAnswer(p agenttools.Proposal, ids []string, text string) (string, error) {
	if p.Tool != "ask_feedback" || len(ids) > 1 && (p.Multiple == nil || !*p.Multiple) {
		return "", ErrWorkInvalid
	}
	var selected []string
	for i, label := range p.Choices {
		if len(selected) < len(ids) && ids[len(selected)] == strconv.Itoa(i+1) {
			selected = append(selected, label)
		}
	}
	if len(selected) != len(ids) {
		return "", ErrWorkInvalid
	}
	if len(selected) > 0 {
		note := strings.TrimSpace(text)
		text = strings.Join(selected, ", ")
		if note != "" {
			text += "\n" + note
		}
	}
	if strings.TrimSpace(text) == "" || len(text) > 4096 {
		return "", ErrWorkInvalid
	}
	return text, nil
}

// The model can identify a question, never supply an answer. Only the text
// of this ordinary owner turn is eligible. No permission prompt enters this set.
type openQuestion struct {
	ID        string   `json:"id"`
	Prompt    string   `json:"prompt"`
	Choices   []string `json:"choices,omitempty"`
	Delegated bool     `json:"delegated,omitzero"`
}

// chosen matches an answer that is nothing but the label of one choice, as
// people say or type it. Any other wording stays the owner's own text.
func chosen(choices []string, text string) []string {
	plain := func(s string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
	}
	var ids []string
	for i, label := range choices {
		if said := plain(text); said != "" && said == plain(label) {
			ids = append(ids, strconv.Itoa(i+1))
		}
	}
	if len(ids) != 1 {
		return nil
	}
	return ids
}

// A call can also answer what it led to in another topic. That question
// continues in its own conversation, like one from a worker.
func (j *Job) openQuestions(ctx context.Context, tx pgx.Tx) ([]openQuestion, error) {
	if !j.interactive || j.callback != "" || j.task != "" || j.file != nil || currentOnly(j.owner) || len(j.owner) > 4096 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT r.id::text,r.proposal->>'detail',r.proposal->'choices',
 r.task_id IS NOT NULL OR r.topic_id<>$1 OR EXISTS(SELECT FROM agent_callbacks a WHERE a.question_id=r.message_id)
 FROM chat_requests r JOIN chat_entries e ON e.message_id=r.message_id JOIN messages m ON m.id=e.message_id
 WHERE (r.topic_id=$1 OR EXISTS(SELECT FROM chat_entries mine JOIN chat_entries spoken ON spoken.voice_call=mine.voice_call
  JOIN messages asked ON asked.id=spoken.message_id JOIN messages reply ON reply.reply_to=asked.id JOIN chat_topic_links l ON l.message_id=reply.id
  WHERE mine.message_id=$3 AND l.topic_id=r.topic_id AND r.created_at>=asked.created_at))
 AND r.state='pending' AND r.proposal->>'tool'='ask_feedback' AND coalesce(r.proposal->>'source','') NOT IN ('`+quietSource+`','`+searchSource+`')
 AND e.seq<$2 AND m.erased_at IS NULL AND NOT e.private_input
 AND e.seq>(SELECT coalesce(max(context_floor),0) FROM chat_memory cm JOIN topics t ON t.id=cm.chat_id WHERE t.is_chat OR t.id=$1)
 AND EXISTS(SELECT FROM messages x WHERE x.id=$3 AND x.author='owner' AND x.body=$4 AND x.erased_at IS NULL)
 AND NOT EXISTS(SELECT FROM chat_quotes q WHERE q.message_id=$3 AND (q.quoted_id<>r.message_id OR q.correction_for IS NOT NULL))
 ORDER BY e.seq DESC LIMIT 3`, j.topic, j.seq, j.id, j.owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[openQuestion])
}

func (j *Job) answerInConversation(ctx context.Context, tx pgx.Tx, id string) error {
	for _, q := range j.questions {
		if q.ID != id {
			continue
		}
		if len(j.accepted) > 0 {
			return ErrWorkChanged
		}
		answer, picked := j.owner, chosen(q.Choices, j.owner)
		if q.Delegated {
			if picked != nil {
				answer = ""
			}
			change := WorkChange{Action: "answer", Target: id, Answer: answer, Selections: picked, fromProposal: true}
			if err := change.resolve(ctx, tx); err != nil {
				return err
			}
			return publishWork(ctx, tx)
		}
		// The current turn is already the continuation. Keep its own sequence.
		if picked != nil {
			n, _ := strconv.Atoi(picked[0])
			answer = q.Choices[n-1]
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_requests SET answer=$1,state='answered',resolved_at=now(),response_seq=$2,selections=coalesce($5::text[],'{}')
   WHERE id=$3 AND topic_id=$4 AND state='pending' AND proposal->>'tool'='ask_feedback'`, answer, j.seq, id, j.topic, picked)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errNewInput
		}
		return nil
	}
	return ErrWorkInvalid
}
