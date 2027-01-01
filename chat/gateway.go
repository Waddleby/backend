package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/turn"
)

func pollHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func (p *pollCursor) readPage(service, raw string, page int) ([]connector.Resource, string, bool) {
	var next string
	out := []connector.Resource{}
	valid := true
	add := func(prefix, id, state, version string) {
		state = strings.Join(strings.FieldsFunc(state, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }), " ")
		if id == "" || state == "" {
			valid = false
			return
		}
		if len(state) > 160 {
			state = state[:160]
			for !utf8.ValidString(state) {
				state = state[:len(state)-1]
			}
		}
		if len(id) > 126 {
			id = pollHash(id)
		}
		out = append(out, connector.Resource{ID: prefix + ":" + id, State: state, Version: pollHash(version + " " + state)})
	}
	work := func(ref, due string, closed bool) {
		if !valid || len(out) == 0 {
			return
		}
		if p.Work == nil {
			p.Work = map[string]workSignal{}
		}
		row := out[len(out)-1]
		if len(due) > 10 {
			due = due[:10]
		}
		if _, err := time.Parse(time.DateOnly, due); err != nil {
			due = ""
		}
		p.Work[row.ID] = workSignal{Ref: ref, Title: row.State, Due: due, Closed: closed, Seen: p.Started}
	}
	if raw == "" {
		return nil, "", false
	}
	if daily.Known(service) {
		var snapshot daily.Result
		if page != 1 || json.Unmarshal([]byte(raw), &snapshot, json.RejectUnknownMembers(true)) != nil || snapshot.Facts == nil || len(snapshot.Facts) > 128 {
			return nil, "", false
		}
		p.Articles = snapshot.Articles
		for _, fact := range snapshot.Facts {
			if fact.Key == "" || fact.Signal == "" {
				return nil, "", false
			}
			add(service, fact.Key, fact.Text, fact.Signal)
			if !valid {
				return nil, "", false
			}
			out[len(out)-1].Version = pollHash(fact.Signal)
		}
		return out, "", true
	}
	var envelope struct {
		Tasks []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Updated string `json:"updated"`
			Due     string `json:"due"`
			Status  string `json:"status"`
		} `json:"items"`
		CalendarZone   string `json:"timeZone"`
		CalendarAccess string `json:"accessRole"`
		Next           string `json:"nextPageToken"`
		Page           struct {
			Offset int  `json:"offset"`
			More   bool `json:"hasMore"`
		} `json:"page"`
		Files []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Title    string `json:"title"`
			Modified string `json:"modifiedTime"`
		} `json:"files"`
		Events []struct {
			Series     string    `json:"recurringEventId"`
			ID         string    `json:"id"`
			Status     string    `json:"status"`
			Summary    string    `json:"summary"`
			Location   string    `json:"location"`
			Start      eventTime `json:"start"`
			End        eventTime `json:"end"`
			Hangout    string    `json:"hangoutLink"`
			Conference struct {
				ID       string `json:"conferenceId"`
				Solution struct {
					Key struct {
						Type string `json:"type"`
					} `json:"key"`
				} `json:"conferenceSolution"`
			} `json:"conferenceData"`
			Organizer struct {
				Self bool `json:"self"`
			} `json:"organizer"`
			Attendees []struct {
				Contact  string `json:"contact"`
				Self     bool   `json:"self"`
				Response string `json:"responseStatus"`
			} `json:"attendees"`
			Transparency string `json:"transparency"`
		} `json:"events"`
		Issues []struct {
			Due        string `json:"dueDate"`
			Status     string `json:"status"`
			Type       string `json:"statusType"`
			Completed  string `json:"completedAt"`
			Canceled   string `json:"canceledAt"`
			Identifier string `json:"identifier"`
			URL        string `json:"url"`
			ID         string `json:"id"`
			Title      string `json:"title"`
			Updated    string `json:"updatedAt"`
		} `json:"issues"`
	}
	switch service {
	case "homeassistant":
		// Don't store full device inventories as a single model prompt.
		add("home", "context", "Home Assistant context changed. Check current device states.", raw)
	case "github":
		var notifications []struct {
			ID      string `json:"id"`
			Updated string `json:"updated_at"`
			Reason  string `json:"reason"`
			Unread  bool   `json:"unread"`
			Repo    struct {
				Name string `json:"full_name"`
			} `json:"repository"`
			Subject struct {
				Type  string `json:"type"`
				Title string `json:"title"`
				URL   string `json:"url"`
				Last  string `json:"latest_comment_url"`
			} `json:"subject"`
		}
		if json.Unmarshal([]byte(raw), &notifications) != nil || notifications == nil {
			return nil, "", false
		}
		if len(notifications) == 10 {
			next = strconv.Itoa(page + 1)
		}
		for _, n := range notifications {
			// Lead with the repository. Links and areas depend on it. A discussion
			// or an alert has no address of its own.
			title, repo := n.Subject.Title, n.Repo.Name
			if m := githubSubject.FindStringSubmatch(n.Subject.URL); m != nil {
				repo = m[1]
				if m[2] != "" {
					repo += "#" + m[2]
				}
			}
			if title != "" && (repoName.MatchString(repo) || repoRef.MatchString(repo)) {
				title = repo + " · " + title
			}
			add("notification", n.ID, title, n.Updated)
			if valid && githubCanWait(n.Reason) {
				if p.Later == nil {
					p.Later = map[string]bool{}
				}
				p.Later[out[len(out)-1].ID] = true
				// Without a comment GitHub repeats the address of the pull request.
				if n.Reason == "author" && n.Subject.URL != "" && n.Subject.Last == n.Subject.URL {
					if p.Own == nil {
						p.Own = map[string]bool{}
					}
					p.Own[out[len(out)-1].ID] = true
				}
			}
			if n.Subject.Type == "Issue" || n.Subject.Type == "PullRequest" {
				work(githubNotification(n.Subject.URL), "", !n.Unread || n.Reason != "assign" && n.Reason != "review_requested")
			}
		}
	default:
		if json.Unmarshal([]byte(raw), &envelope) != nil {
			return nil, "", false
		}
		switch service {
		case "tasks":
			next = envelope.Next
			if envelope.Tasks == nil && next == "" && !emptyPage(raw) {
				return nil, "", false
			}
			for _, task := range envelope.Tasks {
				if task.Status != "needsAction" {
					return nil, "", false
				}
				if strings.TrimSpace(task.Title) == "" {
					task.Title = "Untitled task"
				}
				add("task", task.ID, task.Title, task.Updated)
				work("", task.Due, false)
			}
		case "drive":
			if envelope.Files == nil && !emptyPage(raw) {
				return nil, "", false
			}
			// Sample the most recently modified files, never walk the entire drive.
			for _, file := range envelope.Files {
				title := file.Name
				if title == "" {
					title = file.Title
				}
				add("drive", file.ID, title, file.Modified)
			}
		case "calendar":
			next = envelope.Next
			if envelope.Events == nil && next == "" && !emptyPage(raw) && (envelope.CalendarZone == "" || envelope.CalendarAccess == "") {
				return nil, "", false
			}
			for _, e := range envelope.Events {
				busy := "busy"
				if strings.EqualFold(e.Transparency, "transparent") || strings.EqualFold(e.Status, "cancelled") {
					busy = "free"
				}
				guests := 0
				for _, person := range e.Attendees {
					if person.Self && person.Response == "declined" {
						busy = "free"
					}
					if !person.Self && person.Response != "declined" {
						guests++
					}
				}
				before := len(out)
				add("calendar", e.ID, e.Start.value()+" – "+e.End.value()+" "+busy+" · "+e.Summary, e.Status)
				if place := physicalPlace(e.Location); place != "" && len(out) > before && busy == "busy" && e.Start.DateTime != "" {
					if p.Places == nil {
						p.Places = map[string]string{}
					}
					p.Places[out[before].ID] = place
				}
				if len(out) > before && busy == "busy" && e.Start.DateTime != "" && (guests > 0 || e.Hangout != "" || e.Conference.ID != "") {
					m := &connector.Meeting{Event: pollHash(e.ID), Guests: guests, Host: e.Organizer.Self, Conference: e.Conference.ID != "" || e.Hangout != ""}
					for _, guest := range e.Attendees {
						if !guest.Self && guest.Response != "declined" && len(guest.Contact) == 64 && len(m.Contacts) < 24 {
							m.Contacts = append(m.Contacts, guest.Contact)
						}
					}
					if e.Series != "" {
						m.Series = pollHash(e.Series)
					}
					if e.Conference.Solution.Key.Type == "hangoutsMeet" {
						candidate := *m
						candidate.Join = "https://meet.google.com/" + e.Conference.ID
						if candidate.Valid() {
							m = &candidate
						}
					}
					if m.Valid() {
						out[before].Meeting = m
					}
				}
			}
		case "linear":
			if envelope.Issues == nil || envelope.Page.More && len(envelope.Issues) == 0 {
				return nil, "", false
			}
			if envelope.Page.More {
				next = strconv.Itoa(envelope.Page.Offset + len(envelope.Issues))
			}
			for _, issue := range envelope.Issues {
				title := issue.Title
				if issue.Identifier != "" && referencedIssue(issue.Identifier) == issue.Identifier {
					ref := issue.Identifier
					if m := linearURL.FindStringSubmatch(issue.URL); m != nil && strings.HasPrefix(issue.URL, m[0]) && m[2] == ref {
						ref = m[0]
					}
					title = ref + " · " + title
				}
				add("issue", issue.ID, title, issue.Updated)
				closed := issue.Completed != "" || issue.Canceled != ""
				for _, key := range []string{issue.Type, issue.Status} {
					switch strings.ToLower(key) {
					case "completed", "done", "canceled", "cancelled", "duplicate":
						closed = true
					}
				}
				work(workReference(issue.URL), issue.Due, closed)
			}
		default:
			return nil, "", false
		}
	}
	return out, next, valid && len(next) <= 2048
}

