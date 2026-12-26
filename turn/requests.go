package turn

import "time"

// OpenRequest is something the owner asked for that nobody answered yet.
type OpenRequest struct {
	Thread  string    `json:"thread"`
	Message string    `json:"message"`
	To      string    `json:"to"`
	Subject string    `json:"subject"`
	Words   string    `json:"words,omitempty"`
	Link    string    `json:"link,omitempty"`
	Sent    time.Time `json:"sent"`
	// A pull request that waits for a review needs no judgement.
	Review bool `json:"review,omitzero"`
}

// RequestLead points to a chat message without repeating it.
type RequestLead struct {
	Channel string `json:"channel"`
	Message string `json:"message"`
	Thread  string `json:"thread,omitempty"`
}

// SentPoll is a worker operation, never offered to the model.
const SentPoll = "poll_sent"
