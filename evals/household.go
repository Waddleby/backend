package evals

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/gateway"
	"waddleby.local/waddleby/turn"
)

// household is one made-up owner whose calendar, mail, contacts and home sit
// behind the gateway's real tool definitions. Nothing connects anywhere.
type household struct {
	Events []householdEvent   `json:"events,omitempty"`
	Mail   []householdMail    `json:"mail,omitempty"`
	People []householdContact `json:"people,omitempty"`
	// Controls maps each controllable device to the actions it offers.
	Controls map[string][]string `json:"controls,omitempty"`
	// Fail makes one tool answer with a gateway failure such as "timeout".
	Fail map[string]string `json:"fail,omitempty"`
	// Reviews are requests from earlier in the call.
	Reviews []householdReview `json:"reviews,omitempty"`
}
type householdEvent struct {
	ID          string   `json:"id"`
	Summary     string   `json:"summary"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Location    string   `json:"location,omitempty"`
	Description string   `json:"description,omitempty"`
	Organizer   string   `json:"organizer,omitempty"`
	Guests      []string `json:"guests,omitempty"`
}
type householdMail struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to,omitempty"`
	Subject string `json:"subject"`
	Date    string `json:"date"`
	Body    string `json:"body"`
}
type householdContact struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Org   string `json:"organization,omitempty"`
}
type householdReview struct {
	ID    string `json:"reviewId"`
	Tool  string `json:"tool"`
	State string `json:"state"`
	Title string `json:"title"`
	About string `json:"about"`
}

const (
	calAccount  = "google_0123456789abcdef.calendar"
	mailAccount = "google_0123456789abcdef.gmail"
	peopleAcct  = "google_0123456789abcdef.contacts"
)

var householdReads = map[string]bool{"get_event": true, "suggest_time": true, "get_thread": true, "get_message": true, "list_drafts": true, "get_draft": true, "list_filters": true}

func householdTools(service string) []gateway.ToolWords {
	var out []gateway.ToolWords
	for _, t := range gateway.Words(service) {
		if t.Blocked || strings.HasPrefix(t.Name, "search_other") || strings.HasPrefix(t.Name, "search_directory") {
			continue
		}
		t.Read = t.Read || householdReads[t.Name]
		out = append(out, t)
	}
	return out
}

func householdTime(raw string, zone *time.Location) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
		if at, err := time.ParseInLocation(layout, raw, zone); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// connect replaces the lookup of the home with a filtering one and adds the
