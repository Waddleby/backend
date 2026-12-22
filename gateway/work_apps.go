package gateway

import (
	"slices"
	"strings"

	"waddleby.local/waddleby/mcpclient"
)

// Official work apps publish dozens of tools and rename them between
// releases. Recognize exact names and suggest a starting permission for each.
// Anything else, including every deletion, merge and bulk change, starts
// blocked and can only be set to ask.
type workApp struct {
	allow   string // Reads of ordinary work items.
	private string // Reads that can expose source code, transcripts, people or other apps.
	change  string // Everyday changes. Each call needs its own approval.
}

var workApps = map[string]workApp{
	"github": {
		allow: `get_me list_notifications get_notification_details issue_read list_issues search_issues list_issue_types get_label
 pull_request_read list_pull_requests search_pull_requests search_repositories list_commits get_commit list_branches
 list_tags get_tag list_releases get_latest_release get_release_by_tag`,
		private: "get_file_contents get_file_blame search_code list_repository_collaborators get_teams get_team_members search_users",
		change:  "add_issue_comment issue_write add_reply_to_pull_request_comment create_pull_request update_pull_request pull_request_review_write",
	},
	"linear": {
		allow: `GetCurrentUser SearchEntities RetrieveEntities DescribeEntityTypes ListIssues ListProjects ListProjectUpdates
 ListInitiatives ListInitiativeUpdates ListDocuments ListCycles ListTeams ListTeamMembers ListUsers ListIssueLabels
 ListProjectLabels ListReleases QueryIssueActivity QueryProjectActivity SearchDocumentation ReadSkillGuide`,
		private: "ListInboxNotifications ListCustomers ListCustomerRequests ListPullRequests GetPullRequestDiff GetPullRequestFile",
		change:  "CreateIssue UpdateIssue PostComment",
	},
	"notion": {
		allow: `notion-search notion-fetch notion-list-pages notion-list-page-backlinks notion-query-data-sources
 notion-get-comments notion-get-users notion-get-teams notion-get-self notion-get-tool-access notion-get-async-task`,
		private: "notion-connector-search notion-query-meeting-notes notion-get-file-content notion-view-version notion-get-version-changes",
		change:  "notion-create-pages notion-update-page notion-create-comment",
	},
}

func (a workApp) reads(name string) bool {
	return slices.Contains(strings.Fields(a.allow), name) || slices.Contains(strings.Fields(a.private), name)
}

func (a workApp) knows(name string) bool {
	return a.reads(name) || slices.Contains(strings.Fields(a.change), name)
}

func (t target) recommended(tool mcpclient.Tool) string {
	app := workApps[t.Service]
	switch {
	case slices.Contains(strings.Fields(app.allow), tool.Name) && t.read(tool):
		return "allow"
	case app.knows(tool.Name):
		return "ask"
	}
	return "blocked"
}

// Decide the permission of a freshly discovered tool. saved can belong to a
// replaced credential. It may only make the starting permission stricter.
func (t target) startingMode(tool mcpclient.Tool, current, saved policy) string {
	named := func(r rule) bool { return r.Name == tool.Name }
	if i := slices.IndexFunc(current.Tools, named); i >= 0 {
		old := current.Tools[i]
		// Providers often reword a tool. Keep the owner's choice for names this
		// server recognizes. A changed unknown tool needs a new decision.
		known := workApps[t.Service].knows(tool.Name)
		if old.Read == tool.Read && (known || old.Fingerprint == tool.Fingerprint) || known && old.Mode == "ask" {
			return old.Mode
		}
		return "blocked"
	}
	if current.Rev != "" {
		return "blocked"
	}
	mode := t.recommended(tool)
	strict := []string{"blocked", "ask", "allow"}
	if i := slices.IndexFunc(saved.Tools, named); i >= 0 && slices.Index(strict, saved.Tools[i].Mode) < slices.Index(strict, mode) {
		return saved.Tools[i].Mode
	}
	return mode
}
