// Package integration defines the data shared by the API, gateway and worker.
// It has no storage, transport or provider dependencies.
package integration

import (
	"errors"
	"time"
)

// ErrConflict means the conditional update no longer matches the saved state.
var ErrConflict = errors.New("workspace changed")

// AppCatalog is the read-only paired-device projection. Credentials, discovery
// schemas, endpoints, approval contents and settings sessions are excluded.
// AppSetup carries display-only settings. It never exposes channel IDs,
// credentials, review arguments or links supplied by the connector.
type AppSetup struct {
	Authorization string       `json:"authorization"`
	Service       string       `json:"service"`
	Title         string       `json:"title"`
	Symbol        string       `json:"symbol"`
	Warning       string       `json:"warning"`
	Description   string       `json:"description"`
	Profiles      []AppProfile `json:"profiles"`
}
type AppProfile struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Summary   string `json:"summary"`
	Connected bool   `json:"connected"`
}
type AppCatalog struct {
	Setups   []AppSetup  `json:"setups,omitempty"`
	Settings bool        `json:"settings"`
	Items    []LinkedApp `json:"items"`
}
type LinkedApp struct {
	Writes   []string `json:"writes,omitempty"`
	Actions  []string `json:"actions,omitempty"`
	Revision string   `json:"revision,omitempty"`
	Title    string   `json:"title"`
	Symbol   string   `json:"symbol"`
	Warning  string   `json:"warning,omitempty"`
	Events   bool     `json:"events,omitzero"`
	ID       string   `json:"id"`
	Service  string   `json:"service"`
	Label    string   `json:"label"`
	Tools    int      `json:"tools"`
	Reads    int      `json:"reads"`
	Review   int      `json:"review"`
	Poll     bool     `json:"poll"`
	Issue    string   `json:"issue,omitempty"`
}

// Summary for authorized clients. Arguments are available only when the
// owner opens the full review. Neither model input nor push includes them.
type ToolApproval struct {
	ID      string    `json:"id"`
	Topic   string    `json:"topicId"`
	Origin  string    `json:"originId,omitempty"`
	Service string    `json:"service"`
	Label   string    `json:"label"`
	Title   string    `json:"title"`
	Detail  string    `json:"detail,omitempty"`
	State   string    `json:"state"`
	Expires time.Time `json:"expires"`
}

type ReviewRecord struct {
	ID, State  string
	Origin     string `db:"-"`
	Payload    []byte
	Expires    time.Time
	Incomplete bool `json:"incomplete,omitzero"`
}

// Suggest only owner signals bound to the currently linked principal. Never
// promote an address or repository just because it appeared in inbound text.
type AccountHints struct {
	ReadAt   *time.Time `json:"readAt,omitempty"`
	People   []string   `json:"people"`
	Projects []string   `json:"projects"`
}

type PersonAlias struct{ Connector, Principal, Reference, Person, Label, Organization, Guest string }

type PollStatus struct {
	Principal   string     `json:"-"`
	LastSuccess *time.Time `json:"lastSuccess,omitzero"`
	NextCheck   time.Time  `json:"nextCheck"`
	Reason      string     `json:"reason"`
	Failures    int        `json:"failures"`
}
