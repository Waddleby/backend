package inference

import (
	"encoding/json/v2"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// reviewNotes asks about new notes before they are saved, once per wording
// and about everything at the same time. A note that refers to a moment may be
// a passing remark. A saved note on the same subject may already say it or be
// out of date. Both are questions, so an unchanged note then goes through.
func (s *session) reviewNotes(notes ...agenttools.Proposal) string {
	if s.reviewedAll || s.scope.Current != "Main Chat" || s.scope.Purpose == "profile_setup" {
		return ""
	}
	type known struct {
		Ref     string `json:"ref"`
		Section string `json:"section"`
		Until   string `json:"until,omitempty"`
		Note    string `json:"note"`
	}
	var similar []known
	var passing []string
	for _, p := range notes {
		if p.Tool != "save_memory" || p.Detail == "" || s.notesReviewed[p.Detail] {
			continue
		}
		if s.notesReviewed == nil {
			s.notesReviewed = map[string]bool{}
		}
		s.notesReviewed[p.Detail] = true
		if p.At == "" && agenttools.Momentary(p.Detail) {
			passing = append(passing, p.Detail)
		}
		if p.Target != "" || s.recall == nil || s.memory == nil || !slices.Contains(s.memory.Books, "global") {
			continue
		}
		// Saving must also work while the notebook cannot be searched.
		page, err := s.recall(turn.MemoryQuery{Scope: "global", Area: p.Area, Category: p.Section, Compare: p.Detail})
		if err != nil {
			continue
		}
		s.metrics.MemorySearches++
		for _, item := range page.Items {
			if item.Body == "" || s.openedHere[item.Ref] || slices.ContainsFunc(similar, func(k known) bool { return k.Ref == item.Ref }) {
				continue
			}
			similar = append(similar, known{item.Ref, item.Category, item.Expires, item.Body})
		}
	}
	var ask []string
	if len(passing) > 0 {
		data, _ := json.Marshal(passing)
		ask = append(ask, "These notes refer to a particular moment and have no end date: "+string(data)+". Remove remarks about particular messages or updates, set at for something temporary, or leave the note out. Keep a lasting rule as it is.")
	}
	if len(similar) > 0 {
		if s.openedHere == nil {
			s.openedHere = map[string]bool{}
		}
		for _, k := range similar {
			s.openedHere[k.Ref] = true
		}
		data, _ := json.Marshal(similar)
		ask = append(ask, "Compare with these saved notes: "+string(data)+". Leave a new note out if one already says it. If the new one changes, narrows or extends a saved note, pass its ref as target and write the complete current wording in detail. If both stay true on their own, keep the new note without target.")
	}
	if len(ask) == 0 {
		return ""
	}
	return strings.Join(ask, " ") + " Then send the notes again. You are asked this only once."
}

// ReviewNotes does the same for all notes of a planned reply.
func (p *PlanSession) ReviewNotes(raw [][]byte) string {
	var notes []agenttools.Proposal
	for _, args := range raw {
		var note struct {
			Detail  string `json:"detail"`
			Section string `json:"section"`
			Area    string `json:"area"`
			At      string `json:"at"`
			Target  string `json:"target"`
		}
		if json.Unmarshal(args, &note) == nil {
			notes = append(notes, agenttools.Proposal{Tool: "save_memory", Detail: note.Detail, Section: note.Section, Area: note.Area, At: note.At, Target: note.Target})
		}
	}
	question := p.s.reviewNotes(notes...)
	if question != "" {
		// The corrected notes must not be questioned again.
		p.s.reviewedAll = true
	}
	return question
}
