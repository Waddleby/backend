package turn

import "time"

// GmailPoll is private to the worker and the credential-holding gateway.
// It isn't a model tool. A page token belongs to one grant and one scan.
const GmailPoll = "poll_gmail"

type GmailCursor struct {
	HistoryID string `json:"historyId,omitempty"`
	PageToken string `json:"pageToken,omitempty"`
	Offset    int    `json:"offset,omitzero"`
	Recovery  bool   `json:"recovery,omitzero"`
}

func (c GmailCursor) More() bool { return c.PageToken != "" || c.Offset > 0 }

type GmailRequest struct {
	Cursor GmailCursor `json:"cursor"`
	Since  time.Time   `json:"since,omitzero"`
}
type GmailItem struct {
	ID      string `json:"id"`
	Thread  string `json:"thread"`
	From    string `json:"from"`
	Subject string `json:"subject"`
}
type GmailPage struct {
	Cursor   GmailCursor `json:"cursor"`
	Messages []GmailItem `json:"messages"`
}

// SentMail is one request the owner sent that nobody answered yet.
type SentMail struct {
	Thread  string    `json:"thread"`
	Message string    `json:"message"`
	To      string    `json:"to"`
	Subject string    `json:"subject"`
	Words   string    `json:"words"`
	Link    string    `json:"link,omitempty"`
	Sent    time.Time `json:"sent"`
}

// SentPoll is a worker operation, never offered to the model.
const SentPoll = "poll_sent"