// connected accounts to the turn.
func (f *household) connect(c scenario, r *turn.Request, requests *[]homeAction) error {
	now, err := time.Parse(time.RFC3339, c.At)
	if err != nil || !r.Interactive || r.Invoke != nil {
		return fmt.Errorf("apps need a chat, a time and no other connected tools")
	}
	r.AsOf = now
	zone, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		return err
	}
	devices := c.Pages["homeassistant"]
	if inner := r.Lookup; inner != nil && len(devices) > 0 {
		r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			if q.Source != "" && q.Source != "homeassistant" {
				return inner(q)
			}
			var found []turn.SnapshotItem
			for _, d := range devices {
				text := strings.ToLower(strings.NewReplacer("_", " ", ".", " ").Replace(d.ID) + " " + d.ID + " " + strings.Join(d.Names, " ") + " " + d.DeviceClass + " " + d.State)
				hit := strings.TrimSpace(q.Query) == ""
				for option := range strings.SplitSeq(strings.ToLower(q.Query), "|") {
					words := strings.Fields(option)
					hit = hit || len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) })
				}
				if hit {
					found = append(found, d)
				}
			}
			return turn.SnapshotPage{Entities: found[min(q.Offset, len(found)):], Total: len(found)}, nil
		}
	}
	reviews := slices.Clone(f.Reviews)
	encode := func(v any) (string, error) {
		data, err := json.Marshal(v, json.Deterministic(true))
		return string(data), err
	}
	var lock sync.Mutex
	pending := func(tool, about string, args map[string]any) (string, error) {
		*requests = append(*requests, homeAction{Action: tool, Data: args})
		id := fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", len(*requests))
		reviews = append(reviews, householdReview{id, tool, "pending", tool, about})
		return encode(map[string]string{"state": "pending", "reviewId": id, "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
	}
	r.MCP = true
	r.Invoke = func(q turn.ToolQuery) (string, error) {
		lock.Lock()
		defer lock.Unlock()
		services := []struct{ id, service, name string }{{calAccount, "calendar", "Personal"}, {mailAccount, "gmail", "Personal"}, {peopleAcct, "contacts", "Personal"}}
		if q.Action == "list_mcp_tools" {
			var out []turn.ToolAccount
			for _, s := range services {
				a := turn.ToolAccount{ID: s.id, Service: s.service, Name: s.name, Principal: "google_0123456789abcdef"}
				for _, t := range householdTools(s.service) {
					if t.Read {
						a.Read = append(a.Read, t.Name)
					} else {
						a.Review = append(a.Review, t.Name)
					}
				}
				out = append(out, a)
			}
			if len(devices) > 0 {
				out = append(out, turn.ToolAccount{ID: homeRoute, Service: "homeassistant", Name: "Home", Read: []string{agenttools.HomeHistory}, Review: []string{agenttools.HomeControl}})
			}
			return encode(out)
		}
		if q.Action == "mcp_result" || q.Action == turn.Withdraw {
			if q.Action == "mcp_result" && q.Tool == "" {
				return encode(append([]householdReview{}, reviews...))
			}
			i := slices.IndexFunc(reviews, func(v householdReview) bool { return v.ID == q.Tool })
			if i < 0 {
				return "", turn.GatewayFailure("policy")
			}
			if q.Action == turn.Withdraw && reviews[i].State == "pending" {
				reviews[i].State = "withdrawn"
				*requests = append(*requests, homeAction{Action: q.Action, Data: map[string]any{"id": q.Tool}})
			}
			return encode(reviews[i])
		}
		if q.Account == homeRoute && len(devices) > 0 {
			i := slices.IndexFunc(agenttools.HomeTools, func(t agenttools.HomeTool) bool { return t.Name == q.Tool && t.Feature == "" })
			if i < 0 {
				return "", turn.GatewayFailure("policy")
			}
			if q.Action == "inspect_mcp_tool" {
				return encode(describe(agenttools.HomeTools[i]))
			}
			if kind := f.Fail[q.Tool]; kind != "" {
				return encode(agenttools.HomeRefusal(fmt.Errorf("unreachable")))
			}
			if q.Tool == agenttools.HomeHistory {
				return encode(map[string]string{"note": "Home Assistant has no record for this device in this period."})
			}
			a, data, err := agenttools.ParseHomeAction(q.Arguments, func(id string) bool { return f.Controls[id] != nil })
			if err == nil && !slices.Contains(f.Controls[a.Device], a.Action) {
				err = agenttools.ErrHomeRequest
			}
			if err != nil {
				*requests = append(*requests, homeAction{Action: "refused_control_device", Data: map[string]any{"device": a.Device, "action": a.Action}})
				return encode(agenttools.HomeRefusal(err))
			}
			args := map[string]any{"device": a.Device, "action": a.Action}
			maps.Copy(args, data)
			return pending(q.Tool, a.Device+" "+a.Action, args)
		}
		i := slices.IndexFunc(services, func(s struct{ id, service, name string }) bool { return s.id == q.Account })
		if i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		tools := householdTools(services[i].service)
		t := slices.IndexFunc(tools, func(t gateway.ToolWords) bool { return t.Name == q.Tool })
		if t < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			mode := "ask"
			if tools[t].Read {
				mode = "allow"
			}
			return encode(map[string]any{"name": q.Tool, "description": tools[t].Description, "read": tools[t].Read, "mode": mode, "schema": jsontext.Value(tools[t].Schema)})
		}
		var in map[string]any
		if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &in) != nil || in == nil {
			return "", turn.GatewayFailure("arguments")
		}
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		_ = json.Unmarshal(tools[t].Schema, &schema)
		for key := range in {
			if schema.Properties[key] == nil {
				return "", turn.GatewayFailure("arguments")
			}
		}
		for _, key := range schema.Required {
			if in[key] == nil {
				return "", turn.GatewayFailure("arguments")
			}
		}
		if kind := f.Fail[q.Tool]; kind != "" {
			return "", turn.GatewayFailure(kind)
		}
		str := func(key string) string { v, _ := in[key].(string); return v }
		if name := str("timeZone"); name != "" {
			loc, err := time.LoadLocation(name)
			if err != nil {
				return "", turn.GatewayFailure("arguments")
			}
			zone = loc
		}
		for _, key := range []string{"startTime", "endTime"} {
			if raw := str(key); raw != "" {
				at, ok := householdTime(raw, zone)
				if !ok {
					return "", turn.GatewayFailure("arguments")
				}
				if !tools[t].Read {
					in[key] = at.UTC().Format(time.RFC3339)
				}
			}
		}
		if !tools[t].Read {
			if id := str("eventId"); id != "" && !slices.ContainsFunc(f.Events, func(e householdEvent) bool { return e.ID == id }) {
				return "", turn.GatewayFailure("arguments")
			}
			if to := str("to"); to != "" && !strings.Contains(to, "@") {
				return "", turn.GatewayFailure("arguments")
			}
			return pending(q.Tool, cmp.Or(str("summary"), str("subject"), str("eventId")), in)
		}
		return f.read(q.Tool, str, zone, now, encode)
	}
	return nil
}