type eventTime struct {
	Date     string `json:"date"`
	DateTime string `json:"dateTime"`
}

func (t eventTime) value() string {
	if t.DateTime != "" {
		return t.DateTime
	}
	return t.Date
}

func emptyPage(raw string) bool {
	var obj map[string]any
	return json.Unmarshal([]byte(raw), &obj) == nil && obj != nil && len(obj) == 0
}

// Only page tokens from the same, fixed search can be reused. A completed
// scan advances Since to the start of that scan, never to its finish.
type pollCursor struct {
	Work    map[string]workSignal `json:"work,omitempty"`
	Gmail   turn.GmailCursor      `json:"gmail,omitzero"`
	Since   time.Time             `json:"since,omitzero"`
	Started time.Time             `json:"started,omitzero"`
	Next    string                `json:"next,omitempty"`
	Page    int                   `json:"page,omitzero"`
	Rows    []connector.Resource  `json:"rows,omitempty"`
	// Rows that a service marked as a notification rather than a message.
	Later map[string]bool `json:"later,omitempty"`
	// Own pull requests that changed without a comment.
	Own map[string]bool `json:"own,omitempty"`
	// Addresses for departures, by calendar entry. Never part of Rows.
	Places map[string]string `json:"places,omitempty"`
	// Articles go into their own table and create no events.
	Articles []daily.Article `json:"-"`
}

