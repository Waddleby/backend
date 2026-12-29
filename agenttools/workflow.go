package agenttools

import (
	"encoding/json/v2"
	"slices"
	"strings"
)

type WorkflowAction struct {
	Account string `json:"account"`
	Tool    string `json:"tool"`
	Detail  string `json:"detail"`
}

func WorkflowPlan(raw string) []WorkflowAction {
	var steps []WorkflowAction
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &steps, json.RejectUnknownMembers(true)) != nil || len(steps) < 2 || len(steps) > 6 {
		return nil
	}
	for i := range steps {
		steps[i].Detail = OneLine(steps[i].Detail)
		s := steps[i]
		if !Text(s.Account, 128) || !Text(s.Tool, 128) || !Text(s.Detail, 320) || strings.TrimSpace(s.Detail) == "" || slices.Contains(steps[:i], s) {
			return nil
		}
	}
	return steps
}
