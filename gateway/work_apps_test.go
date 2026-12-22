package gateway

import (
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

func TestWorkAppDefaults(t *testing.T) {
	for _, v := range []struct{ service, tool, mode string }{
		{"github", "list_notifications", "allow"}, {"github", "pull_request_read", "allow"}, {"github", "get_file_contents", "ask"},
		{"github", "issue_write", "ask"}, {"github", "merge_pull_request", "blocked"}, {"github", "delete_file", "blocked"},
		{"linear", "ListIssues", "allow"}, {"linear", "RetrieveEntities", "allow"}, {"linear", "ListInboxNotifications", "ask"},
		{"linear", "PostComment", "ask"}, {"linear", "DeleteIssue", "blocked"}, {"linear", "BulkUpdateIssue", "blocked"}, {"linear", "list_issues", "blocked"},
		{"notion", "notion-search", "allow"}, {"notion", "notion-query-meeting-notes", "ask"}, {"notion", "notion-update-page", "ask"},
		{"notion", "notion-delete-pages", "blocked"}, {"notion", "notion-spawn-session", "blocked"},
		{"mcp", "notion-search", "blocked"},
	} {
		tool := mcpclient.Tool{Name: v.tool, Read: true}
		if got := (target{Service: v.service}).startingMode(tool, policy{}, policy{}); got != v.mode {
			t.Errorf("%s %s starts as %s, want %s", v.service, v.tool, got, v.mode)
		}
	}
	for service, app := range workApps {
		// A check that isn't allowed by default cannot be switched on in one step.
		if poll := turn.PollTool(service); poll != "" && !slices.Contains(strings.Fields(app.allow), poll) {
			t.Error("automatic check is not a default read", service, poll)
		}
		seen := map[string]bool{}
		for name := range strings.FieldsSeq(app.allow + " " + app.private + " " + app.change) {
			lower := strings.ToLower(name)
			if seen[name] || strings.Contains(lower, "delete") || strings.Contains(lower, "merge") || strings.Contains(lower, "bulk") {
				t.Error("repeated or destructive tool", service, name)
			}
			seen[name] = true
		}
	}
}

// Provider updates and new credentials may tighten a choice, never widen it.
func TestWorkAppRefresh(t *testing.T) {
	linear := target{Service: "linear"}
	issues := mcpclient.Tool{Name: "ListIssues", Fingerprint: "new", Read: true}
	was := func(rev, mode string, tool mcpclient.Tool) policy {
		tool.Fingerprint = "old"
		return policy{Rev: rev, Tools: []rule{{Tool: tool, Mode: mode}}}
	}
	unknown := mcpclient.Tool{Name: "ArchiveWorkspace", Fingerprint: "new"}
	unread := issues
	unread.Read = false
	for name, v := range map[string]struct {
		tool           mcpclient.Tool
		current, saved policy
		want           string
	}{
		"reworded read stays allowed":         {issues, was("r", "allow", issues), policy{}, "allow"},
		"blocked read stays blocked":          {issues, was("r", "blocked", issues), policy{}, "blocked"},
		"reworded unknown tool needs review":  {unknown, was("r", "ask", unknown), policy{}, "blocked"},
		"newly recognized read keeps asking":  {issues, was("r", "ask", unread), policy{}, "ask"},
		"tool added after setup stays off":    {issues, was("r", "allow", unknown), policy{}, "blocked"},
		"new credential keeps stricter rules": {issues, policy{}, was("r", "blocked", issues), "blocked"},
		"new credential cannot widen":         {mcpclient.Tool{Name: "CreateIssue"}, policy{}, was("r", "allow", mcpclient.Tool{Name: "CreateIssue"}), "ask"},
	} {
		if got := linear.startingMode(v.tool, v.current, v.saved); got != v.want {
			t.Errorf("%s: got %s, want %s", name, got, v.want)
		}
	}
}
