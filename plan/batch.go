package plan

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
)

// An answer and its local proposals can be planned together. A read, a
// delegated task or any external action must still go through a normal round.
const batchInstruction = `
For a blocking question use finish_question alone. If a setting, rule or decision is unresolved, ask and wait. Do not save the instruction as memory. For established facts and preferences use finish_reply with only eligible save_memory notes in order. One invalid note rejects the whole batch. Copy each complete fact verbatim, preserving capitalization, punctuation and exceptions. For an area note put the area in area and quote just the fact in detail. Permission statements, including disclaimers, are never a style preference. Exclude them from all notes even when adjacent to a preference. Split unrelated subjects or scopes into distinct exact excerpts. Keep action requests separate from personal facts. Respect the save_memory scope rules. When a project decision comes with a general preference containing a numeric threshold, save only the decision. Acknowledge the complete threshold in the reply. If no notes qualify, just reply in text. Never claim persistence. Read evidence first only when needed. End with one terminal call or an ordinary text answer.`

func bundle(tools []obj, allowed map[string]bool) bool {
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
			arg = obj{"type": "array", "minItems": 1, "maxItems": agenttools.Limit, "description": spec["description"], "items": spec["parameters"]}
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

// A note the server cannot accept must not cost the owner a finished answer.
// The model may correct the call once. Nothing from the batch is kept.
type rejectedNote string

func (r rejectedNote) Error() string { return "note rejected: " + string(r) }

func closeTurn(session *inference.PlanSession, trace *inference.Trace, owner, kind, raw string, round int) (string, error) {
	var plan finalPlan
	if !json.Valid([]byte(raw)) || jsonv2.Unmarshal([]byte(raw), &plan, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(plan.Text) == "" || len(plan.Text) > 32<<10 || len(plan.Notes) > agenttools.Limit {
		return "", errors.New("invalid final plan")
	}
	if kind == "finish_question" && (plan.Question == nil || plan.Notes != nil) || kind == "finish_reply" && (len(plan.Notes) == 0 || plan.Question != nil) {
		return "", errors.New("pending question and memory must stay separate")
	}
	plan.Notes = styleNotes(owner, plan.Notes)
	calls := make([]inference.Call, 0, len(plan.Notes)+1)
	for _, args := range plan.Notes {
		if !quoted(owner, args) {
			return "", rejectedNote("Copy each fact verbatim from the current message, or leave it out.")
		}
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
		return "", rejectedNote(trace.Reasons[len(trace.Reasons)-1])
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
		return "", errors.New("invalid local proposal")
	}
	var calls []inference.Call
	for _, args := range draft.Proposals {
		calls = append(calls, inference.Call{Tool: name, Args: args})
	}
	return checkedReply(session, trace, round, calls, draft.Reply)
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

// An inference can be discussed in the answer. A durable note in this
// experiment must be supported by an exact excerpt from the current owner.
func quoted(owner string, args jsontext.Value) bool {
	if strings.HasPrefix(owner, "Response to “") {
		_, answer, ok := strings.Cut(owner, "”. Feedback: ")
		if !ok {
			return false
		}
		owner = answer
	}
	var note struct {
		Detail string `json:"detail"`
	}
	return jsonv2.Unmarshal(args, &note) == nil && strings.TrimSpace(note.Detail) != "" && strings.Contains(owner, note.Detail)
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
