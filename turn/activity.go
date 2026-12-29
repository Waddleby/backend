package turn

import (
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
)

// Activity says what a running turn looks at, as a fixed word for each kind of
// source. It never holds a query, a name, an account or any other content.
type Activity string

const (
	ReadsMail     Activity = "mail"
	ReadsCalendar Activity = "calendar"
	ReadsContacts Activity = "contacts"
	ReadsFiles    Activity = "files"
	ReadsHome     Activity = "home"
	ReadsWeather  Activity = "weather"
	ReadsRoutes   Activity = "routes"
	ReadsTasks    Activity = "tasks"
	ReadsMessages Activity = "messages"
	ReadsWork     Activity = "work"
	ReadsNews     Activity = "news"
	ReadsNotes    Activity = "notes"
	ReadsHistory  Activity = "history"
	ReadsWeb      Activity = "web"
	ReadsApp      Activity = "app"
)

func (a Activity) Valid() bool {
	switch a {
	case ReadsMail, ReadsCalendar, ReadsContacts, ReadsFiles, ReadsHome, ReadsWeather, ReadsRoutes, ReadsTasks, ReadsMessages, ReadsWork, ReadsNews, ReadsNotes, ReadsHistory, ReadsWeb, ReadsApp:
		return true
	}
	return false
}

// changes recognizes the connected tools that prepare a change by their names.
func changes(action string) bool {
	name := strings.ToLower(action)
	for _, prefix := range []string{"slack_", "notion-"} {
		name = strings.TrimPrefix(name, prefix)
	}
	return strings.Contains(name, "_write") || slices.ContainsFunc([]string{"add", "append", "assign", "complete", "control", "copy", "create", "delete", "ignore", "install", "label", "post", "propose", "rename", "reopen", "replace", "reply", "respond", "send", "trash", "unlabel", "update", "upload"},
		func(verb string) bool { return strings.HasPrefix(name, verb) }) || name == "resolve_comment_thread"
}

// ActivityOf is empty for a tool that reads nothing the owner would recognize.
// Action is the tool of a connected account.
func ActivityOf(tool, account, action string) Activity {
	switch tool {
	case "memory_search", "memory_read":
		return ReadsNotes
	case "search_context", "read_context", "consult_topic", "inspect_records", "read_worker", "read_browser":
		return ReadsHistory
	case "read_today":
		return ReadsCalendar
	case "look_up":
		return ReadsWeb
	case "search_home":
		return ReadsHome
	case "search_workspace":
		return ReadsApp
	case "call_mcp_tool":
	default:
		return ""
	}
	if changes(action) {
		return ""
	}
	switch agenttools.Service(account) {
	case "gmail":
		return ReadsMail
	case "calendar", "holidays", "meet":
		return ReadsCalendar
	case "contacts":
		return ReadsContacts
	case "drive", "docs", "sheets", "slides":
		return ReadsFiles
	case "homeassistant":
		return ReadsHome
	case "weather":
		return ReadsWeather
	case "maps", "sbb":
		return ReadsRoutes
	case "tasks":
		return ReadsTasks
	case "slack", "discord":
		return ReadsMessages
	case "github", "linear", "notion", "t3code":
		return ReadsWork
	case "feeds":
		return ReadsNews
	}
	return ReadsApp
}

// Progress is all that leaves a running turn before its answer is saved.
type Progress struct {
	Phase    Phase
	Activity Activity
}

func (p Progress) Valid() bool { return p.Phase.Valid() && (p.Activity == "" || p.Activity.Valid()) }
