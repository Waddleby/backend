package console

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"waddleby.local/waddleby/setup"
)

// SetupPart is a service with settings of its own and the groups it has.
type SetupPart struct {
	Groups []string
	setup.Source
}

// setupOrder is the order on the page. One service can own several parts of it.
var setupOrder = []string{"google", "slack", "apple", "models", "screening", "screening-rules", "calls", "background", "push"}

type serverSetup struct {
	Groups []setup.Group `json:"groups"`
	// Missing names groups whose service doesn't answer.
	Missing []string `json:"missing,omitempty"`
}

func (c *Console) serverSetup(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	if r.Method == http.MethodGet {
		_ = json.MarshalWrite(w, c.setupGroups(r.Context()))
		return
	}
	// A key file of Google has 2 KiB. Two of them and the rest still fit.
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	var in setup.Change
	if err != nil || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	for _, part := range c.Setup {
		for _, id := range part.Groups {
			if id != in.Group {
				continue
			}
			ctx, cancel := context.WithTimeout(r.Context(), 23*time.Second)
			defer cancel()
			reply := part.Change(ctx, in)
			switch {
			case reply.Conflict:
				w.WriteHeader(409)
			case reply.Problem != "":
				w.WriteHeader(422)
			}
			_ = json.MarshalWrite(w, reply)
			return
		}
	}
	w.WriteHeader(404)
}

func (c *Console) setupGroups(ctx context.Context) serverSetup {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	found := make([][]setup.Group, len(c.Setup))
	var all sync.WaitGroup
	for i, part := range c.Setup {
		all.Go(func() {
			if groups, err := part.Source.Groups(ctx); err == nil {
				found[i] = groups
			}
		})
	}
	all.Wait()
	out := serverSetup{Groups: []setup.Group{}}
	for i, groups := range found {
		if groups == nil {
			out.Missing = append(out.Missing, c.Setup[i].Groups...)
		}
		out.Groups = append(out.Groups, groups...)
	}
	place := func(g setup.Group) int { return slices.Index(setupOrder, g.ID) }
	slices.SortStableFunc(out.Groups, func(a, b setup.Group) int { return place(a) - place(b) })
	return out
}
