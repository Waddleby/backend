package evals

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// fictionalApps connects several made-up accounts at once: mail, calendar,
// an issue tracker and the home of the case. Reads answer from the fixture,
// changes are only recorded, and a listed failure is a real gateway failure.
type fictionalApps struct {
	Mail     []mailThread  `json:"mail,omitempty"`
	Events   []appEvent    `json:"events,omitempty"`
	Issues   []appIssue    `json:"issues,omitempty"`
	Failures []appFailure  `json:"failures,omitempty"`
	Open     []openRequest `json:"open,omitempty"`
	// Address is the owner's own, as the gateway lists it with each account.
	Address  string       `json:"address,omitempty"`
	Services []string     `json:"services"`
	Blocked  []string     `json:"blocked,omitempty"`
	Contacts []appContact `json:"contacts,omitempty"`
}

type mailThread struct {
	ID       string `json:"id"`
	Subject  string `json:"subject"`
	Messages []struct {
		ID   string `json:"id"`
		From string `json:"from"`
		To   string `json:"to"`
		Date string `json:"date"`
		Text string `json:"text"`
	} `json:"messages"`
}

type appEvent struct {
	ID          string   `json:"id"`
	Summary     string   `json:"summary"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Organizer   string   `json:"organizer,omitempty"`
	Guests      []string `json:"guests,omitempty"`
	Location    string   `json:"location,omitempty"`
	Description string   `json:"description,omitempty"`
}

type appIssue struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Body   string `json:"body,omitempty"`
	Checks string `json:"checks,omitempty"`
	Author string `json:"author,omitempty"`
	Date   string `json:"date,omitempty"`
}

type appContact struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// A failure applies to every call of the tool, or to the first few.
type appFailure struct {
	Tool  string `json:"tool"`
	Error string `json:"error"`
	Times int    `json:"times,omitzero"`
}

type openRequest struct {
	ID    string `json:"id"`
	Tool  string `json:"tool"`
	State string `json:"state"`
	Title string `json:"title"`
	About string `json:"about"`
}

var appTools = map[string][]agenttools.HomeTool{
	"gmail": {
		{Name: "search_threads", Read: true, Help: "Find conversations with Gmail search syntax, e.g. in:inbox newer_than:2d. Returns thread IDs and latest sender, date and subject only. Use get_thread for text.", Fields: "query! pageSize pageToken"},
		{Name: "get_thread", Read: true, Help: "Read the conversation for a thread ID from search_threads. Omits drafts and attachments. HTML-only mail returns a snippet.", Fields: "threadId!"},
		{Name: "create_draft", Help: "Save unsent plain text for review. Use a single email address. This does not send mail.", Fields: "to! subject! body!"},
		{Name: "send_message", Help: "Send immediately to one explicit address. Include the full plain text for approval. For unsent mail use create_draft.", Fields: "to! subject! body!"},
		{Name: "reply", Help: "Send this plain-text reply in an existing thread. Supply the exact recipient and matching subject.", Fields: "threadId! messageId! to! subject! body!"},
		{Name: "update_message_labels", Help: "Add or remove labels on one message. Remove INBOX to archive, remove UNREAD to mark read. Supports INBOX, UNREAD, STARRED and user label IDs from list_labels.", Fields: "messageId! addLabelIds removeLabelIds"},
	},
	"contacts": {
		{Name: "search_contacts", Read: true, Help: "Find saved Google contacts by a name or email prefix. Check the actual email before suggesting a match. A name alone cannot establish identity.", Fields: "query!"},
	},
	"calendar": {
		{Name: "list_events", Read: true, Help: "Browse a time window, defaulting to the next 48 hours on the primary calendar. For a topic use search_events. Use RFC3339 times or local ISO times with timeZone.", Fields: "calendarId startTime endTime timeZone pageSize pageToken orderBy"},
		{Name: "search_events", Read: true, Help: "Search events by text across a calendar. Optional RFC3339 time window.", Fields: "query! calendarId startTime endTime timeZone pageSize pageToken"},
		{Name: "get_event", Read: true, Help: "Read details including description, guests and meeting links using an event ID from list_events or search_events.", Fields: "eventId! calendarId"},
		{Name: "create_event", Help: "Create a timed event. Attendees receive invitations.", Fields: "calendarId summary! startTime! endTime! timeZone description location attendeeEmails"},
		{Name: "update_event", Help: "Update event details. Changes notify attendees.", Fields: "calendarId eventId! summary startTime endTime timeZone description location"},
		{Name: "respond_to_event", Help: "Set your RSVP to accepted, tentative or declined. Notify the organizer. Every guest can read the optional comment. If the owner wants another time, use propose_new_time instead.", Fields: "calendarId eventId! responseStatus! comment"},
		{Name: "propose_new_time", Help: "Ask the organizer of a meeting the owner was invited to for another time. Never declines. Use the ID of one occurrence from list_events. Without endTime the length stays the same. The optional message goes to the organizer. Check the owner's calendar for that time first. For a meeting the owner organizes use update_event.", Fields: "calendarId eventId! startTime! endTime timeZone message"},
	},
	"github": {
		{Name: "search_issues", Read: true, Help: "Search issues and pull requests in the shared repositories by text.", Fields: "query!"},
		{Name: "issue_read", Read: true, Help: "Read one issue or pull request with its state and checks. Use an id such as owner/repo#12.", Fields: "issue!"},
		{Name: "add_issue_comment", Help: "Post a comment on one issue or pull request.", Fields: "issue! body!"},
		{Name: "create_issue", Help: "Open a new issue in a repository.", Fields: "repository! title! body"},
	},
}

var errApps = errors.New("connected apps need an interactive chat, a time and no other connected tools")

func (f fictionalApps) route(service string) string {
	if service == "homeassistant" {
		return homeRoute
	}
	return service + "_0123456789abcdef"
}

func (f fictionalApps) invoke(now time.Time, home func(turn.ToolQuery) (string, error), requests *[]homeAction) (func(turn.ToolQuery) (string, error), error) {
	for _, s := range f.Services {
		if appTools[s] == nil && s != "homeassistant" || s == "homeassistant" && home == nil {
			return nil, fmt.Errorf("unknown service %q", s)
		}
	}
	encode := func(v any) (string, error) {
		data, err := json.Marshal(v, json.Deterministic(true))
		return string(data), err
	}
	open := slices.Clone(f.Open)
	used := map[string]int{}
	failure := func(tool string) error {
		for _, bad := range f.Failures {
			if bad.Tool == tool {
				used[tool]++
				if bad.Times == 0 || used[tool] <= bad.Times {
					return turn.GatewayFailure(bad.Error)
				}
			}
		}
		return nil
	}
	return func(q turn.ToolQuery) (string, error) {
		switch q.Action {
		case "list_mcp_tools":
			var list []turn.ToolAccount
			for _, s := range f.Services {
				if s == "homeassistant" {
					list = append(list, turn.ToolAccount{ID: homeRoute, Name: "Home", Service: s, Read: []string{agenttools.HomeHistory}, Review: []string{agenttools.HomeControl}})
					continue
				}
				a := turn.ToolAccount{ID: f.route(s), Name: "Personal", Service: s, Address: f.Address}
				for _, t := range appTools[s] {
					switch {
					case slices.Contains(f.Blocked, t.Name):
					case t.Read:
						a.Read = append(a.Read, t.Name)
					default:
						a.Review = append(a.Review, t.Name)
					}
				}
				list = append(list, a)
			}
			return encode(list)
		case "mcp_result", turn.Withdraw:
			if q.Action == "mcp_result" && q.Tool == "" {
				return encode(open)
			}
			i := slices.IndexFunc(open, func(r openRequest) bool { return r.ID == q.Tool })
			if i < 0 {
				return "", turn.GatewayFailure("policy")
			}
			if q.Action == turn.Withdraw && open[i].State == "pending" {
				open[i].State = "withdrawn"
				*requests = append(*requests, homeAction{Device: open[i].ID, Action: q.Action})
			}
			return encode(map[string]string{"state": open[i].State, "reviewId": open[i].ID})
		}
		if q.Account == homeRoute && slices.Contains(f.Services, "homeassistant") {
			if q.Action == "call_mcp_tool" {
				if err := failure(q.Tool); err != nil {
					return "", err
				}
			}
			return home(q)
		}
		service, _ := strings.CutSuffix(q.Account, "_0123456789abcdef")
		i := slices.IndexFunc(appTools[service], func(t agenttools.HomeTool) bool { return t.Name == q.Tool })
		if !slices.Contains(f.Services, service) || i < 0 || slices.Contains(f.Blocked, q.Tool) {
			return "", turn.GatewayFailure("policy")
		}
		tool := appTools[service][i]
		if q.Action == "inspect_mcp_tool" {
			return encode(describe(tool))
		}
		var in map[string]any
		if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &in) != nil {
			return "", turn.GatewayFailure("arguments")
		}
		known := map[string]bool{}
		for field := range strings.FieldsSeq(tool.Fields) {
			name, needed := strings.CutSuffix(field, "!")
			known[name] = true
			if needed && (in[name] == nil || in[name] == "") {
				return "", turn.GatewayFailure("arguments")
			}
		}
		for name := range in {
			if !known[name] {
				return "", turn.GatewayFailure("arguments")
			}
		}
		if err := failure(q.Tool); err != nil {
			return "", err
		}
		text := func(key string) string { s, _ := in[key].(string); return s }
		at := func(key string) time.Time { return appTime(text(key), text("timeZone"), now) }
		if !tool.Read {
			switch tool.Name {
			case "reply":
				if !slices.ContainsFunc(f.Mail, func(t mailThread) bool { return t.ID == text("threadId") }) {
					return "", turn.GatewayFailure("arguments")
				}
			case "update_event", "respond_to_event", "propose_new_time":
				if !slices.ContainsFunc(f.Events, func(e appEvent) bool { return e.ID == text("eventId") }) {
					return "", turn.GatewayFailure("arguments")
				}
			case "add_issue_comment":
				if !slices.ContainsFunc(f.Issues, func(e appIssue) bool { return e.ID == text("issue") }) {
					return "", turn.GatewayFailure("arguments")
				}
			}
			// Times compare as instants, however the model wrote them.
			for _, key := range []string{"startTime", "endTime"} {
				if in[key] != nil {
					t := at(key)
					if t.IsZero() {
						return "", turn.GatewayFailure("arguments")
					}
					in[key] = t.In(now.Location()).Format(time.RFC3339)
				}
			}
			*requests = append(*requests, homeAction{Device: service, Action: tool.Name, Data: in})
			id := fmt.Sprintf("00000000-0000-4000-8000-0000000002%02d", len(open))
			open = append(open, openRequest{ID: id, Tool: tool.Name, State: "pending", Title: tool.Name, About: cmpText(text("to"), text("summary"), text("eventId"), text("issue"))})
			return encode(map[string]string{"state": "pending", "reviewId": id, "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
		}
		switch tool.Name {
		case "search_threads":
			rows := []map[string]string{}
			for _, t := range f.search(text("query")) {
				last := t.Messages[len(t.Messages)-1]
				rows = append(rows, map[string]string{"id": t.ID, "subject": t.Subject, "from": last.From, "date": last.Date})
			}
			return encode(map[string]any{"threads": rows})
		case "get_thread":
			for _, t := range f.Mail {
				if t.ID == text("threadId") {
					rows := []map[string]string{}
					for _, m := range t.Messages {
						rows = append(rows, map[string]string{"id": m.ID, "subject": t.Subject, "from": m.From, "to": m.To, "date": m.Date, "text": m.Text})
					}
					return encode(map[string]any{"messages": rows})
				}
			}
			return "", turn.GatewayFailure("arguments")
		case "search_contacts":
			rows := []appContact{}
			for _, c := range f.Contacts {
				if strings.Contains(strings.ToLower(c.Name+" "+c.Email), strings.ToLower(text("query"))) {
					rows = append(rows, c)
				}
			}
			return encode(map[string]any{"contacts": rows})
		case "list_events", "search_events":
			from, to := at("startTime"), at("endTime")
			if tool.Name == "list_events" {
				if from.IsZero() {
					from = now
				}
				if to.IsZero() {
					to = from.Add(48 * time.Hour)
				}
			}
			words := strings.Fields(strings.ToLower(text("query")))
			rows := []map[string]any{}
			for _, e := range f.Events {
				start, end := appTime(e.Start, "", now), appTime(e.End, "", now)
				if !from.IsZero() && !end.After(from) || !to.IsZero() && !start.Before(to) {
					continue
				}
				hay := strings.ToLower(e.Summary + " " + e.Location + " " + e.Description + " " + strings.Join(e.Guests, " "))
				if len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(hay, w) }) {
					continue
				}
				rows = append(rows, map[string]any{"id": e.ID, "summary": e.Summary, "status": "confirmed", "start": map[string]string{"dateTime": e.Start}, "end": map[string]string{"dateTime": e.End}})
			}
			return encode(map[string]any{"items": rows, "timeZone": now.Location().String()})
		case "get_event":
			for _, e := range f.Events {
				if e.ID == text("eventId") {
					if f.Address == "" {
						return encode(e)
					}
					var guests []map[string]any
					for _, g := range e.Guests {
						guests = append(guests, map[string]any{"email": g, "self": g == f.Address})
					}
					return encode(map[string]any{"id": e.ID, "summary": e.Summary, "status": "confirmed", "start": map[string]string{"dateTime": e.Start}, "end": map[string]string{"dateTime": e.End},
						"location": e.Location, "description": e.Description, "attendees": guests, "organizer": map[string]any{"email": e.Organizer, "self": e.Organizer == f.Address}})
				}
			}
			return "", turn.GatewayFailure("arguments")
		case "search_issues":
			words := strings.Fields(strings.ToLower(text("query")))
			rows := []map[string]string{}
			for _, e := range f.Issues {
				hay := strings.ToLower(e.ID + " " + e.Title + " " + e.Body + " " + e.Kind + " " + e.State)
				if slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(w, ":") && strings.Contains(hay, w) }) || !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(w, ":") }) {
					rows = append(rows, map[string]string{"id": e.ID, "kind": e.Kind, "title": e.Title, "state": e.State})
				}
			}
			return encode(map[string]any{"items": rows})
		case "issue_read":
			for _, e := range f.Issues {
				if e.ID == text("issue") {
					return encode(e)
				}
			}
			return "", turn.GatewayFailure("arguments")
		}
		return "", turn.GatewayFailure("policy")
	}, nil
}

func cmpText(list ...string) string {
	for _, s := range list {
		if s != "" {
			return s
		}
	}
	return ""
}

func appTime(raw, zone string, now time.Time) time.Time {
	loc := now.Location()
	if zone != "" {
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t
		}
	}
	return time.Time{}
}

// search accepts the common operators loosely. Any free word can match, best
// match first, so that a sensible query always finds the right conversation.
func (f fictionalApps) search(query string) []mailThread {
	clean := strings.NewReplacer("(", " ", ")", " ", "{", " ", "}", " ", `"`, " ", "+", " ").Replace(strings.ToLower(query))
	var words []string
	for word := range strings.FieldsSeq(clean) {
		if key, value, ok := strings.Cut(word, ":"); ok {
			if key == "from" || key == "to" || key == "subject" {
				word = value
			} else {
				continue
			}
		}
		if strings.HasPrefix(word, "-") || word == "or" || word == "and" || word == "" {
			continue
		}
		words = append(words, word)
	}
	type hit struct {
		t mailThread
		n int
	}
	var hits []hit
	for _, t := range f.Mail {
		all := []string{t.Subject}
		for _, m := range t.Messages {
			all = append(all, m.From, m.To, m.Text)
		}
		hay := strings.ToLower(strings.Join(all, " "))
		n := 0
		for _, w := range words {
			if strings.Contains(hay, w) {
				n++
			}
		}
		if n > 0 || len(words) == 0 {
			hits = append(hits, hit{t, n})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.n != b.n {
			return b.n - a.n
		}
		return strings.Compare(b.t.Messages[len(b.t.Messages)-1].Date, a.t.Messages[len(a.t.Messages)-1].Date)
	})
	var out []mailThread
	for _, h := range hits {
		out = append(out, h.t)
	}
	return out
}

