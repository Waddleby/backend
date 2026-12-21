package codex

import (
	"encoding/json/v2"
	"errors"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/contracts"
)

type Assessment struct {
	Change         string     `json:"change"`
	Summary        string     `json:"summary"`
	Why            string     `json:"why"`
	Aware          string     `json:"aware"`
	Resolved       string     `json:"resolved"`
	NeedsDecision  bool       `json:"needsDecision"`
	IfWait         string     `json:"ifWait"`
	Deadline       *time.Time `json:"deadline"`
	LatestUsefulAt *time.Time `json:"latestUsefulAt"`
	DeadlineBasis  string     `json:"deadlineBasis"`
	Evidence       []struct {
		ID    string `json:"id"`
		Rev   string `json:"rev"`
		Field string `json:"field"`
	} `json:"evidence"`
	Coverage      string     `json:"coverage"`
	SuggestedWake *time.Time `json:"suggestedWake"`
	WakeReason    *string    `json:"wakeReason"`
}

type assessmentSchema struct {
	Required   []string `json:"required"`
	Properties map[string]struct {
		Type any      `json:"type"`
		Enum []string `json:"enum"`
	} `json:"properties"`
}

var loadSchema = sync.OnceValues(func() (assessmentSchema, error) {
	var schema assessmentSchema
	err := json.Unmarshal([]byte(contracts.AssessmentSchema), &schema)
	return schema, err
})

func parseAssessment(raw []byte) (Assessment, error) {
	schema, err := loadSchema()
	if err != nil {
		return Assessment{}, errors.New("invalid embedded schema")
	}
	var a Assessment
	var fields map[string]any
	if json.Unmarshal(raw, &a, json.RejectUnknownMembers(true)) != nil || json.Unmarshal(raw, &fields) != nil {
		return Assessment{}, errors.New("invalid assessment")
	}
	// Go zero values alone cannot distinguish omitted keys, explicit nulls and false.
	for _, name := range schema.Required {
		value, present := fields[name]
		types, _ := schema.Properties[name].Type.([]any)
		nullable := slices.Contains(types, "null")
		if !present || (value == nil && !nullable) {
			return Assessment{}, errors.New("missing assessment field")
		}
		s, _ := value.(string)
		choices := schema.Properties[name].Enum
		if utf8.RuneCountInString(s) > 2000 || (len(choices) > 0 && !slices.Contains(choices, s)) {
			return Assessment{}, errors.New("invalid assessment field")
		}
	}
	if a.LatestUsefulAt != nil && a.Deadline != nil && a.LatestUsefulAt.After(*a.Deadline) {
		return Assessment{}, errors.New("inconsistent deadline")
	}
	if len(a.Evidence) > 16 {
		return Assessment{}, errors.New("too many citations")
	}
	// The peer receives one synthetic event, with only its summary in scope.
	for _, e := range a.Evidence {
		if e.ID != "fixture" || e.Rev != "1" || e.Field != "summary" {
			return Assessment{}, errors.New("unknown citation")
		}
	}
	if len(a.Evidence) == 0 {
		a.Change = "uncertain"
		a.Coverage = "unknown"
	}
	return a, nil
}
