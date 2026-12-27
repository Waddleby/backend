package inference

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/turn"
)

type PlanSession struct {
	s                 *session
	out               bytes.Buffer
	Instruction, Text string
	Tools             jsontext.Value
	// Images are data URLs from the latest call.
	Images []string
}

func NewPlanSession(ctx context.Context, r turn.Request, ext Options, updates <-chan turn.Update) (*PlanSession, error) {
	if ext.Trace == nil {
		ext.Trace = &Trace{}
	}
	started := time.Now()
	text, err := validatedTranscript(r, updates)
	if err != nil {
		return nil, err
	}
	s := newSession(r, ext)
	s.started, s.report, s.visit, s.search = started, r.Report, r.Visit, r.Search
	s.progress(turn.Starting)
	params, err := s.threadParams(text)
	if err != nil {
		return nil, err
	}
	base, _ := params["baseInstructions"].(string)
	tools, _ := params["dynamicTools"].(jsontext.Value)
	p := &PlanSession{s: s, Instruction: base + "\n" + params["developerInstructions"].(string), Text: text, Tools: tools}
	s.out, s.threadID, s.turnID, s.confirmed = &p.out, "responses", "turn", true
	return p, nil
}

// Setup has its own evidence validator, including bounded style choices.
func (p *PlanSession) ProfileSetup() bool { return p.s.scope.Purpose == "profile_setup" }
func (p *PlanSession) MainChat() bool     { return p.s.scope.Current == "Main Chat" }

func (p *PlanSession) Call(c Call, round int) (string, error) {
	s := p.s
	if !slices.Contains(s.trace.Offered, c.Tool) || len(s.calls) >= 24 {
		return "", errors.New("unavailable tool or limit")
	}
	s.metrics.ModelRounds = round
	id := strconv.Itoa(len(s.calls) + 1)
	data, err := json.Marshal(object{"threadId": s.threadID, "turnId": s.turnID, "callId": id, "namespace": "waddleby", "tool": c.Tool, "arguments": c.Args})
	if err != nil {
		return "", err
	}
	p.out.Reset()
	p.Images = nil
	if err = s.propose(frame{ID: jsontext.Value(id), Method: "item/tool/call", Params: data}, false); err != nil {
		return "", err
	}
	var reply struct {
		Result struct {
			Items []struct {
				Text  string `json:"text"`
				Image string `json:"imageUrl"`
			} `json:"contentItems"`
		} `json:"result"`
	}
	if json.Unmarshal(p.out.Bytes(), &reply) != nil || len(reply.Result.Items) == 0 {
		return "", errors.New("invalid handler response")
	}
	for _, item := range reply.Result.Items[1:] {
		p.Images = append(p.Images, item.Image)
	}
	return reply.Result.Items[0].Text, nil
}

func (p *PlanSession) Answer() turn.Answer {
	s := p.s
	return turn.Answer{Proposals: s.proposals, Metrics: s.metrics, Steps: s.steps, Sites: s.sites, Queries: s.queries}
}

// Withdraw drops the proposals accepted after an earlier point in this turn.
func (p *PlanSession) Withdraw(keep int) { p.s.proposals = p.s.proposals[:keep] }

func (p *PlanSession) Continue(started time.Time, prior []turn.Step) {
	p.s.started = started
	p.s.steps = prior
}
func (p *PlanSession) Progress(phase turn.Phase) { p.s.progress(phase) }
func (p *PlanSession) ModelStep(start time.Time, input, cached, output, total int64, failed bool) {
	p.s.step("model", "usage_update", start, failed, fields{"input tokens": strconv.FormatInt(input, 10), "cached tokens": strconv.FormatInt(cached, 10)}, fields{"output tokens": strconv.FormatInt(output, 10), "total so far": strconv.FormatInt(total, 10)})
}
func (p *PlanSession) Web(id string, action jsontext.Value) error {
	if !p.s.research || id == "" {
		return errors.New("unexpected research")
	}
	params, err := json.Marshal(object{"threadId": p.s.threadID, "turnId": p.s.turnID, "item": object{"id": id, "type": "webSearch", "action": action}})
	if err != nil {
		return err
	}
	return p.s.notify(frame{Method: "item/completed", Params: params})
}
func (p *PlanSession) Validate(text string) error {
	if len(text) > 32<<10 || !validText(text) {
		return errors.New("invalid answer")
	}
	if p.s.research && strings.TrimSpace(text) != "NO_UPDATE" && (!p.s.searched || p.s.team == "" && !hasSource(text)) {
		return errors.New("research requires search and a source")
	}
	return nil
}

// TurnProfile shares the same role and effort choices with the Codex adapter.
func (profiles Profiles) TurnProfile(r turn.Request) Preference {
	p := profiles.preference(r.Role, r.Difficult, r.Interactive)
	if p.Model == "" || p.Model == "auto" || p.Model == "default" {
		p.Model = "gpt-6.3-astra"
	}
	return p
}
