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
	s.lookUpWith(ctx, ext.LookUp)
	s.progress(turn.Starting)
	params, err := s.threadParams(text)
	if err != nil {
		return nil, err
	}
	base, _ := params["baseInstructions"].(string)
	tools, _ := params["dynamicTools"].(jsontext.Value)
	p := &PlanSession{s: s, Instruction: base + "\n" + params["developerInstructions"].(string), Text: text, Tools: tools}
	s.out = &p.out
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
	data, err := json.Marshal(object{"callId": id, "tool": c.Tool, "arguments": c.Args})
	if err != nil {
		return "", err
	}
	p.out.Reset()
	p.Images = nil
	if err = s.propose(frame{ID: jsontext.Value(id), Params: data}); err != nil {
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
	var a webAction
	if !p.s.research || id == "" || json.Unmarshal(action, &a) != nil {
		return errors.New("unexpected research")
	}
	p.s.web(a)
	return nil
}

// Browsed counts a page that the browsing agent read as research.
func (p *PlanSession) Browsed(goal string) {
	p.s.searched = true
	p.s.step("web", "use_browser", time.Time{}, false, fields{"goal": displayValue(goal)}, fields{"status": "Completed"})
}

func (p *PlanSession) Validate(text string) error {
	if len(text) > 32<<10 || !validText(text) {
		return errors.New("invalid answer")
	}
	if p.s.quick {
		if strings.TrimSpace(text) != "NO_UPDATE" && !p.s.searched {
			return errors.New("a lookup requires a search")
		}
		return nil
	}
	if p.s.research && strings.TrimSpace(text) != "NO_UPDATE" && (!p.s.searched || p.s.team == "" && !hasSource(text)) {
		return errors.New("research requires search and a source")
	}
	return nil
}

// TurnProfile resolves the model and effort for one turn.
func (profiles Profiles) TurnProfile(r turn.Request) Preference {
	p := profiles.preference(r.Role, r.Difficult, r.Interactive)
	if r.Quick {
		p = profiles.lookUp()
	}
	switch {
	case r.Role == turn.Wren && (p.Model == "" || p.Model == "auto"):
		// Sorting updates is the most frequent job and needs less than the others.
		p.Model = "gpt-6.2-sol"
	case p.Model == "" || p.Model == "auto" || p.Model == "default":
		p.Model = "gpt-6.3-astra"
	}
	return p
}
