package gateway

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"
	"unicode"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/turn"
)

// Only an already permitted read in this account and conversation can
// provide calendar context. Opening an approval does not call a provider.
type eventKey struct{ account, rev, topic, calendar, event string }
type eventContext struct {
	ETag  string `json:"etag"`
	ID    string `json:"id"`
	Title string `json:"summary"`
	Start struct {
		Date     string `json:"date"`
		DateTime string `json:"dateTime"`
	} `json:"start"`
	End struct {
		Date     string `json:"date"`
		DateTime string `json:"dateTime"`
	} `json:"end"`
}
type eventPreview struct {
	eventContext
	until time.Time
}

func calendarID(s string) string {
	if s == "" {
		return "primary"
	}
	return s
}
func (c *Service) rememberEvents(topic string, p policy, q turn.ToolQuery, result string) {
	if topic != "" && (q.Tool == "list_tasks" || q.Tool == "get_task") {
		c.rememberTasks(topic, p, q, result)
		return
	}
	if topic == "" || (q.Tool != "list_events" && q.Tool != "search_events" && q.Tool != "get_event") {
		return
	}
	var args struct {
		Calendar string `json:"calendarId"`
	}
	var list struct {
		Items []eventContext `json:"items"`
	}
	if json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return
	}
	if q.Tool == "get_event" {
		var event eventContext
		if json.Unmarshal([]byte(result), &event) != nil {
			return
		}
		list.Items = []eventContext{event}
	} else if json.Unmarshal([]byte(result), &list) != nil {
		return
	}
	c.cachePreviews(q.Account, p.Rev, topic, calendarID(args.Calendar), list.Items)
}
func (c *Service) cachePreviews(account, rev, topic, collection string, items []eventContext) {
	if c.eventPreviews == nil {
		c.eventPreviews = map[eventKey]eventPreview{}
	}
	for _, item := range items {
		if item.ID == "" || len(item.Title) > 1000 {
			continue
		}
		if len(c.eventPreviews) >= 256 {
			var oldest eventKey
			for k, v := range c.eventPreviews {
				if oldest.event == "" || v.until.Before(c.eventPreviews[oldest].until) {
					oldest = k
				}
			}
			delete(c.eventPreviews, oldest)
		}
		c.eventPreviews[eventKey{account, rev, topic, collection, item.ID}] = eventPreview{item, time.Now().Add(10 * time.Minute)}
	}
}

func (e eventContext) when(zone string) string {
	if e.Start.Date != "" {
		return e.Start.Date + " · All day"
	}
	from, err := time.Parse(time.RFC3339, e.Start.DateTime)
	if err != nil {
		return ""
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	to, _ := time.Parse(time.RFC3339, e.End.DateTime)
	return span(from, to, loc)
}
func span(from, to time.Time, loc *time.Location) string {
	from = from.In(loc)
	when := from.Format("Mon, 2 Jan 2006 · 15:04")
	if !to.IsZero() {
		to = to.In(loc)
		format := "15:04"
		if to.YearDay() != from.YearDay() || to.Year() != from.Year() {
			format = "2 Jan 2006 · 15:04"
		}
		when += " – " + to.Format(format)
	}
	return when + " " + from.Format("MST")
}
func readable(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r == '_' {
			b.WriteByte(' ')
			continue
		}
		if i == 0 {
			r = unicode.ToUpper(r)
		} else if unicode.IsUpper(r) {
			b.WriteByte(' ')
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}
func fieldText(raw jsontext.Value) string {
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	var values []string
	if json.Unmarshal(raw, &values) == nil && len(values) > 0 {
		return strings.Join(values, "\n")
	}
	return string(raw)
}

var approvalPresenters = map[string]connector.PresentApproval{
	"docs": editorApproval, "sheets": editorApproval, "slides": editorApproval, "tasks": tasksApproval, "calendar": calendarApproval, "gmail": mailApproval, "drive": driveApproval,
	"slack": slackApproval, "discord": discord.PresentApproval,
}

// A first-party presenter can rename, order and group fields. Every other
// supplied argument remains visible. External MCP text cannot set the CTA.
func (c *Service) present(t target, p policy, r rule, q turn.ToolQuery, topic string) connector.ApprovalCard {
	card := connector.ApprovalCard{Version: 1, Kind: "tool", Title: readable(q.Tool), Confirm: "Approve once", Reject: "Don’t allow", Effect: "Run this tool once with the arguments below."}
	if !googleService(t.Service) && approvalPresenters[t.Service] == nil && t.Service != home.ID {
		return card
	}
	var args map[string]jsontext.Value
	if json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return card
	}
	values := connector.ApprovalFields{}
	for key, value := range args {
		values[key] = fieldText(value)
	}
	card.Kind = t.Service
	card.Effect = r.Description
	if r.Read {
		card.Confirm = "Allow once"
	}
	if t.Service == "tasks" && values["etag"] != "" {
		key := eventKey{q.Account, p.Rev, topic, "tasks/" + values["listId"], values["taskId"]}
		if v := c.eventPreviews[key]; time.Now().Before(v.until) && v.ETag == values["etag"] {
			card.Add("Title", v.Title)
		}
	}
	if t.Service == "calendar" {
		id := values.Take("eventId")
		cal := calendarID(values.Take("calendarId"))
		if id != "" {
			event := c.eventPreviews[eventKey{q.Account, p.Rev, topic, cal, id}]
			if time.Now().Before(event.until) && event.Title != "" {
				card.Add("Meeting", event.Title)
				card.Add("When", event.when(c.Zone))
			} else {
				card.Add("Event ID", id)
			}
		}
		if cal != "primary" {
			card.Add("Calendar", cal)
		}
	}
	if t.Service == home.ID && q.Tool == agenttools.HomeControl {
		if d, err := c.proposeHome(t, q); err == nil {
			homeApproval(&card, d, values)
		}
	}
	if link := c.discordLinks[t.ID]; t.Service == "discord" && q.Tool == discord.SendTool && link != nil {
		// Draft refuses unknown arguments, so only the session can supply this name.
		if ch, ok := link.client.Destination(values["channelId"]); ok {
			values[discord.ChannelName] = ch.Name
		}
	}
	if t.Service == "gmail" && editableField(t.Service, q.Tool) != "" {
		// The owner sees which of their addresses writes. A label they gave the
		// account must not pass for one.
		card.Add("From", cmp.Or(c.addresses[t.Entry.GrantID].value, "Address not confirmed. Account “"+t.Name+"”"))
	}
	if present := approvalPresenters[t.Service]; present != nil {
		present(q.Tool, r.Read, &card, values)
	}
	var keys []string
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		values.Show(&card, readable(k), k)
	}
	return card
}
