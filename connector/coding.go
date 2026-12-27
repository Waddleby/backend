package connector

import (
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// CodingReport is everything one linked T3 Code server shows of the shared
// projects right now. A complete report makes repeated, late and lost events
// harmless: whatever is not open in it is no longer open.
type CodingReport struct {
	Account Account `json:"account"`
	// Shared names the projects. Threads of any other are forgotten.
	Shared  []string                  `json:"shared,omitempty"`
	Threads []agenttools.CodingThread `json:"threads,omitempty"`
	Open    []CodingInput             `json:"open,omitempty"`
	// Closed says how an input ended, by its ID, if T3 Code told us.
	Closed map[string]string `json:"closed,omitempty"`
	// Ended holds runs that finished since the last accepted report.
	Ended []Observation `json:"ended,omitempty"`
	// Unreachable means nothing above was read. What is open stays open.
	Unreachable bool `json:"unreachable,omitzero"`
	// Expires is when the sign-in ends. T3 Code does not renew it. SignedOut
	// means it ended already.
	Expires   time.Time `json:"expires,omitzero"`
	SignedOut bool      `json:"signedOut,omitzero"`
}

// CodingInput is one thing an agent waits for. An approval has no questions,
// because T3 Code does not tell other apps what it is about.
type CodingInput struct {
	ID        string                      `json:"id"`
	Thread    string                      `json:"thread"`
	Questions []agenttools.CodingQuestion `json:"questions,omitempty"`
}

const (
	CodingThreadLimit = 60
	CodingInputLimit  = 20
)

func (r CodingReport) Valid() bool {
	a := r.Account
	if !a.Valid() || !agenttools.CodingAccount(a.ID) || !strings.HasPrefix(a.User, "t3code:") || len(a.Operations)+len(a.Resources) > 0 ||
		len(r.Threads) > CodingThreadLimit || len(r.Open) > CodingInputLimit || len(r.Closed) > 200 || len(r.Ended) > BatchLimit {
		return false
	}
	if (r.Unreachable || r.SignedOut) && len(r.Threads)+len(r.Open)+len(r.Closed)+len(r.Ended) > 0 {
		return false
	}
	if len(r.Shared) > 200 {
		return false
	}
	threads := make(map[string]bool, len(r.Threads))
	for _, t := range r.Threads {
		if !t.Valid() || t.Account != a.ID || "t3code:"+t.Environment != a.User || threads[t.ID] {
			return false
		}
		threads[t.ID] = true
	}
	open := make(map[string]bool, len(r.Open))
	for _, in := range r.Open {
		if !threads[in.Thread] || !label(in.ID) || open[in.ID] || len(in.Questions) > 8 {
			return false
		}
		open[in.ID] = true
		for _, q := range in.Questions {
			if !q.Valid() {
				return false
			}
		}
	}
	for id, outcome := range r.Closed {
		if !label(id) || outcome != "resolved" && outcome != "expired" && outcome != "cancelled" {
			return false
		}
	}
	return len(r.Ended) == 0 || Event{ID: "ended", Text: "ended", Items: r.Ended}.Valid()
}
