package evals

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// A fictional home behind the real tool descriptions and argument checks.
// Nothing connects anywhere, and a proposed action only ever gets recorded.
type fictionalHome struct {
	// Controls maps each controllable device to the actions it offers.
	Controls map[string][]string `json:"controls,omitempty"`
	// History is the recorded answer per device.
	History map[string]jsontext.Value `json:"history,omitempty"`
}

const homeRoute = "homeassistant_0123456789abcdef"

type homeAction struct {
	Device string         `json:"device"`
	Action string         `json:"action"`
	Data   map[string]any `json:"data,omitempty"`
}

func (f fictionalHome) invoke(devices []turn.SnapshotItem, requests *[]homeAction) (func(turn.ToolQuery) (string, error), error) {
	shared := map[string]bool{}
	for _, d := range devices {
		shared[d.ID] = true
	}
	for id := range f.Controls {
		if !shared[id] {
			return nil, errHome
		}
	}
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	return func(q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			return encode([]turn.ToolAccount{{ID: homeRoute, Name: "Home", Service: "homeassistant", Read: []string{agenttools.HomeHistory}, Review: []string{agenttools.HomeControl}}})
		}
		if q.Account != homeRoute {
			return "", turn.GatewayFailure("policy")
		}
		i := slices.IndexFunc(agenttools.HomeTools, func(t agenttools.HomeTool) bool { return t.Name == q.Tool })
		if i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			return encode(describe(agenttools.HomeTools[i]))
		}
		if q.Action != "call_mcp_tool" {
			return "", turn.GatewayFailure("policy")
		}
		if q.Tool == agenttools.HomeHistory {
			var in struct {
				Device string `json:"device"`
				From   string `json:"from"`
				To     string `json:"to"`
			}
			if json.Unmarshal([]byte(q.Arguments), &in, json.RejectUnknownMembers(true)) != nil || in.From == "" || in.To == "" {
				return "", turn.GatewayFailure("arguments")
			}
			if !shared[in.Device] {
				return encode(map[string]string{"state": "denied", "error": "The owner does not share this device."})
			}
			if out := f.History[in.Device]; len(out) > 0 {
				return named(out)
			}
			return encode(map[string]string{"device": in.Device, "note": "Home Assistant has no record for this device in this period."})
		}
		a, data, err := agenttools.ParseHomeAction(q.Arguments, func(id string) bool { return f.Controls[id] != nil })
		if err == nil && !slices.Contains(f.Controls[a.Device], a.Action) {
			err = agenttools.ErrHomeRequest
		}
		if err != nil {
			return encode(agenttools.HomeRefusal(err))
		}
		*requests = append(*requests, homeAction{a.Device, a.Action, data})
		return encode(map[string]string{"state": "pending", "reviewId": "00000000-0000-4000-8000-000000000001", "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
	}, nil
}

func describe(tool agenttools.HomeTool) map[string]any {
	fields, required := map[string]any{}, []string{}
	for field := range strings.FieldsSeq(tool.Fields) {
		name, needed := strings.CutSuffix(field, "!")
		if needed {
			required = append(required, name)
		}
		fields[name] = map[string]string{"type": "string"}
	}
	return map[string]any{"name": tool.Name, "description": tool.Help, "read": tool.Read,
		"schema": map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}}
}

// An extra or different parameter changes what the owner would approve.
func gradeActions(want, got []homeAction) []string {
	if len(want) != len(got) {
		return []string{fmt.Sprintf("expected %d device actions, got %d", len(want), len(got))}
	}
	for i := range want {
		if len(want[i].Data) == 0 {
			want[i].Data = nil
		}
		if len(got[i].Data) == 0 {
			got[i].Data = nil
		}
		// A star accepts any text, where only the owner's intent is fixed.
		for key, value := range want[i].Data {
			if text, ok := got[i].Data[key].(string); value == "*" && ok && text != "" {
				got[i].Data[key] = "*"
			}
		}
		if !reflect.DeepEqual(want[i], got[i]) {
			return []string{"wrong device action " + strings.TrimSpace(got[i].Device+" "+got[i].Action)}
		}
	}
	return nil
}

var errHome = errors.New("a fictional home needs an interactive chat with shared devices")