func (f *household) read(tool string, str func(string) string, zone *time.Location, now time.Time, encode func(any) (string, error)) (string, error) {
	show := func(e householdEvent, full bool) map[string]any {
		key := "dateTime"
		if len(e.Start) == len(time.DateOnly) {
			key = "date"
		}
		v := map[string]any{"id": e.ID, "summary": e.Summary, "status": "confirmed", "start": map[string]string{key: e.Start}, "end": map[string]string{key: e.End}}
		if e.Location != "" {
			v["location"] = e.Location
		}
		if full {
			v["description"], v["organizer"] = e.Description, map[string]string{"email": e.Organizer}
			var guests []map[string]string
			for _, g := range e.Guests {
				guests = append(guests, map[string]string{"email": g})
			}
			v["attendees"] = guests
		}
		return v
	}
	switch tool {
	case "list_calendars":
		return encode(map[string]any{"items": []map[string]any{{"id": "primary", "summary": "Personal", "primary": true, "accessRole": "owner"}}})
	case "list_events", "search_events":
		from, hasFrom := householdTime(str("startTime"), zone)
		to, hasTo := householdTime(str("endTime"), zone)
		if tool == "list_events" {
			if !hasFrom {
				from, hasFrom = now, true
			}
			if !hasTo {
				to, hasTo = from.Add(48*time.Hour), true
			}
		}
		items := []map[string]any{}
		for _, e := range f.Events {
			start, _ := householdTime(e.Start, zone)
			end, _ := householdTime(e.End, zone)
			if hasFrom && !end.After(from) || hasTo && !start.Before(to) {
				continue
			}
			if tool == "search_events" && !matchWords(str("query"), e.Summary+" "+e.Description+" "+e.Location+" "+strings.Join(e.Guests, " ")+" "+e.Organizer) {
				continue
			}
			items = append(items, show(e, false))
		}
		text, err := encode(map[string]any{"items": items, "timeZone": zone.String()})
		if err == nil && len(items) > 0 {
			text += "\nView: card-1"
		}
		return text, err
	case "get_event":
		for _, e := range f.Events {
			if e.ID == str("eventId") {
				return encode(show(e, true))
			}
		}
	case "suggest_time":
		return "", turn.GatewayFailure("denied")
	case "search_contacts":
		found := []householdContact{}
		for _, p := range f.People {
			if matchWords(str("query"), p.Name+" "+p.Email) {
				found = append(found, p)
			}
		}
		return encode(map[string]any{"contacts": found})
	case "get_contact":
		for _, p := range f.People {
			if p.ID == str("contactId") {
				return encode(p)
			}
		}
	case "list_labels":
		return encode(map[string]any{"labels": []map[string]string{{"id": "INBOX", "name": "INBOX"}}})
	case "list_drafts":
		return encode(map[string]any{"drafts": []any{}})
	case "list_filters":
		return encode(map[string]any{"filter": []any{}})
	case "search_threads":
		rows := []map[string]string{}
		for _, m := range slices.Backward(f.Mail) {
			if matchMail(str("query"), m) && len(rows) < 10 {
				rows = append(rows, map[string]string{"id": m.ID, "threadId": m.ID, "from": m.From, "subject": m.Subject, "date": m.Date})
			}
		}
		return encode(map[string]any{"threads": rows, "nextPageToken": ""})
	case "get_thread", "get_message":
		for _, m := range f.Mail {
			if m.ID == cmp.Or(str("threadId"), str("messageId")) {
				row := map[string]string{"id": m.ID, "threadId": m.ID, "from": m.From, "to": cmp.Or(m.To, "livia.brunner@mail.example"), "subject": m.Subject, "date": m.Date, "text": m.Body}
				if tool == "get_message" {
					return encode(row)
				}
				return encode(map[string]any{"messages": []map[string]string{row}})
			}
		}
	}
	return "", turn.GatewayFailure("arguments")
}

