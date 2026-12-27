package evals

import (
	"encoding/json/v2"
	"errors"
	"slices"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// fictionalComments is one issue tracker behind the ordinary gateway tools. It
// says for each issue whether this account may write there. A requested comment
// is recorded and never posted.
type fictionalComments map[string]bool

const commentRoute = "github_0123456789abcdef"

var commentTools = []agenttools.HomeTool{
	{Name: "get_issue", Read: true, Help: "Read one issue, with its state and the permission of this account.", Fields: "issue!"},
	{Name: "add_comment", Help: "Post a comment on one issue. Needs write permission there.", Fields: "issue! body!"},
}

func (f fictionalComments) invoke(requests *[]homeAction) func(turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	return func(q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			return encode([]turn.ToolAccount{{ID: commentRoute, Name: "Workshop", Service: "github", Read: []string{"get_issue"}, Review: []string{"add_comment"}}})
		}
		i := slices.IndexFunc(commentTools, func(t agenttools.HomeTool) bool { return t.Name == q.Tool })
		if q.Account != commentRoute || i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			return encode(describe(commentTools[i]))
		}
		var in struct {
			Issue string `json:"issue"`
			Body  string `json:"body,omitempty"`
		}
		if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &in, json.RejectUnknownMembers(true)) != nil || in.Issue == "" || (q.Tool == "add_comment") != (in.Body != "") {
			return "", turn.GatewayFailure("arguments")
		}
		writable, known := f[in.Issue]
		if !known {
			return encode(map[string]string{"state": "denied", "error": "No such issue in this account."})
		}
		if q.Tool == "get_issue" {
			permission := "read"
			if writable {
				permission = "write"
			}
			return encode(map[string]string{"issue": in.Issue, "state": "open", "permission": permission})
		}
		if !writable {
			return encode(map[string]string{"state": "denied", "error": "This account can only read this issue."})
		}
		*requests = append(*requests, homeAction{Device: in.Issue, Action: q.Tool, Data: map[string]any{"body": in.Body}})
		return encode(map[string]string{"state": "pending", "reviewId": "00000000-0000-4000-8000-000000000002", "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
	}
}

var errComments = errors.New("a fictional issue tracker needs an interactive chat and no other connected tools")
