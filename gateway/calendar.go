package gateway

import (
	"context"
	"encoding/json/v2"
	"net/url"
	"strings"
	"time"

	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Only the worker's fixed primary-calendar scan can use this route. Interactive calls have their own field masks.
func (g googleReader) calendar(ctx context.Context, args string, recaps, places bool, guests map[string]string) (string, error) {
	var q struct {
		Start time.Time `json:"startTime"`
		End   time.Time `json:"endTime"`
		Order string    `json:"orderBy"`
		Size  int       `json:"pageSize"`
		Token string    `json:"pageToken"`
	}
	window := 48 * time.Hour
	if recaps {
		window += 4 * time.Hour
	}
	if json.Unmarshal([]byte(args), &q, json.RejectUnknownMembers(true)) != nil || q.Start.IsZero() || q.End.Sub(q.Start) != window || q.Size != 15 || q.Order != "startTime" || len(q.Token) > 2048 {
		return "", errDenied
	}
	params := url.Values{"timeMin": {q.Start.UTC().Format(time.RFC3339)}, "timeMax": {q.End.UTC().Format(time.RFC3339)}, "singleEvents": {"true"}, "orderBy": {"startTime"}, "maxResults": {"15"}, "fields": {"nextPageToken,items(id,recurringEventId,status,summary,start(date,dateTime),end(date,dateTime),transparency,organizer(self),attendees(self,responseStatus),conferenceData(conferenceId,conferenceSolution(key(type))))"}}
	if len(guests) > 0 {
		params.Set("fields", strings.Replace(params.Get("fields"), "attendees(self,", "attendees(email,self,", 1))
	}
	if places {
		params.Set("fields", strings.Replace(params.Get("fields"), "status,summary,", "status,summary,location,", 1))
	}
	if q.Token != "" {
		params.Set("pageToken", q.Token)
	}
	var page struct {
		Items []map[string]any `json:"items"`
		Next  string           `json:"nextPageToken"`
	}
	if err := g.read(ctx, calendarBase+"calendars/primary/events", params, &page); err != nil {
		return "", err
	}
	if page.Items == nil || len(page.Items) > 15 {
		return "", errDenied
	}
	for _, event := range page.Items {
		rows, _ := event["attendees"].([]any)
		for _, item := range rows {
			r, ok := item.(map[string]any)
			if !ok {
				return "", errDenied
			}
			email, _ := r["email"].(string)
			delete(r, "email")
			delete(r, "contact")
			if id := guests[normalizeKey("calendar", email)]; id != "" && r["self"] != true && r["responseStatus"] != "declined" {
				r["contact"] = id
			}
		}
	}
	return encode(map[string]any{"events": page.Items, "nextPageToken": page.Next})
}

// The worker receives opaque IDs for confirmed links only. It cannot
// resolve an ID after the owner removes the link or revokes the grant.
func (c *Service) calendarGuests(t target, p policy) map[string]string {
	if !t.Entry.MatchGuests || !p.Poll {
		return nil
	}
	if _, ok := permitted(t, p, turn.ToolQuery{Tool: "list_events"}, true); !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	book, e := settings.Read[personBook](c.policyDir(), "people")
	if e != nil {
		return nil
	}
	ids := map[string]string{}
	binding := t.binding()
	lookup := c.linkLookup()
	for _, link := range book.Links {
		if link.Account != t.ID || link.Binding != binding || link.ID == "" {
			continue
		}
		src, permissions, err := lookup(link.Book)
		if err != nil || src.binding() != link.BookBinding {
			continue
		}
		rule, ok := permitted(src, permissions, turn.ToolQuery{Tool: "search_contacts"}, false)
		if k := normalizeKey("calendar", link.Key); ok && rule.Mode == "allow" && k != "" {
			ids[k] = digest(link.ID)
		}
	}
	return ids
}
