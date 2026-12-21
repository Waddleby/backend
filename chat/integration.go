package chat

import "waddleby.local/waddleby/integration"

// Keep the existing client projections and store API on the shared wire types.
type (
	AppSetup     = integration.AppSetup
	AppProfile   = integration.AppProfile
	AppCatalog   = integration.AppCatalog
	LinkedApp    = integration.LinkedApp
	ToolApproval = integration.ToolApproval
	ReviewRecord = integration.ReviewRecord
	AccountHints = integration.AccountHints
	PersonAlias  = integration.PersonAlias
	PollStatus   = integration.PollStatus
)

func newID() string          { return integration.NewID() }
func NewApprovalID() string  { return newID() }
func ValidID(id string) bool { return integration.ValidID(id) }
