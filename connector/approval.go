package connector

// ApprovalCard is display-only. Trusted adapters supply plain text, never
// markup, executable content, arbitrary links or a replacement tool call.
// Clients must retain access to the exact arguments and use the review ID
// alone when deciding. Unknown card versions fall back to raw arguments.
type ApprovalCard struct {
	Version     int             `json:"version"`
	Kind        string          `json:"kind"`
	Title       string          `json:"title"`
	Confirm     string          `json:"confirm"`
	Reject      string          `json:"reject"`
	Effect      string          `json:"effect"`
	Destructive bool            `json:"destructive,omitempty"`
	Fields      []ApprovalField `json:"fields"`
}

type ApprovalField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

func (c *ApprovalCard) Add(label, value string) {
	if value != "" {
		c.Fields = append(c.Fields, ApprovalField{label, value})
	}
}

// PresentApproval is implemented only by local adapters. The values are a
// display copy, so taking a field never changes the request sent on approval.
type PresentApproval func(tool string, read bool, card *ApprovalCard, values ApprovalFields)
type ApprovalFields map[string]string

func (f ApprovalFields) Take(key string) string {
	value := f[key]
	delete(f, key)
	return value
}
func (f ApprovalFields) Show(card *ApprovalCard, label, key string) {
	card.Add(label, f.Take(key))
}
