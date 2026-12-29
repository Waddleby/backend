package evals

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// A saved note in the owner's global notebook. The runner applies the same
// expiry, ordering and matching rules as the worker, without a database.
type note struct {
	Ref      string `json:"ref"`
	Category string `json:"category"`
	Origin   string `json:"origin,omitempty"`
	Observed string `json:"observed"`
	Expires  string `json:"expires,omitempty"`
	// When the owner last reworded the note.
	Corrected string `json:"corrected,omitempty"`
	Body      string `json:"body"`
}

func (c scenario) remembers(r *turn.Request) error {
	if len(c.Memory) == 0 {
		return nil
	}
	if !r.Interactive || r.File != nil {
		return errors.New("memory requires a chat without an attachment")
	}
	now := time.Now()
	if c.At != "" {
		at, err := time.Parse(time.RFC3339, c.At)
		if err != nil {
			return err
		}
		now, r.AsOf = at, at
	}
	var notes []note
	for _, n := range c.Memory {
		_, err := time.Parse(time.RFC3339, n.Observed)
		if err != nil || len(n.Ref) != 36 || n.Body == "" || !slices.Contains(agenttools.NoteCategories, n.Category) {
			return fmt.Errorf("invalid note %q", n.Ref)
		}
		if n.Expires != "" {
			end, err := time.Parse(time.RFC3339, n.Expires)
			if err != nil {
				return err
			}
			if !end.After(now) {
				continue
			}
		}
		if n.Origin == "" {
			n.Origin = "owner"
		}
		notes = append(notes, n)
	}
	slices.SortStableFunc(notes, func(a, b note) int {
		if (a.Origin == "owner") != (b.Origin == "owner") {
			if a.Origin == "owner" {
				return -1
			}
			return 1
		}
		return strings.Compare(b.Observed, a.Observed)
	})
	r.Memory = &turn.MemoryScope{Books: []string{"global"}, Categories: agenttools.NoteCategories}
	seen := map[string]bool{}
	r.Recall = func(q turn.MemoryQuery) (turn.MemoryPage, error) {
		item := func(n note) turn.MemoryItem {
			return turn.MemoryItem{Ref: n.Ref, Scope: "global", Category: n.Category, Origin: n.Origin, Revision: 1, Observed: n.Observed, Expires: n.Expires, Corrected: n.Corrected, Evidence: 1}
		}
		if q.Ref != "" {
			i := slices.IndexFunc(notes, func(n note) bool { return n.Ref == q.Ref })
			if i < 0 || !seen[q.Ref] {
				return turn.MemoryPage{Status: "unavailable"}, nil
			}
			found := item(notes[i])
			found.Body = notes[i].Body
			return turn.MemoryPage{Status: "ok", Items: []turn.MemoryItem{found}}, nil
		}
		if q.Compare != "" {
			bodies := make([]string, len(notes))
			for i, n := range notes {
				bodies[i] = n.Body
			}
			page := turn.MemoryPage{Status: "empty"}
			for _, m := range agenttools.MatchNotes(q.Compare, bodies) {
				if n := notes[m.Index]; len(page.Items) < 4 && (m.Words > 1 || n.Category == q.Category) {
					found := item(n)
					found.Body = n.Body
					page.Status, page.Items = "ok", append(page.Items, found)
				}
			}
			return page, nil
		}
		if q.Scope != "global" || q.Query == "" && q.Category == "" {
			return turn.MemoryPage{Status: "unavailable"}, nil
		}
		var rows []note
		var bodies []string
		for _, n := range notes {
			if q.Category == "" || n.Category == q.Category {
				rows, bodies = append(rows, n), append(bodies, n.Body)
			}
		}
		page := turn.MemoryPage{Status: "empty"}
		var found []int
		if q.Query == "" {
			for i := range rows {
				found = append(found, i)
			}
		}
		for _, m := range agenttools.MatchNotes(q.Query, bodies) {
			found = append(found, m.Index)
		}
		if len(found) == 0 && q.Category == "" {
			page.Sections = map[string]int{}
			for _, n := range rows {
				page.Sections[n.Category]++
			}
		}
		for _, i := range found[min(q.Offset, len(found)):] {
			if len(page.Items) == 4 {
				page.Next = q.Offset + 4
				break
			}
			seen[rows[i].Ref] = true
			page.Status = "ok"
			match := item(rows[i])
			if q.Query != "" {
				match.Body = rows[i].Body
			}
			page.Items = append(page.Items, match)
		}
		return page, nil
	}
	return nil
}
