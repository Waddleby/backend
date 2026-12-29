package chat

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"unicode/utf8"

	"waddleby.local/waddleby/agenttools"
)

func (j *Job) meeting() bool { return j.file != nil && j.file.Meeting }

type recapPoint struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

type meetingRecap struct {
	Promises    []promise    `json:"promises,omitempty"`
	Summary     string       `json:"summary"`
	Decisions   []recapPoint `json:"decisions"`
	Commitments []int        `json:"commitments"`
	Questions   []recapPoint `json:"questions"`
	Draft       string       `json:"draft"`
}

// The model selects commitments. The host copies the original words, track
// label and time, rather than asking the model to reproduce them. Source
// references are checked against this exact upload, including during recovery.
func (j *Job) recap(raw string) (string, agenttools.Proposal, error) {
	var r meetingRecap
	var none agenttools.Proposal
	if len(j.proposals) != 0 || len(j.accepted) != 0 || json.Unmarshal([]byte(raw), &r, json.RejectUnknownMembers(true)) != nil {
		return "", none, ErrWorkInvalid
	}
	// One line each, so model text cannot imitate the headings and the quoted
	// commitments below.
	r.Summary = agenttools.OneLine(r.Summary)
	if !agenttools.Text(r.Summary, 600) || r.Decisions == nil || r.Commitments == nil || r.Questions == nil ||
		len(r.Decisions) > 12 || len(r.Commitments) > 16 || len(r.Questions) > 12 {
		return "", none, ErrWorkInvalid
	}
	lines := j.file.MeetingLines()
	var b strings.Builder
	b.WriteString("## Summary\n" + r.Summary)
	points := func(heading string, items []recapPoint) bool {
		if len(items) == 0 {
			return true
		}
		b.WriteString("\n\n## " + heading)
		for _, v := range items {
			v.Text = agenttools.OneLine(v.Text)
			if v.Line < 1 || v.Line > len(lines) || !agenttools.Text(v.Text, 320) {
				return false
			}
			fmt.Fprintf(&b, "\n- %s · L%d", v.Text, v.Line)
		}
		return true
	}
	if !points("Decisions", r.Decisions) {
		return "", none, ErrWorkInvalid
	}
	if len(r.Commitments) > 0 {
		b.WriteString("\n\n## Commitments to review")
		seen := map[int]bool{}
		for _, i := range r.Commitments {
			if i < 1 || i > len(lines) || seen[i] {
				return "", none, ErrWorkInvalid
			}
			seen[i] = true
			fmt.Fprintf(&b, "\n- L%d · %s", i, strings.ReplaceAll(lines[i-1], "\t", " "))
		}
	}
	j.meetingWork = groundedPromises(r.Promises, j.lease, func(p promise) bool {
		for _, i := range r.Commitments {
			line := lines[i-1]
			label, text, ok := strings.Cut(line, " · ")
			if !ok || !agenttools.Quotes(text, p.Quote) {
				continue
			}
			_, speaker, ok := strings.Cut(label, "] ")
			if !ok || speaker == "" || speaker == "Meeting" || strings.HasSuffix(speaker, "?") {
				continue
			}
			if (p.Who == "owner") == (speaker == "Microphone") {
				return true
			}
		}
		return false
	})
	if !points("Open questions", r.Questions) {
		return "", none, ErrWorkInvalid
	}
	if draft := agenttools.Paragraphs(r.Draft); len(draft) > 3000 || draft != "" && !agenttools.Lines(draft, 3000) {
		j.lost = append(j.lost, "draft")
	} else if draft != "" {
		b.WriteString("\n\n## Follow-up draft · Unsent\n\n" + draft)
	}
	title := strings.TrimSpace(j.owner)
	if utf8.RuneCountInString(title) > 96 {
		title = string([]rune(title)[:95]) + "…"
	}
	p := agenttools.Proposal{Tool: "save_document", Title: title, Detail: b.String()}
	if !p.Valid() {
		return "", none, ErrWorkInvalid
	}
	return r.Summary, p, nil
}