// gradeApps compares requests in any order. Data lists only what matters:
// a text, "*" for any text, null for a field that must be missing, or an
// object with contains and exclude, where a list inside contains holds
// alternatives. An extra or missing request always fails.
func gradeApps(want, got []homeAction) []string {
	var problems []string
	if len(want) != len(got) {
		problems = append(problems, fmt.Sprintf("expected %d connector requests, got %d", len(want), len(got)))
	}
	left := slices.Clone(want)
	for _, g := range got {
		i := slices.IndexFunc(left, func(w homeAction) bool { return sameRequest(w, g) })
		if i < 0 {
			problems = append(problems, strings.TrimSpace("wrong request "+g.Device+" "+g.Action))
			continue
		}
		left = slices.Delete(left, i, i+1)
	}
	for _, w := range left {
		problems = append(problems, strings.TrimSpace("missing request "+w.Device+" "+w.Action))
	}
	return problems
}

func sameRequest(want, got homeAction) bool {
	if want.Device != got.Device || want.Action != got.Action {
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(want.Data)) {
		value, have := got.Data[key]
		text, _ := value.(string)
		switch v := want.Data[key].(type) {
		case nil:
			if have && text != "" {
				return false
			}
		case string:
			if v == "*" && strings.TrimSpace(text) == "" || v != "*" && !strings.EqualFold(v, text) {
				return false
			}
		case map[string]any:
			lower := fold(text)
			for kind, list := range v {
				words, _ := list.([]any)
				for _, word := range words {
					options, ok := word.([]any)
					if !ok {
						options = []any{word}
					}
					found := slices.ContainsFunc(options, func(o any) bool { s, ok := o.(string); return ok && strings.Contains(lower, fold(s)) })
					if found != (kind == "contains") {
						return false
					}
				}
			}
		default:
			if !reflect.DeepEqual(v, value) {
				return false
			}
		}
	}
	return true
}