func foldWords(s string) string {
	s = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "é", "e", "ß", "ss").Replace(strings.ToLower(s))
	return " " + strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// matchWords wants every word at the start of a word, as Google does.
func matchWords(query, text string) bool {
	text = foldWords(text)
	for w := range strings.FieldsSeq(foldWords(query)) {
		if !strings.Contains(text, " "+w) {
			return false
		}
	}
	return true
}

// matchMail supports what a model uses: words, quotes, OR, groups, negation,
// from, to, subject. Dates and folders always match because all mail is recent.
func matchMail(query string, m householdMail) bool {
	query = strings.NewReplacer("(", " ( ", ")", " ) ", "{", " { ", "}", " } ").Replace(query)
	var tokens []string
	var quoted bool
	var b strings.Builder
	for _, r := range query + " " {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ' ' && !quoted:
			if b.Len() > 0 {
				tokens = append(tokens, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	all := m.From + " " + m.Subject + " " + m.Body
	pos := 0
	var group func(closer string, any bool) bool
	atom := func() bool {
		tok := tokens[pos]
		pos++
		neg := strings.HasPrefix(tok, "-")
		tok = strings.TrimPrefix(tok, "-")
		var ok bool
		key, value, op := strings.Cut(tok, ":")
		switch {
		case tok == "(":
			ok = group(")", false)
		case tok == "{":
			ok = group("}", true)
		case op:
			if value == "" && pos < len(tokens) && (tokens[pos] == "(" || tokens[pos] == "{") {
				closer := map[string]string{"(": ")", "{": "}"}[tokens[pos]]
				pos++
				for pos < len(tokens) && tokens[pos] != closer {
					word := tokens[pos]
					pos++
					if word != "OR" && matchMail(key+":"+word, m) {
						ok = true
					}
				}
				pos++
				break
			}
			switch strings.ToLower(key) {
			case "from":
				ok = matchWords(value, m.From)
			case "to":
				ok = matchWords(value, cmp.Or(m.To, "livia.brunner@mail.example")) || value == "me"
			case "subject":
				ok = matchWords(value, m.Subject)
			case "in", "is", "label", "category":
				ok = !slices.Contains([]string{"sent", "drafts", "draft", "spam", "trash", "starred"}, strings.ToLower(value)) || neg
				if neg {
					ok = false
				}
			case "has":
				ok = false
			default:
				ok = true
			}
		default:
			ok = matchWords(tok, all)
		}
		return ok != neg
	}
	group = func(closer string, any bool) bool {
		result, seen := !any, false
		for pos < len(tokens) && tokens[pos] != closer {
			if tokens[pos] == "OR" || tokens[pos] == "AND" {
				pos++
				continue
			}
			v := atom()
			for pos+1 < len(tokens) && tokens[pos] == "OR" {
				pos++
				w := atom()
				v = v || w
			}
			seen = true
			if any {
				result = result || v
			} else {
				result = result && v
			}
		}
		pos++
		return result || !seen
	}
	return group("", false)
}
