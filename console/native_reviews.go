package console

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings"
)

// This is the same finite queue web settings owns. Never copy provider results
// or arguments into chat history or notifications.
func (c *Console) ApprovalSummaries() []chat.ToolApproval {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	var out []chat.ToolApproval
	for _, v := range c.reviews {
		if !chat.ValidID(v.topic) {
			continue
		}
		if v.State == "pending" {
			if _, _, _, ok := c.reviewAccess(v); !ok {
				continue
			}
		}
		out = append(out, v.summary())
	}
	slices.SortFunc(out, func(a, b chat.ToolApproval) int {
		if delta := a.Expires.Compare(b.Expires); delta != 0 {
			return delta
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (c *Console) reviewChanged() {
	if c.ReviewChanged != nil {
		c.ReviewChanged()
	}
}

func (c *Console) submitBatch(w http.ResponseWriter, r *http.Request, id string, choices []reviewChoice) {
	ctx, stop := context.WithTimeout(r.Context(), 45*time.Second)
	defer stop()
	result, err := c.decideBatch(ctx, id, choices)
	switch err {
	case nil:
		_ = json.MarshalWrite(w, result)
	case settings.ErrConflict:
		w.WriteHeader(409)
	case errDenied:
		w.WriteHeader(422)
	default:
		w.WriteHeader(503)
	}
}
func (c *Console) nativeReview(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	revoked := c.Device(token)
	if !ok || revoked == nil || len(r.Header.Values("Authorization")) != 1 {
		w.WriteHeader(401)
		return
	}
	if r.Header.Get("X-Waddleby-Contract") != "v1" {
		w.WriteHeader(412)
		return
	}
	var in struct {
		Decisions []reviewChoice `json:"decisions,omitempty"`
		ID        string         `json:"id"`
		Action    string         `json:"action"`
	}
	if r.Header.Get("Content-Type") != "application/json" || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 96<<10), &in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	if !chat.ValidID(in.ID) || !slices.Contains([]string{"inspect", "approve", "deny", "decide"}, in.Action) {
		w.WriteHeader(422)
		return
	}
	select {
	case <-revoked:
		w.WriteHeader(401)
		return
	default:
	}
	if in.Action == "decide" {
		c.submitBatch(w, r, in.ID, in.Decisions)
		return
	}
	if in.Decisions != nil {
		w.WriteHeader(400)
		return
	}
	if in.Action == "inspect" {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.prune()
		item := c.reviews[in.ID]
		if item == nil {
			w.WriteHeader(410)
			return
		}
		if item.State != "pending" {
			_ = json.MarshalWrite(w, map[string]string{"state": item.State})
			return
		}
		if _, _, _, ok := c.reviewAccess(item); !ok {
			w.WriteHeader(410)
			return
		}
		_ = json.MarshalWrite(w, item)
		return
	}
	ctx, stop := context.WithTimeout(r.Context(), 20*time.Second)
	defer stop()
	state, err := c.decide(ctx, gatewayEdit{ID: in.ID, Action: in.Action})
	if err == settings.ErrConflict {
		w.WriteHeader(409)
		return
	}
	if err != nil {
		w.WriteHeader(503)
		return
	}
	_ = json.MarshalWrite(w, map[string]string{"state": state})
}

func (v *review) summary() chat.ToolApproval {
	detail := ""
	if len(v.Card.Fields) > 0 {
		first := v.Card.Fields[0]
		if first.Label == "Meeting" || first.Label == "Title" || first.Label == "To" || first.Label == "Channel" || first.Label == "File" || first.Label == "Event ID" {
			detail = strings.Join(strings.Fields(first.Value), " ")
			if len([]rune(detail)) > 120 {
				detail = string([]rune(detail)[:119]) + "…"
			}
		}
	}
	state := v.State
	if state == "submitting" {
		state = "running"
	}
	return chat.ToolApproval{ID: v.ID, Topic: v.topic, Origin: v.origin, Label: v.Label, Service: v.Provider, Title: v.Card.Title, Detail: detail, State: state, Expires: v.Expires.Truncate(time.Second)}
}
