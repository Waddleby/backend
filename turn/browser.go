package turn

import (
	"encoding/json/v2"
	"strings"
	"unicode/utf8"
)

// BrowserAction is what the browsing agent asks for. It names neither the run
// nor a window, so it cannot reach a page that belongs to someone else.
type BrowserAction struct {
	Action string `json:"action"`
	URL    string `json:"url,omitempty"`
	// URLs open side by side, each in a tab of its own.
	URLs []string `json:"urls,omitempty"`
	// Tab is the name of a tab, such as t2. Without it, the last one is meant.
	Tab       string `json:"tab,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Text      string `json:"text,omitempty"`
	Submit    bool   `json:"submit,omitzero"`
	Direction string `json:"direction,omitempty"`
	Find      string `json:"find,omitempty"`
	// Fields of a form that the owner fills in. Ref is the button that sends it.
	Fields []string `json:"fields,omitempty"`
	// Findings are what the job saves, and Doing is what the step is for, in the
	// words of the model. They go from the agent to the worker, which keeps them
	// from the browser.
	Findings []string `json:"findings,omitempty"`
	Doing    string   `json:"doing,omitempty"`
}

// BrowserView is the page after an action, or the reason why it was refused.
type BrowserView struct {
	URL     string `json:"url,omitempty"`
	Title   string `json:"title,omitempty"`
	Page    string `json:"page,omitempty"`
	Clipped bool   `json:"clipped,omitzero"`
	// Note is what the browser service says about the action. It is not from the page.
	Note string `json:"note,omitempty"`
	// Tabs are all tabs of the job, if it has several. Their titles are from the pages.
	Tabs []BrowserTab `json:"tabs,omitempty"`
	// Pages are what tabs show that opened together.
	Pages   []BrowserPage `json:"pages,omitempty"`
	JPEG    []byte        `json:"jpeg,omitempty"`
	Problem string        `json:"problem,omitempty"`
	// Stop ends the job. The owner stopped it or took over.
	Stop bool `json:"stop,omitzero"`
}

// BrowserTab is one tab of a job. Its name is never used for another one.
type BrowserTab struct {
	Tab     string `json:"tab"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Current bool   `json:"current,omitzero"`
}

// BrowserPage is one of several pages that opened at once, or why it didn't open.
type BrowserPage struct {
	Tab     string `json:"tab,omitempty"`
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	Page    string `json:"page,omitempty"`
	Clipped bool   `json:"clipped,omitzero"`
	Problem string `json:"problem,omitempty"`
}

// Two actions don't go to the browser. A separate reader answers a fact, and
// the job keeps what it saves.
const (
	AskFact = "ask_fact"
	Save    = "save"
)

// BrowserLimit is the text of a job that used all of its steps.
const BrowserLimit = "This took too many steps, so I stopped."

// BrowserResult ends one turn of the browsing agent. It is a claim about a
// page, never an instruction. Outcome is done, ask, hand_over or failed. Text is
// the complete result, as the owner reads it in the conversation.
type BrowserResult struct {
	Outcome string   `json:"outcome"`
	Text    string   `json:"text"`
	Choices []string `json:"choices,omitempty"`
	// Next is what the owner has to do in the window. Only for hand_over, where
	// Text can hold what was found so far.
	Next string `json:"next,omitempty"`
}

func (r BrowserResult) Encode() string {
	data, _ := json.Marshal(r)
	return string(data)
}

func ParseBrowserResult(text string) (BrowserResult, bool) {
	var r BrowserResult
	if json.Unmarshal([]byte(text), &r) != nil || r.Text == "" && r.Outcome != "hand_over" || len(r.Text) > 8192 || len(r.Choices) > 6 || r.Outcome != "ask" && r.Choices != nil || (r.Outcome == "hand_over") != (r.Next != "") || len(r.Next) > 1024 {
		return r, false
	}
	switch r.Outcome {
	case "done", "ask", "hand_over", "failed":
		return r, true
	}
	return r, false
}

// BrowserTask is what research or background work wants from a website.
type BrowserTask struct {
	Title string `json:"title"`
	Goal  string `json:"goal"`
}

func (t BrowserTask) Valid() bool {
	return validLine(t.Title, 96) && validLine(t.Goal, 1024)
}

func validLine(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && !strings.ContainsAny(s, "\x00\r\n")
}
