package inference

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strconv"

	"waddleby.local/waddleby/turn"
)

// Trace is opt-in for synthetic evaluations. Do not record arguments,
// attachments, transcripts, results or operator instructions here.
type Trace struct {
	// UsageAtCall parallels Calls in live evals. Equal counts mean no
	// provider usage update was observed between those tool requests.
	UsageAtCall []int    `json:"usageAtCall,omitempty"`
	Reasons     []string `json:"reasons,omitempty"`
	Prompt      string   `json:"prompt,omitempty"`
	Offered     []string `json:"-"`
	Evidence    []string `json:"-"`
	Skills      []string `json:"skills,omitempty"`
	Calls       []string `json:"calls,omitempty"`
	Rejected    []string `json:"rejected,omitempty"`
	ReadBytes   int      `json:"readBytes,omitzero"`
}

func (t *Trace) observe(params object) error {
	data, err := json.Marshal([]any{params["baseInstructions"], params["developerInstructions"], params["dynamicTools"]})
	if err != nil {
		return err
	}
	raw := jsontext.Value(data)
	if err := raw.Canonicalize(); err != nil {
		return err
	}
	t.Prompt = fmt.Sprintf("%x", sha256.Sum256(raw))
	// Steering replaces the session. Only its current offers authorize calls.
	t.Offered = nil
	if tools, ok := params["dynamicTools"].(jsontext.Value); ok {
		var groups []struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(tools, &groups); err != nil {
			return err
		}
		for _, g := range groups {
			for _, s := range g.Tools {
				t.Offered = append(t.Offered, s.Name)
			}
		}
	}
	return nil
}

func (s *session) readGuide(name string) string {
	body := s.guides()[name].body
	if t := s.trace; t != nil {
		t.Skills = append(t.Skills, name)
		// Inline guides are already part of the thread instructions.
		if t.Prompt != "" {
			t.ReadBytes += len(body)
			t.Prompt = fmt.Sprintf("%x", sha256.Sum256([]byte(t.Prompt+"\n"+name+"\n"+body)))
		}
	}
	return body
}

// Call is a synthetic app-server request. A replay uses the real tool
// handlers and the same scoped catalog as a live turn, without a model.
type Call struct {
	Tool string         `json:"tool"`
	Args jsontext.Value `json:"args"`
}

func Replay(ctx context.Context, r turn.Request, skills Skills, trace *Trace, calls []Call) (turn.Answer, error) {
	text, err := validatedTranscript(r, nil)
	if err != nil {
		return turn.Answer{}, err
	}
	s := newSession(r, Options{Trace: trace, Skills: skills})
	if _, err = s.threadParams(text); err != nil {
		return turn.Answer{}, err
	}
	s.out, s.threadID, s.turnID, s.confirmed = io.Discard, "fixture", "turn", true
	for i, c := range calls {
		if !slices.Contains(trace.Offered, c.Tool) {
			return turn.Answer{}, fmt.Errorf("tool %q was not offered", c.Tool)
		}
		id := strconv.Itoa(i + 1)
		data, err := json.Marshal(object{"threadId": s.threadID, "turnId": s.turnID, "callId": id, "namespace": "waddleby", "tool": c.Tool, "arguments": c.Args})
		if err != nil {
			return turn.Answer{}, err
		}
		if err := s.propose(frame{ID: jsontext.Value(id), Method: "item/tool/call", Params: data}, false); err != nil {
			return turn.Answer{}, err
		}
	}
	return turn.Answer{Proposals: s.proposals, Metrics: s.metrics}, nil
}
