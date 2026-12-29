package turn

import (
	"context"
	"time"

	"waddleby.local/waddleby/widget"
)

// The worker chooses the scope. A model can supply only a lookup and arguments.
type ToolQuery struct {
	Action    string `json:"action"`
	Account   string `json:"account,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// Elsewhere means that the arguments repeat something identifying that was
	// read in another conversation. The agent process finds it, not the model.
	Elsewhere bool `json:"elsewhere,omitempty"`
	// Ahead runs a read beside the others of its step. The gateway refuses
	// anything else with OutOfTurn, so a change keeps its place.
	Ahead bool `json:"ahead,omitzero"`
}

// ReadsAhead is how many reads of one turn run at the same time, and
// ReadsPerAccount how many of them on one account.
const (
	ReadsAhead      = 4
	ReadsPerAccount = 3
)

// OutOfTurn says that nothing ran, because the call is no plain read.
const OutOfTurn GatewayFailure = "order"

type Scope struct {
	// ReadOnly offers only reads the owner always allows. It never creates a review.
	ReadOnly        bool              `json:"readOnly,omitempty"`
	WorkflowSources map[string]string `json:"workflowSources,omitempty"`
	StepRevision    string            `json:"stepRevision,omitempty"`
	Resume          string            `json:"resume,omitempty"`
	Depth           int               `json:"depth,omitempty"`
	Origin          string            `json:"origin,omitempty"`
	Routes          map[string]string `json:"routes,omitempty"`
	Calendar        string            `json:"calendar,omitempty"`
	PollRevision    string            `json:"pollRevision,omitempty"`
	Scheduled       bool              `json:"scheduled"`
	Topic           string            `json:"topic"`
}

// ToolResult keeps what the owner can see apart from what the model reads.
type ToolResult struct {
	Text  string `json:"text"`
	Views []View `json:"views,omitempty"`
}

// View is a widget the model can show by name. Ref is the ID in the text it
// belongs to, if the text has several.
type View struct {
	Ref    string         `json:"ref,omitempty"`
	Widget *widget.Widget `json:"widget"`
}

type Gateway func(context.Context, Scope, ToolQuery) (ToolResult, error)

type ToolAccount struct {
	Notes     string    `json:"notes,omitempty"`
	NotesRev  string    `json:"notesRev,omitempty"`
	Revision  string    `json:"revision,omitempty"`
	FastUntil time.Time `json:"fastUntil,omitzero"`
	Principal string    `json:"principal,omitempty"`
	Address   string    `json:"address,omitempty"`
	ID        string    `json:"account"`
	Service   string    `json:"service"`
	Name      string    `json:"name"`
	Area      string    `json:"area,omitempty"`
	Read      []string  `json:"read,omitempty"`
	Review    []string  `json:"review,omitempty"`
	Poll      bool      `json:"poll,omitzero"`
	// The owner wants to know when to leave for appointments.
	Departures bool `json:"departures,omitzero"`
}

// Withdraw takes back a request that still waits for the owner.
const Withdraw = "withdraw_mcp_request"

// CalendarPoll is a worker operation, never offered to the model.
const WelcomeInbox = "welcome_inbox"
const CalendarPoll = "poll_calendar"

// HomeShared follows an account ID when the owner only shared fewer devices.
const HomeShared = "shared"

func PollTool(service string) string {
	return map[string]string{"sbb": "check_journeys", "feeds": "list_articles", "weather": "get_forecast", "holidays": "list_holidays", "maps": "calculate_route", "tasks": "list_tasks", "drive": "list_recent_files", "gmail": "search_threads", "calendar": "list_events", "linear": "ListIssues", "github": "list_notifications"}[service]
}

// GatewayDelay carries only the provider's next permissible read time.
type GatewayDelay struct{ Until time.Time }

func (GatewayDelay) Error() string { return "MCP provider requested a delay" }

// GatewayFailure is the only failure detail exposed across the provider boundary.
// Keep the text independent of response bodies, addresses and credentials.
type GatewayFailure string

func (g GatewayFailure) Error() string {
	switch g {
	case "arguments":
		return "Check the tool schema and supply supported arguments."
	case OutOfTurn:
		return "Nothing was done, because the owner wrote something newer first."
	case "policy":
		return "The account, permission or tool revision changed."
	case "sign_in":
		return "The provider requires sign-in."
	case "denied":
		return "The provider denied this request."
	case "disabled":
		return "The provider service is disabled."
	case "rate":
		return "The provider requested a delay."
	case "large":
		return "The result exceeded the gateway size limit."
	case "timeout":
		return "The provider request timed out."
	default:
		return "The provider or tool was unavailable."
	}
}