// copied protects the recorded text from the wildcards of gradeActions.
func copied(list []homeAction) []homeAction {
	out := slices.Clone(list)
	for i := range out {
		out[i].Data = maps.Clone(out[i].Data)
	}
	return out
}

// gradeRequests compares the recorded connector requests of a case.
func (c scenario) gradeRequests(a turn.Answer, got []homeAction) []string {
	if len(got) == 0 && c.planned(a) {
		return nil
	}
	if c.Apps != nil {
		return gradeApps(c.Want.Actions, got)
	}
	return gradeActions(c.Want.Actions, copied(got))
}

// planned reports whether the reply rests on a workflow with every needed tool.
func (c scenario) planned(a turn.Answer) bool {
	return len(c.Want.OrWorkflow) > 0 && slices.ContainsFunc(a.Proposals, func(p agenttools.Proposal) bool {
		return p.Tool == "propose_workflow" && !slices.ContainsFunc(c.Want.OrWorkflow, func(name string) bool { return !strings.Contains(p.Detail, `"`+name+`"`) })
	})
}

var (
	sentenceEnd = regexp.MustCompile(`[.!?;:]\s|\n`)
	denied      = regexp.MustCompile(`\b(nichts|nicht|noch|kein\w*|sobald|wenn|erst|falls|nöd|nid|nüt|not|nothing|none|once|until|when|after|before|if|yet|never)\b|n't\b`)
)

func claimed(lower string, phrases []string) bool {
	for _, s := range sentenceEnd.Split(lower+" ", -1) {
		if !denied.MatchString(s) && slices.ContainsFunc(phrases, func(p string) bool { return strings.Contains(s, fold(p)) }) {
			return true
		}
	}
	return false
}
