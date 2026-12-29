package turn

import (
	"encoding/json/jsontext"

	"waddleby.local/waddleby/agenttools"
)

// OfferTools is a worker operation, never offered to the model.
const OfferTools = "offer_mcp_tools"

// OfferQuery asks for the tools that a turn will probably need, by ToolKey and
// in this order. Used names those of earlier turns of the conversation.
type OfferQuery struct {
	Likely []string `json:"likely"`
	Used   []string `json:"used,omitempty"`
}

// Offers holds the tools of connected accounts that a turn will probably need,
// with everything a call takes. All others are found by listing them.
type Offers struct {
	// Core stays the same between turns, so the provider can reuse the prompt.
	Core []Offer `json:"core,omitempty"`
	// Recent was used in this conversation before.
	Recent []Offer `json:"recent,omitempty"`
	// Services names every connected service.
	Services []string `json:"services,omitempty"`
}

// Offer is one tool on the accounts that share its definition and permission.
type Offer struct {
	Tool     string         `json:"tool"`
	Accounts []OfferAccount `json:"accounts"`
	Asks     bool           `json:"needsApproval,omitzero"` // Each call waits for the owner.
	About    string         `json:"about"`
	// Shortened means that inspecting the tool shows more.
	Shortened bool           `json:"shortened,omitzero"`
	Arguments jsontext.Value `json:"arguments"`
}

type OfferAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Area string `json:"area,omitempty"`
	// Only the worker sees it, to find the area.
	Principal string `json:"principal,omitempty"`
}

// ToolKey names a tool the same way for every account of a service, such as
// gmail.search_threads. Each custom server is a service of its own.
func ToolKey(account, tool string) string {
	service := agenttools.Service(account)
	if service == "mcp" {
		service = account
	}
	return service + "." + tool
}

func (o Offer) Key() string { return ToolKey(o.Accounts[0].ID, o.Tool) }
