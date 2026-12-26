package plan

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
)

// An answer and its local proposals can be planned together. A read, a
// delegated task or any external action must still go through a normal round.
const batchInstruction = `
For a blocking question use finish_question alone. If a setting, rule or decision is unresolved, ask and wait. Do not save the instruction as memory. For established facts and preferences use finish_reply with only eligible save_memory notes in order. One invalid note rejects the whole batch. Copy each complete fact verbatim, preserving capitalization, punctuation and exceptions. For an area note put the area in area and quote just the fact in detail. Permission statements, including disclaimers, are never a style preference. Exclude them from all notes even when adjacent to a preference. Split unrelated subjects or scopes into distinct exact excerpts. Keep action requests separate from personal facts. Respect the save_memory scope rules. When a project decision comes with a general preference containing a numeric threshold, save only the decision. Acknowledge the complete threshold in the reply. If no notes qualify, just reply in text. Never claim persistence. Read evidence first only when needed. When one message holds several requests, none may be dropped. Make the calls for all of them in the same step, final calls included. You then get one more step for a reply that covers everything. Otherwise end with one terminal call or an ordinary text answer.`

// Main Chat notes are read months later, away from the message. The owner's
// words go in quote, where the server checks them, and detail is the note.
var mainInstruction = strings.NewReplacer(
	"Copy each complete fact verbatim, preserving capitalization, punctuation and exceptions.", "Put the owner's exact words in quote. If they already form one clear standalone sentence, repeat them unchanged in detail. Otherwise put a clean rewrite in detail, with every lasting exception. Do not paste casual or run-on wording into detail.",
	"Split unrelated subjects or scopes into distinct exact excerpts.", "Write one note per preference, even when one sentence holds two. Every standing rule your reply promises to follow needs its own note. A remark about particular messages or updates is no rule and no exception to one. Keep it out of every note. If it says which received updates were worth it, load rate_update and search_context in one step, find them with kind alerts and rate them together before the final reply. If only one was worth it, the others in that brief were not.",
).Replace(batchInstruction)

func bundle(tools []obj, allowed map[string]bool, main bool) bool {
	if len(tools) != 1 {
		return false
	}
	specs := tools[0]["tools"].([]obj)
	changed := false
	for i, spec := range specs {
		name := spec["name"].(string)
		var terminal, desc string
		var arg any
		switch name {
		case "save_memory":
			terminal = "finish_reply"
			desc = "Quote exact owner wording including all qualifications. Return the notes with the final reply. Do not encode tasks, permissions or pending requests as notes."
			if main {
				desc = "Keep all qualifications. Return the notes with the final reply. Do not encode tasks, permissions or pending requests as notes."
			}
			arg = obj{"type": "array", "minItems": 1, "maxItems": agenttools.Limit, "description": spec["description"], "items": noteSchema(spec["parameters"], main)}
		case "ask_feedback":
			terminal = "finish_question"
			desc = "Ask one trackable question. Use when blocked or the owner asks for choices. Wait for the answer before changing anything. " + spec["description"].(string)
			arg = spec["parameters"]
		default:
			continue
		}
		delete(allowed, name)
		allowed[terminal] = true
		changed = true
		specs[i] = obj{"name": terminal, "type": "function", "strict": false, "description": desc,
			"parameters": obj{"type": "object", "properties": obj{"reply": obj{"type": "string", "description": "Concise owner-facing reply, without claiming an action was completed."}, name: arg}, "required": []string{"reply", name}, "additionalProperties": false}}
	}
	return changed
}

type finalPlan struct {
	Text     string           `json:"reply"`
	Notes    []jsontext.Value `json:"save_memory"`
	Question jsontext.Value   `json:"ask_feedback"`
}

// A final call the server cannot accept must not cost the owner a finished answer.
// The model may correct the call once. Nothing from the batch is kept.
type rejectedCall string

func (r rejectedCall) Error() string { return "final call rejected: " + string(r) }

