package evals

import (
	"encoding/json/v2"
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
	// Scope is topic for a note of this project. The default is global.
	Scope string `json:"scope,omitempty"`
}

// notebooks returns what the worker lets this turn search. An ordinary
// evaluation offers notes only if the case has some. A model comparison offers
// them like the worker does, also when they are empty.
func (c scenario) notebooks(r *turn.Request) *turn.MemoryScope {
	if c.Scope != nil {
		if len(c.Scope.Books)+len(c.Scope.Refs) == 0 {
			return nil
		}
		return c.Scope
	}
	all := &turn.MemoryScope{Books: []string{"global"}, Categories: agenttools.NoteCategories}
	if !c.production {
		if len(c.Memory) == 0 {
			return nil
		}
		return all
	}
	var job struct {
		Task string `json:"memoryTask"`
	}
	switch c.Mode {
	case "main", "topic":
		if r.File != nil || c.Side && len(c.Memory) == 0 {
			return nil
		}
		if c.Mode == "topic" {
			all.Books = []string{"global", "topic"}
		}
		return all
	case "route", "investigate", "critical":
		all.Categories = []string{"delivery"}
		return all
	case "brief":
		all.Categories = []string{"agenda", "delivery"}
		return all
	case "preferences":
		if json.Unmarshal([]byte(c.Owner), &job) == nil && job.Task != "" {
			return nil
		}
		return all
	}
	return nil
}

func (c scenario) remembers(r *turn.Request) error {
	scope := c.notebooks(r)
	if scope == nil {
		if len(c.Memory) > 0 {
			return errors.New("this turn has no notes")
		}
		return nil
	}
	if r.File != nil || !r.Interactive && c.Scope == nil && !c.production {
		return errors.New("memory requires a chat without an attachment, or a memoryScope")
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
		if n.Scope == "" {
			n.Scope = "global"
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
	r.Memory = scope
	seen := map[string]bool{}
	for _, ref := range scope.Refs {
		seen[ref] = true
	}
	r.Recall = func(q turn.MemoryQuery) (turn.MemoryPage, error) {
		item := func(n note) turn.MemoryItem {
			return turn.MemoryItem{Ref: n.Ref, Scope: n.Scope, Category: n.Category, Origin: n.Origin, Revision: 1, Observed: n.Observed, Expires: n.Expires, Corrected: n.Corrected, Evidence: 1}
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
		if !slices.Contains(scope.Books, q.Scope) || q.Category != "" && !slices.Contains(scope.Categories, q.Category) || q.Query == "" && q.Category == "" {
			return turn.MemoryPage{Status: "unavailable"}, nil
		}
		var rows []note
		var bodies []string
		for _, n := range notes {
			if n.Scope == q.Scope && slices.Contains(scope.Categories, n.Category) && (q.Category == "" || n.Category == q.Category) {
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
