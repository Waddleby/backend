package chat

import (
	"strconv"
	"strings"
)

// handles gives the records of one batch short names. A model copying a UUID
// now and then changes a character, and its answer then fits no record.
type handles struct {
	short []string // Pairs of a quoted record ID and its quoted name.
	long  map[string]string
}

func (h *handles) add(kind string, ids ...string) {
	if h.long == nil {
		h.long = map[string]string{}
	}
	for n, id := range ids {
		name := kind + strconv.Itoa(n+1)
		h.long[name] = id
		h.short = append(h.short, `"`+id+`"`, `"`+name+`"`)
	}
}

// shorten replaces whole JSON strings only. Quotes inside a text are escaped,
// so an ID that someone wrote into a message never matches.
func (h *handles) shorten(raw []byte) string {
	return strings.NewReplacer(h.short...).Replace(string(raw))
}

// settleNames puts the stored IDs back. An update for a project that was never
// listed still reaches the owner. A private handoff needs its exact destination.
func (j *Job) settleNames(d decision) decision {
	for _, field := range []*string{&d.ID, &d.Topic, &d.Worker, &d.Fulfilled} {
		if id, ok := j.names.long[*field]; ok {
			*field = id
		}
	}
	if d.Decision != "forward" && d.Topic != j.topic && j.targets[d.Topic] == 0 {
		d.Topic = ""
	}
	return d
}
