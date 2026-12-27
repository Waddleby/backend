package gateway

import (
	"context"
	"encoding/json/v2"
	"net/url"
	"time"

	"waddleby.local/waddleby/connector"
)

func (g googleReader) calendarTool(ctx context.Context, name string, a googleArgs, zone string) (string, error) {
	params := a.pagination("maxResults")
	if name == "list_calendars" {
		params.Set("fields", "nextPageToken,items(id,summary,timeZone,primary,accessRole)")
		return g.json(ctx, "GET", calendarBase+"users/me/calendarList", params, nil)
	}
	id := a.str("calendarId")
	if id == "" {
		id = "primary"
	}
	if !resourceID.MatchString(id) && !mailAddress(id) {
		return "", errDenied
	}
	events := calendarBase + "calendars/" + url.PathEscape(id) + "/events"
	if a.str("eventId") != "" {
		events += "/" + a.str("eventId")
	}
	if a.str("timeZone") != "" {
		zone = a.str("timeZone")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", errGoogleArguments
	}
	times := map[string]time.Time{}
	for _, key := range []string{"start", "end"} {
		if raw := a.str(key + "Time"); raw != "" {
			v, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				v, err = time.ParseInLocation("2006-01-02T15:04:05", raw, loc)
			}
			if err != nil {
				v, err = time.ParseInLocation("2006-01-02T15:04", raw, loc)
			}
			if err != nil {
				return "", errGoogleArguments
			}
			times[key] = v
		}
	}
	start, end := times["start"], times["end"]
	if !end.IsZero() && !end.After(start) {
		return "", errGoogleArguments
	}
	var attendees []map[string]string
	if emails, ok := a["attendeeEmails"].([]any); ok {
		for _, x := range emails {
			if !mailAddress(x.(string)) {
				return "", errGoogleArguments
			}
			attendees = append(attendees, map[string]string{"email": x.(string)})
		}
	}
	write := url.Values{"sendUpdates": {"all"}, "fields": {"id,status,htmlLink"}}
	switch name {
	case "get_event":
		return g.json(ctx, "GET", events, url.Values{"fields": {"id,etag,summary,description,status,start,end,location,htmlLink,attendees(displayName,email,responseStatus,self),organizer,hangoutLink"}}, nil)
	case "list_events", "search_events":
		if name == "list_events" {
			if start.IsZero() {
				start = time.Now()
			}
			if end.IsZero() {
				end = start.Add(48 * time.Hour)
			}
			if !end.After(start) {
				return "", errGoogleArguments
			}
		}
		if !start.IsZero() {
			params.Set("timeMin", start.Format(time.RFC3339))
		}
		if !end.IsZero() {
			params.Set("timeMax", end.Format(time.RFC3339))
		}
		if a.str("query") != "" {
			params.Set("q", a.str("query"))
		}
		params.Set("orderBy", "startTime")
		params.Set("singleEvents", "true")
		params.Set("fields", "nextPageToken,timeZone,items(id,etag,summary,status,start,end,location,htmlLink)")
		return g.json(ctx, "GET", events, params, nil)
	case "create_event", "update_event":
		body := map[string]any{}
		for _, key := range []string{"summary", "description", "location"} {
			if v, ok := a[key]; ok {
				body[key] = v
			}
		}
		for k, t := range times {
			body[k] = map[string]string{"dateTime": t.Format(time.RFC3339)}
		}
		if len(attendees) > 0 {
			body["attendees"] = attendees
		}
		if len(body) == 0 {
			return "", errGoogleArguments
		}
		if name == "create_event" {
			return g.json(ctx, "POST", events, write, body)
		}
		return g.json(ctx, "PATCH", events, write, body)
	case "delete_event":
		return g.json(ctx, "DELETE", events, url.Values{"sendUpdates": {"all"}}, nil)
	case "respond_to_event":
		switch a.str("responseStatus") {
		case "accepted", "declined", "tentative":
		default:
			return "", errGoogleArguments
		}
		var event struct {
			Attendees []struct {
				Self  bool   `json:"self"`
				Email string `json:"email"`
			} `json:"attendees"`
		}
		if err := g.read(ctx, events, url.Values{"fields": {"attendees(self,email)"}}, &event); err != nil {
			return "", err
		}
		for _, person := range event.Attendees {
			if person.Self && person.Email != "" {
				return g.json(ctx, "PATCH", events, write, map[string]any{"attendeesOmitted": true, "attendees": []map[string]string{{"email": person.Email, "responseStatus": a.str("responseStatus")}}})
			}
		}
	case "suggest_time":
		items := []map[string]string{{"id": "primary"}}
		for _, person := range attendees {
			items = append(items, map[string]string{"id": person["email"]})
		}
		if end.Sub(start) > 31*24*time.Hour {
			return "", errGoogleArguments
		}
		data, err := g.request(ctx, "POST", calendarBase+"freeBusy", nil, map[string]any{"items": items, "timeMin": start, "timeMax": end})
		if err != nil {
			return "", err
		}
		var availability struct {
			Calendars map[string]struct {
				Errors []any `json:"errors"`
				Busy   []struct {
					Start time.Time `json:"start"`
					End   time.Time `json:"end"`
				} `json:"busy"`
			} `json:"calendars"`
		}
		if json.Unmarshal(data, &availability) != nil || len(availability.Calendars) != len(items) {
			return "", errGoogleArguments
		}
		duration := time.Duration(a.number("durationMinutes")) * time.Minute
		for candidate := start; !candidate.Add(duration).After(end); {
			next := candidate
			for _, cal := range availability.Calendars {
				if len(cal.Errors) > 0 || cal.Busy == nil {
					return "", errGoogleArguments
				}
				for _, busy := range cal.Busy {
					if busy.Start.Before(candidate.Add(duration)) && busy.End.After(next) {
						next = busy.End
					}
				}
			}
			if next.Equal(candidate) {
				return encode(map[string]any{"start": candidate.In(loc), "end": candidate.Add(duration).In(loc)})
			}
			candidate = next
		}
		return `{"available":false}`, nil
	}
	return "", errDenied
}

func calendarApproval(tool string, read bool, card *connector.ApprovalCard, values connector.ApprovalFields) {
	switch tool {
	case "respond_to_event":
		status := values.Take("responseStatus")
		action := map[string]string{"declined": "Decline invitation", "accepted": "Accept invitation", "tentative": "Reply maybe"}[status]
		if action != "" {
			card.Title = action
			card.Confirm = action
		}
		card.Reject = "Don’t send"
		card.Add("Response", map[string]string{"declined": "Declined", "accepted": "Accepted", "tentative": "Maybe"}[status])
		card.Add("Comment", "None")
		card.Effect = "The organizer will receive your RSVP. Google may also notify other guests."
		card.Destructive = status == "declined"
	case "delete_event":
		card.Title = "Delete event"
		card.Confirm = card.Title
		card.Reject = "Keep event"
		card.Destructive = true
		card.Effect = "Google Calendar will remove this event and notify attendees."
	case "create_event", "update_event":
		if tool == "create_event" {
			card.Confirm = "Create event"
		} else {
			card.Confirm = "Update event"
		}
		card.Effect = "Google Calendar will notify attendees."
		values.Show(card, "Title", "summary")
		values.Show(card, "Start", "startTime")
		values.Show(card, "End", "endTime")
		values.Show(card, "Time zone", "timeZone")
		values.Show(card, "Guests", "attendeeEmails")
		values.Show(card, "Location", "location")
		values.Show(card, "Description", "description")
	}
}