func (p pollCursor) arguments(service string) string {
	args := map[string]any{}
	since := p.Since.Add(-2 * time.Minute).UTC()
	switch service {
	case "tasks":
		args["pageSize"] = 20
		if p.Next != "" {
			args["pageToken"] = p.Next
		}
	case "drive":
		args["pageSize"] = 20
		args["orderBy"] = "lastModified"
		args["excludeContentSnippets"] = true
	case "calendar":
		return p.calendarArguments(p.Started)
	case "github":
		args["page"] = p.Page
		args["perPage"] = 10
		args["since"] = since.Format(time.RFC3339)
	case "linear":
		// The filter takes calendar dates. Start a day early to cover the
		// workspace's time zone. Unchanged versions are dropped later.
		args["view"] = map[string]string{"type": "All"}
		args["filter"] = map[string]any{"assignee": map[string]string{"$is": "current"}, "updatedAt": map[string]string{"$after": since.AddDate(0, 0, -1).Format(time.DateOnly)}}
		args["orderBy"] = "updatedAt"
		args["limit"] = 25
		args["select"] = map[string]bool{"identifier": true, "title": true, "url": true, "status": true, "statusType": true, "dueDate": true, "updatedAt": true, "completedAt": true, "canceledAt": true}
		if n, err := strconv.Atoi(p.Next); err == nil {
			args["skip"] = n
		}
	}
	data, _ := json.Marshal(args)
	return string(data)
}
func (p pollCursor) calendarArguments(from time.Time) string {
	args := map[string]any{"startTime": from.UTC().Format(time.RFC3339), "endTime": p.Started.Add(48 * time.Hour).UTC().Format(time.RFC3339), "orderBy": "startTime", "pageSize": 15}
	if p.Next != "" {
		args["pageToken"] = p.Next
	}
	data, _ := json.Marshal(args)
	return string(data)
}
