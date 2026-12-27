package evals

import (
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/turn"
)

// A fictional primary calendar that answers like Google. A search returns
// only the requested window in pages, and an all-day entry ends on the following date.
type fictionalCalendar []struct {
	Summary string `json:"summary"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

const calendarRoute = "google_0123456789abcdef"

var calendarTools = []map[string]any{
	calendarTool("list_events", "Browse a time window, defaulting to the next 48 hours on the primary calendar. For a topic use search_events. Use RFC3339 times or local ISO times with timeZone.", nil),
	calendarTool("search_events", "Search events by text across a calendar. Optional RFC3339 time window.", []string{"query"}),
}

func calendarTool(name, help string, required []string) map[string]any {
	fields := map[string]any{}
	for _, key := range append([]string{"calendarId", "startTime", "endTime", "timeZone", "pageToken", "orderBy"}, required...) {
		fields[key] = map[string]string{"type": "string"}
	}
	fields["pageSize"] = map[string]string{"type": "integer"}
	return map[string]any{"name": name, "description": help, "read": true,
		"schema": map[string]any{"type": "object", "properties": fields, "required": append([]string{}, required...), "additionalProperties": false}}
}

func (f fictionalCalendar) invoke(now time.Time) func(turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	return func(q turn.ToolQuery) (string, error) {
		if q.Action == "list_mcp_tools" {
			return encode([]turn.ToolAccount{{ID: calendarRoute, Name: "Work", Service: "calendar", Read: []string{"list_events", "search_events"}}})
		}
		i := slices.IndexFunc(calendarTools, func(t map[string]any) bool { return t["name"] == q.Tool })
		if q.Account != calendarRoute || i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			return encode(calendarTools[i])
		}
		var in struct {
			Calendar string `json:"calendarId"`
			Query    string `json:"query"`
			Start    string `json:"startTime"`
			End      string `json:"endTime"`
			Zone     string `json:"timeZone"`
			Order    string `json:"orderBy"`
			Page     string `json:"pageToken"`
			Size     int    `json:"pageSize"`
		}
		if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &in, json.RejectUnknownMembers(true)) != nil {
			return "", turn.GatewayFailure("arguments")
		}
		zone := now.Location()
		if in.Zone != "" {
			loc, err := time.LoadLocation(in.Zone)
			if err != nil {
				return "", turn.GatewayFailure("arguments")
			}
			zone = loc
		}
		parse := func(raw string) (time.Time, bool) {
			for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
				if at, err := time.ParseInLocation(layout, raw, zone); err == nil {
					return at, true
				}
			}
			return time.Time{}, false
		}
		from, hasFrom := parse(in.Start)
		to, hasTo := parse(in.End)
		if in.Start != "" && !hasFrom || in.End != "" && !hasTo || hasTo && !to.After(from) {
			return "", turn.GatewayFailure("arguments")
		}
		if q.Tool == "list_events" {
			if !hasFrom {
				from, hasFrom = now, true
			}
			if !hasTo {
				to, hasTo = from.Add(48*time.Hour), true
			}
		}
		items := []map[string]any{}
		for _, e := range f {
			start, ok := parse(e.Start)
			end, valid := parse(e.End)
			if !ok || !valid {
				return "", turn.GatewayFailure("arguments")
			}
			if hasFrom && !end.After(from) || hasTo && !start.Before(to) || !strings.Contains(strings.ToLower(e.Summary), strings.ToLower(in.Query)) {
				continue
			}
			key := "dateTime"
			if len(e.Start) == len(time.DateOnly) {
				key = "date"
			}
			items = append(items, map[string]any{"summary": e.Summary, "status": "confirmed", "start": map[string]string{key: e.Start}, "end": map[string]string{key: e.End}})
		}
		// The gateway asks for ten entries by default and refuses more than 50.
		size, offset := in.Size, 0
		if size == 0 {
			size = 10
		}
		if in.Page != "" {
			n, err := strconv.Atoi(in.Page)
			if err != nil || n < 1 || n > len(items) {
				return "", turn.GatewayFailure("arguments")
			}
			offset = n
		}
		page := map[string]any{"timeZone": zone.String()}
		if size < 1 || size > 50 {
			return "", turn.GatewayFailure("arguments")
		}
		if offset+size < len(items) {
			page["nextPageToken"] = strconv.Itoa(offset + size)
		}
		page["items"] = items[offset:min(offset+size, len(items))]
		text, err := encode(page)
		if err == nil && offset < len(items) {
			text += "\nView: card-1"
		}
		return text, err
	}
}
