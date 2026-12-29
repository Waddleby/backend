package agenttools

import (
	"net/url"
	"time"
)

// BrowserWork is the card of one job in the shared browser. The server fills it
// from what happened. A model never does.
type BrowserWork struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	// For is empty for the owner's own job. Otherwise research, a worker or a task asked.
	For     string    `json:"for,omitempty"`
	State   string    `json:"state"`
	Step    string    `json:"step"`
	Link    string    `json:"link,omitempty"`
	Updated time.Time `json:"updated"`
	// Doing is what Pip says the step is for. It is a description by the model.
	Doing string `json:"doing,omitempty"`
	// Tint is the main color of the page, dark enough for white words.
	Tint string `json:"tint,omitempty"`
	// Private is set while the page can show details of the owner. Hide its picture.
	Private bool `json:"private,omitzero"`
	// Decided is what the owner decided last, in one line.
	Decided string `json:"decided,omitempty"`
	// Expired is set once nobody answered in time. The page is closed and nothing was sent.
	Expired *time.Time `json:"expired,omitempty"`
	// Shot is the latest step with a picture.
	Shot int `json:"shot,omitzero"`
	// Form waits for the owner. It has labels and never a value they enter.
	Form *BrowserForm `json:"form,omitempty"`
	// Question waits for the owner's words.
	Question *BrowserQuestion `json:"question,omitempty"`
	// Said is what the job told the owner last, while it waits for them.
	Said string `json:"said,omitempty"`
	// Yours is set while the owner uses the page and the job waits until they hand it back.
	Yours bool `json:"yours,omitzero"`
	// Seconds is how long a finished session took. Only its result has it.
	Seconds int `json:"seconds,omitzero"`
	// Sites are the websites that a finished session read. Only its result has them.
	Sites []string `json:"sites,omitempty"`
}
type BrowserQuestion struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Choices []string `json:"choices,omitempty"`
}

// BrowserForm is what the browser service read from the page.
type BrowserForm struct {
	ID      string             `json:"id"`
	Site    string             `json:"site"`
	Secure  bool               `json:"secure"`
	Button  string             `json:"button"`
	SignIn  bool               `json:"signIn"`
	Fields  []BrowserField     `json:"fields"`
	Details []BrowserFormEntry `json:"details"`
	Summary []string           `json:"summary,omitempty"`
	// Opens asks for an address of another site instead of a button on the page.
	Opens bool `json:"opens,omitzero"`
}
type BrowserField struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Kind         string   `json:"kind"`
	Required     bool     `json:"required"`
	Autocomplete string   `json:"autocomplete,omitempty"`
	Options      []string `json:"options,omitempty"`
}
type BrowserFormEntry struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// BrowserLink keeps an address that a card may show. A long or insecure one is left out.
func BrowserLink(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(link) > 2048 {
		return ""
	}
	return link
}

// BrowserStep says what the browser recorded, in the words of the clients.
func BrowserStep(kind, label string) string {
	verb := map[string]string{"open": "Opened", "read": "Read", "look": "Looked at", "click": "Clicked", "type": "Filled in", "choose": "Chose", "scroll": "Scrolled down", "back": "Went back", "share": "Shared", "form": "Prepared", "send": "Sent with", "switch": "Switched to", "close": "Closed"}[kind]
	if kind == "scroll" || kind == "back" {
		return verb
	}
	if verb == "" {
		return label
	}
	return verb + " " + label
}
