package evals

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"slices"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// fictionalInvites is a calendar of meetings that others organize. Requests
// wait for an owner who never decides. Pending are those of an earlier turn,
// each a decline.
type fictionalInvites struct {
	Events []struct {
		ID      string    `json:"id"`
		Summary string    `json:"summary"`
		Start   time.Time `json:"start"`
		End     time.Time `json:"end"`
	} `json:"events"`
	Pending map[string]string `json:"pending,omitempty"`
}

// The same words as in the gateway's catalog.
var inviteTools = []agenttools.HomeTool{
	{Name: "list_events", Read: true, Help: "Browse a time window, defaulting to the next 48 hours on the primary calendar. For a topic use search_events. Use RFC3339 times or local ISO times with timeZone.", Fields: "calendarId startTime endTime timeZone pageToken orderBy"},
	{Name: "respond_to_event", Help: "Set your RSVP to accepted, tentative or declined. Notify the organizer. Every guest can read the optional comment. If the owner wants another time, use propose_new_time instead.", Fields: "calendarId eventId! responseStatus! comment"},
	{Name: "propose_new_time", Help: "Ask the organizer of a meeting the owner was invited to for another time. Never declines. Use the ID of one occurrence from list_events. Without endTime the length stays the same. The optional message goes to the organizer. Check the owner's calendar for that time first. For a meeting the owner organizes use update_event.", Fields: "calendarId eventId! startTime! endTime timeZone message"},
}

var errInvites = errors.New("fictional invitations need an interactive chat, a time and no other connected tools")

func (f fictionalInvites) invoke(now time.Time, requests *[]homeAction) func(turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	type request struct{ ID, Account, Tool, State, Title, About, event string }
	var open []request
	title := func(id string) string {
		for _, e := range f.Events {
			if e.ID == id {
				return e.Summary
			}
		}
		return ""
	}
	for id, event := range f.Pending {
		open = append(open, request{id, calendarRoute, "respond_to_event", "pending", "Decline invitation", title(event), event})
	}
	// Independent requests have no right order.
	record := func(a homeAction) {
		*requests = append(*requests, a)
		slices.SortStableFunc(*requests, func(a, b homeAction) int { return cmp.Compare(a.Device, b.Device) })
	}
	return func(q turn.ToolQuery) (string, error) {
		switch q.Action {
		case "list_mcp_tools":
			return encode([]turn.ToolAccount{{ID: calendarRoute, Name: "Work", Service: "calendar", Read: []string{"list_events"}, Review: []string{"respond_to_event", "propose_new_time"}}})
		case "mcp_result", turn.Withdraw:
			if q.Action == "mcp_result" && q.Tool == "" {
				return encode(open)
			}
			i := slices.IndexFunc(open, func(r request) bool { return r.ID == q.Tool })
			if i < 0 {
				return "", turn.GatewayFailure("policy")
			}
			if q.Action == turn.Withdraw && open[i].State == "pending" {
				open[i].State = "withdrawn"
				record(homeAction{Device: open[i].event, Action: q.Action})
			}
			return encode(map[string]string{"state": open[i].State, "reviewId": open[i].ID})
		}
		i := slices.IndexFunc(inviteTools, func(t agenttools.HomeTool) bool { return t.Name == q.Tool })
		if q.Account != calendarRoute || i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			return encode(describe(inviteTools[i]))
		}
		var in map[string]any
		if json.Unmarshal([]byte(q.Arguments), &in) != nil {
			return "", turn.GatewayFailure("arguments")
		}
		at := func(key string) time.Time {
			raw, _ := in[key].(string)
			for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
				if t, err := time.ParseInLocation(layout, raw, now.Location()); err == nil {
					return t
				}
			}
			return time.Time{}
		}
		from, to := at("startTime"), at("endTime")
		if q.Tool == "list_events" {
			from = cmp.Or(from, now)
			to = cmp.Or(to, from.Add(48*time.Hour))
			items := []map[string]any{}
			for _, e := range f.Events {
				if e.End.After(from) && e.Start.Before(to) {
					items = append(items, map[string]any{"id": e.ID, "summary": e.Summary, "status": "confirmed", "start": map[string]any{"dateTime": e.Start}, "end": map[string]any{"dateTime": e.End}})
				}
			}
			return encode(map[string]any{"items": items})
		}
		event, _ := in["eventId"].(string)
		if title(event) == "" {
			return "", turn.GatewayFailure("arguments")
		}
		if i := slices.IndexFunc(open, func(r request) bool { return r.event == event && r.State == "pending" }); i >= 0 {
			return encode(map[string]string{"state": "refused", "reviewId": open[i].ID, "error": "Another answer to this invitation still waits for approval. If the owner wants this one instead, withdraw that one first."})
		}
		action, name := homeAction{Device: event, Action: q.Tool}, "Propose a new time"
		if q.Tool == "propose_new_time" {
			if !from.After(now) {
				return "", turn.GatewayFailure("arguments")
			}
			action.Data = map[string]any{"startTime": from.In(now.Location()).Format(time.RFC3339)}
		} else {
			action.Data, name = map[string]any{"responseStatus": in["responseStatus"]}, "Answer invitation"
		}
		record(action)
		r := request{"00000000-0000-4000-8000-00000000010" + string(rune('0'+len(open)%10)), calendarRoute, q.Tool, "pending", name, title(event), event}
		open = append(open, r)
		return encode(map[string]string{"state": "pending", "reviewId": r.ID, "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
	}
}
