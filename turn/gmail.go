package turn

import "time"

// GmailPoll is private to the worker and the credential-holding gateway.
// It isn't a model tool. A page token belongs to one grant and one scan.
const GmailPoll = "poll_gmail"

// GmailSenderCheck asks whether the owner knows the sender of one message. Only
// the worker uses it, for a mail that would otherwise ring at night.
const GmailSenderCheck = "check_gmail_sender"

// GmailSender is the whole answer. It names nobody.
type GmailSender struct {
	Known bool `json:"known"`
}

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
	// Automated mail was sent by a program or to a list.
	Automated bool `json:"automated,omitempty"`
	// Code is for the owner alone. It never reaches a model or an event.
	Code string `json:"code,omitempty"`
}
type GmailPage struct {
	Cursor   GmailCursor `json:"cursor"`
	Messages []GmailItem `json:"messages"`
}
