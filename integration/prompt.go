package integration

import (
	"errors"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/widget"
)

const (
	PromptQuestion  = "question"
	PromptApproval  = "approval"
	PromptElsewhere = "elsewhere"
)

// PromptKinds are the kinds a client can meet, each with its version.
func PromptKinds() map[string]int {
	return map[string]int{PromptQuestion: 1, PromptApproval: 1, PromptElsewhere: 1}
}

// Prompt is anything that waits for the owner, or what became of it. It is
// derived on each read. The engine behind it keeps its own rules and storage.
type Prompt struct {
	ID      string    `json:"id"`
	Version int       `json:"version"`
	Kind    string    `json:"kind"`
	State   string    `json:"state"`
	Topic   string    `json:"topicId"`
	Message string    `json:"messageId,omitempty"`
	Group   string    `json:"groupId,omitempty"`
	Task    string    `json:"taskId,omitempty"`
	Expires time.Time `json:"expiresAt,omitzero"`
	// Remind is when the server reminds a device once, if nobody decided.
	Remind       time.Time     `json:"remindAt,omitzero"`
	Symbol       string        `json:"symbol,omitempty"`
	Title        string        `json:"title"`
	Line         string        `json:"line,omitempty"`
	Account      string        `json:"account,omitempty"`
	Result       string        `json:"result,omitempty"`
	Links        []widget.Link `json:"links,omitempty"`
	Continuation string        `json:"continuation,omitempty"`
	Workflow     bool          `json:"workflow,omitzero"`
	// Again means that the owner can ask for the same once more.
	Again     bool                        `json:"again,omitzero"`
	Question  *Question                   `json:"question,omitempty"`
	Thread    *agenttools.CodingThread    `json:"thread,omitempty"`
	Questions []agenttools.CodingQuestion `json:"questions,omitzero"`
	// Warnings are only on an open approval. The first field repeats them for a
	// client that does not know them.
	Warnings []PromptWarning `json:"warnings,omitempty"`
	Details  *PromptDetails  `json:"details,omitempty"`
}

// PromptWarning is something unusual about an approval, found by a fixed rule.
type PromptWarning struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// WarningField is the label of the field that repeats the warnings.
const WarningField = "Check first"

type Question struct {
	Mode     string           `json:"mode"`
	Input    string           `json:"input,omitempty"`
	Options  []QuestionOption `json:"options,omitempty"`
	Selected []string         `json:"selected,omitempty"`
	Note     string           `json:"note,omitempty"`
}

type QuestionOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// PromptDetails is everything the owner approves. It leaves the gateway only
// while the approval is pending and is never kept outside it.
type PromptDetails struct {
	Fields  []PromptField `json:"fields"`
	Effect  string        `json:"effect"`
	Edit    *PromptField  `json:"edit,omitempty"`
	Exact   ExactCall     `json:"exact"`
	Approve PromptButton  `json:"approve"`
	Decline PromptButton  `json:"decline"`
}

type PromptField struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type ExactCall struct {
	Account   string `json:"account"`
	Tool      string `json:"tool"`
	Arguments string `json:"arguments"`
}

type PromptButton struct {
	Label       string `json:"label"`
	Destructive bool   `json:"destructive,omitzero"`
}

type PromptDecision struct {
	ID         string   `json:"id"`
	Action     string   `json:"action"`
	Selections []string `json:"selections,omitempty"`
	Text       *string  `json:"text,omitempty"`
}

type PromptOutcome struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Result string `json:"result,omitempty"`
	// Next is the new request after asking again.
	Next string `json:"next,omitempty"`
}

// The gateway refuses with one of these before anything runs. Any other error
// leaves open whether something ran.
var (
	ErrPromptInvalid = errors.New("invalid decision")
	ErrPromptChanged = errors.New("no longer pending")
	ErrPromptGone    = errors.New("prompt is gone")
)

// Visible writes out every character that can change how text reads without
// being seen. An owner approves what is on the screen, so nothing may hide.
func Visible(s string) string {
	if !strings.ContainsFunc(s, invisible) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if invisible(r) {
			const hex = "0123456789abcdef"
			b.WriteString(`\u`)
			for shift := 12; shift >= 0; shift -= 4 {
				b.WriteByte(hex[r>>shift&15])
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func invisible(r rune) bool {
	switch r {
	case '\n', '\r', '\t':
		return false
	case 0x7f, 0x061c, 0x200b, 0x200e, 0x200f, 0x2028, 0x2029, 0x2060, 0xfeff:
		return true
	}
	return r < ' ' || r >= 0x80 && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}