// A question about new notes comes once and leaves the correction available.
type noteQuestion string

func (q noteQuestion) Error() string { return "note questioned: " + string(q) }

func closeTurn(session *inference.PlanSession, trace *inference.Trace, owner, kind, raw string, round int) (string, error) {
	var plan finalPlan
	if !json.Valid([]byte(raw)) || jsonv2.Unmarshal([]byte(raw), &plan, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(plan.Text) == "" || len(plan.Text) > 32<<10 || len(plan.Notes) > agenttools.Limit {
		return "", errors.New("invalid final plan")
	}
	if kind == "finish_question" && (plan.Question == nil || plan.Notes != nil) || kind == "finish_reply" && (len(plan.Notes) == 0 || plan.Question != nil) {
		return "", errors.New("pending question and memory must stay separate")
	}
	for i, args := range plan.Notes {
		note, ok := grounded(owner, args, session.MainChat())
		if !ok && session.MainChat() {
			return "", rejectedCall("For a reworded note give quote, copied exactly from the current message. Copy area notes verbatim. Leave out a note the message does not support.")
		}
		if !ok {
			return "", rejectedCall("Copy each fact verbatim from the current message, or leave it out.")
		}
		plan.Notes[i] = note
	}
	notes := make([][]byte, len(plan.Notes))
	for i, args := range plan.Notes {
		notes[i] = args
	}
	if question := session.ReviewNotes(notes); question != "" {
		return "", noteQuestion(question)
	}
	calls := make([]inference.Call, 0, len(plan.Notes)+1)
	for _, args := range styleNotes(owner, plan.Notes) {
		calls = append(calls, inference.Call{Tool: "save_memory", Args: args})
	}
	if len(plan.Question) > 0 {
		calls = append(calls, inference.Call{Tool: "ask_feedback", Args: plan.Question})
	}
	if len(calls) == 0 {
		return "", errors.New("missing proposals")
	}
	before, rejected := len(session.Answer().Proposals), len(trace.Rejected)
	text, err := checkedReply(session, trace, round, calls, plan.Text)
	if err != nil && kind == "finish_reply" && len(trace.Rejected) > rejected {
		session.Withdraw(before)
		return "", rejectedCall(trace.Reasons[len(trace.Reasons)-1])
	}
	return text, err
}

func closeLocal(session *inference.PlanSession, trace *inference.Trace, kind, raw string, round int) (string, error) {
	var draft struct {
		Proposals []jsontext.Value `json:"proposals"`
		Reply     string           `json:"reply"`
	}
	name, ok := strings.CutPrefix(kind, "finish_")
	if !ok || jsonv2.Unmarshal([]byte(raw), &draft, jsonv2.RejectUnknownMembers(true)) != nil || len(draft.Proposals) < 1 || len(draft.Proposals) > localLimit(name) || strings.TrimSpace(draft.Reply) == "" || len(draft.Reply) > 2048 {
		return "", rejectedCall(fmt.Sprintf("Give proposals with 1 to %d entries and a reply of at most 2048 bytes. Call it again for another one.", localLimit(name)))
	}
	var calls []inference.Call
	for _, args := range draft.Proposals {
		calls = append(calls, inference.Call{Tool: name, Args: args})
	}
	before, rejected := len(session.Answer().Proposals), len(trace.Rejected)
	text, err := checkedReply(session, trace, round, calls, draft.Reply)
	if err != nil && len(trace.Rejected) > rejected {
		session.Withdraw(before)
		return "", rejectedCall(trace.Reasons[len(trace.Reasons)-1])
	}
	return text, err
}

func checkedReply(session *inference.PlanSession, trace *inference.Trace, round int, calls []inference.Call, text string) (string, error) {
	before := len(session.Answer().Proposals)
	if before+len(calls) > agenttools.Limit {
		return "", errors.New("proposal batch exceeds remaining limit")
	}
	rejected := len(trace.Rejected)
	for _, c := range calls {
		if c.Args.Kind() != '{' {
			return "", errors.New("expected proposal arguments")
		}
		if _, err := session.Call(c, round); err != nil {
			return "", err
		}
		if len(trace.Rejected) != rejected {
			return "", errors.New("proposal rejected")
		}
	}
	if len(session.Answer().Proposals) != before+len(calls) {
		return "", errors.New("incomplete proposal batch")
	}
	return strings.TrimSpace(text), nil
}

// Main Chat can reword a note when it also quotes the words it rests on.
func noteSchema(parameters any, main bool) any {
	data, ok := parameters.(json.RawMessage)
	var schema obj
	if !ok || !main || json.Unmarshal(data, &schema) != nil {
		return parameters
	}
	props := schema["properties"].(obj)
	props["quote"] = obj{"type": "string", "minLength": minQuote, "maxLength": 1024, "description": "The part of the current owner message this note rests on, copied exactly. Never quote a calendar, email or earlier message. The owner sees detail only."}
	props["detail"].(obj)["description"] = "The note as the owner will read it months later. Repeat the quote unchanged when it is already one clear standalone sentence, such as “For future invoices, list the hours first.”, and always for an area note. Rewrite only casual, run-on or context-dependent wording, as a clean sentence in their language and first person. Keep every lasting condition, exception and number. Leave out anything that is only about particular messages, updates or today. For the quote “check the train app yourself” write “Look up train times instead of asking me.” For “nothing before 9 pls” write “I don't take trains before 9.”"
	schema["required"] = []string{"quote", "detail", "section"}
	return schema
}

// A fragment this short could appear in any message and supports nothing.
const minQuote = 8

// An inference can be discussed in the answer. A durable note must be
// supported by an exact excerpt from the current owner message. The quote
// is evidence only and is dropped before the note is proposed.
func grounded(owner string, args jsontext.Value, main bool) (jsontext.Value, bool) {
	if strings.HasPrefix(owner, "Response to “") {
		_, answer, ok := strings.Cut(owner, "”. Feedback: ")
		if !ok {
			return nil, false
		}
		owner = answer
	}
	var note struct {
		Detail string `json:"detail"`
		Area   string `json:"area"`
		Quote  string `json:"quote"`
	}
	var fields map[string]jsontext.Value
	if jsonv2.Unmarshal(args, &note) != nil || jsonv2.Unmarshal(args, &fields) != nil || strings.TrimSpace(note.Detail) == "" {
		return nil, false
	}
	if !strings.Contains(owner, note.Detail) {
		quote := strings.TrimSpace(note.Quote)
		if !main || note.Area != "" || utf8.RuneCountInString(quote) < minQuote || !strings.Contains(owner, quote) {
			return nil, false
		}
	}
	if main {
		delete(fields, "quote")
	}
	kept, err := jsonv2.Marshal(fields, jsonv2.Deterministic(true))
	return kept, err == nil
}

// Keep a single review card when the model split a style-only instruction
// across notes. Never join mixed sections, scopes or text across a gap.
func styleNotes(owner string, notes []jsontext.Value) []jsontext.Value {
	if len(notes) < 2 || len(owner) > 1024 {
		return notes
	}
	var parts []string
	for _, raw := range notes {
		var n struct {
			Section string `json:"section"`
			Detail  string `json:"detail"`
		}
		if jsonv2.Unmarshal(raw, &n, jsonv2.RejectUnknownMembers(true)) != nil || n.Section != "communication" || strings.TrimSpace(n.Detail) == "" {
			return notes
		}
		parts = append(parts, n.Detail)
	}
	if strings.Join(parts, " ") != owner {
		return notes
	}
	merged, err := jsonv2.Marshal(map[string]string{"section": "communication", "detail": owner})
	if err != nil {
		return notes
	}
	return []jsontext.Value{merged}
}
