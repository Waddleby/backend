package plan

import (
	"context"
	"encoding/json"
	"errors"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// Prompt returns the instructions and tool definitions that a turn would send
// first, without sending anything. An evaluation stores their fingerprint, so
// that a later comparison notices a change.
func Prompt(ctx context.Context, r turn.Request, ext inference.Options) (instructions string, tools []byte, err error) {
	var defined any
	if r.Browse {
		instructions, defined = inference.BrowseInstructions, browserTools
		if r.Alone {
			instructions, defined = instructions+"\n\n"+aloneInstructions, readingTools()
		}
	} else {
		if ext.Trace == nil {
			ext.Trace = &inference.Trace{}
		}
		s, err := inference.NewPlanSession(ctx, r, ext, nil)
		if err != nil {
			return "", nil, err
		}
		p, _, err := request(r, s, inference.Preference{}, "", ext.Trace)
		if err != nil {
			return "", nil, err
		}
		first, ok := p["input"].([]any)[0].(obj)
		if !ok {
			return "", nil, errors.New("missing instructions")
		}
		instructions, defined = first["content"].([]obj)[0]["text"].(string), p["tools"]
	}
	tools, err = json.Marshal(defined)
	return instructions, tools, err
}
