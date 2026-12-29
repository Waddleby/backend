package turn

// Role selects a model profile and instructions. It never grants a capability.
// The worker owns leases, validates results and installs each scoped callback.
type Role string

const (
	Pip   Role = "pip"
	Robin Role = "robin"
	Wren  Role = "wren"
	Kite  Role = "kite"
	Owl   Role = "owl"
	Lark  Role = "lark"
	// Jay operates the shared browser. It sees its task and the pages, nothing else.
	Jay Role = "jay"
)

// Work says in plain words what a role does. Pip is the only name the owner
// meets, so this is what they see. Logs, metrics, stored records and settings
// keep the identifier. The apps translate it too, for servers that still send it.
func (r Role) Work() string {
	switch r {
	case Pip:
		return "Main Chat"
	case Robin:
		return "Topics and follow-ups"
	case Wren:
		return "Sorting updates"
	case Kite:
		return "Research and checks"
	case Owl:
		return "Memory"
	case Lark:
		return "Briefs"
	case Jay:
		return "Browser"
	}
	return string(r)
}

// ValidEffort covers every level that a setting or an old record can name.
// The agent refuses at startup what a known model does not offer.
func ValidEffort(v string) bool {
	switch v {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent":
		return true
	}
	return false
}

// A private report is evidence, never owner authority. Even the parent
// may only request input or propose an external action for owner approval.
// Both ends check this list. A callback cannot create a delegation loop.
func AllowsCallbackTool(action, tool string) bool {
	switch action {
	case "ask_owner":
		return tool == "ask_feedback"
	case "propose_action":
		return tool == "ask_feedback"
	default:
		return false
	}
}

// MemoryScope describes which tools to expose. No facts go in the request.
// Refs are opaque immutable revisions. The server authorizes every lookup
// against the attempt and the current record, even for a supplied ref.
type MemoryScope struct {
	Books      []string `json:"books,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Refs       []string `json:"refs,omitempty"`
}

type MemoryQuery struct {
	Area     string `json:"area,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Query    string `json:"query,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Category string `json:"category,omitempty"`
	Offset   int    `json:"offset,omitzero"`
	// A note about to be saved. Only the server asks this.
	Compare string `json:"compare,omitempty"`
}

type MemoryItem struct {
	Ref      string `json:"ref"`
	Scope    string `json:"scope"`
	Category string `json:"category"`
	Origin   string `json:"origin"`
	Revision int64  `json:"revision"`
	Observed string `json:"observed"`
	Expires  string `json:"expires,omitempty"`
	// When the owner last reworded the note.
	Corrected string `json:"corrected,omitempty"`
	Evidence  int    `json:"evidence,omitzero"`
	Body      string `json:"body,omitempty"`
}

type MemoryPage struct {
	Status string       `json:"status"`
	Items  []MemoryItem `json:"items,omitempty"`
	Next   int          `json:"next,omitzero"`
	// Where notes exist when no word matched.
	Sections map[string]int `json:"sections,omitempty"`
}
type Recall func(MemoryQuery) (MemoryPage, error)
