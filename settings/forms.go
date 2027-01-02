package settings

import (
	"encoding/json/v2"
	"net/url"
	"slices"
	"strings"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/connector/t3code"
)

// Built-ins use the same contract as separately deployed connectors. Keep
// sensitive field classifications pinned for adapters with typed storage.
func Definition(id string) connector.Form {
	if a, ok := daily.Adapters[id]; ok {
		return a.Form
	}
	switch id {
	case "discord":
		return discord.Form()
	case "gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides", "homeassistant", "linear", "github", "notion", "slack", "t3code":
		f := connector.Form{Version: 1, Icon: id, Kind: "connector", Authorization: "direct", Fields: []connector.Field{connector.AccountLabel()}}
		switch id {
		case "gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides":
			f.Authorization = "oauth"
			switch id {
			case "gmail":
				f.Symbol = "envelope"
				f.Name, f.Description = "Gmail", "Search mail, read threads and review drafts."
				f.Fields = append(f.Fields, connector.Field{Key: "write", Type: "toggle", Label: "Manage drafts, send and organize mail"}, connector.Field{Key: "filters", Type: "toggle", Label: "Manage mail filters"})
			case "calendar":
				f.Symbol = "calendar"
				f.Name, f.Description = "Google Calendar", "Check availability, calendars and invitations."
				f.Fields = append(f.Fields, connector.Field{Key: "write", Type: "toggle", Label: "Manage events and respond to invitations"}, connector.Field{Key: "matchGuests", Type: "toggle", Label: "Recognize invited contacts", Hint: "During automatic checks, compare guest emails with confirmed Calendar links. Only matching link IDs are retained."})
			case "docs", "sheets", "slides":
				f.Name = "Google " + map[string]string{"docs": "Docs", "sheets": "Sheets", "slides": "Slides"}[id]
				f.Description = map[string]string{"docs": "Read documents, draft minutes and review text changes.", "sheets": "Analyze a range and review cell changes.", "slides": "Read presentations and build slides from an outline."}[id]
				f.Symbol = map[string]string{"docs": "doc.text", "sheets": "tablecells", "slides": "rectangle.on.rectangle.angled"}[id]
				f.Fields = append(f.Fields, connector.Field{Key: "write", Type: "toggle", Label: "Create and edit with individual approval", Hint: "Requests write access to files accessible to this Google account."})
			case "tasks":
				f.Symbol = "checklist"
				f.Name, f.Description = "Google Tasks", "Review open tasks and due dates. Automatic checks use your default list."
				f.Fields = append(f.Fields, connector.Field{Key: "write", Type: "toggle", Label: "Create, complete and reopen tasks with approval"})
			case "contacts":
				f.Symbol = "person.crop.circle"
				f.Name, f.Description = "Google Contacts", "Find people by name or email and review which accounts belong to the same person."
				f.Fields = append(f.Fields, connector.Field{Key: "otherContacts", Type: "toggle", Label: "Search Other Contacts", Hint: "Includes addresses Google saved from past interactions."}, connector.Field{Key: "directory", Type: "toggle", Label: "Search the Workspace directory", Hint: "For managed accounts where the organization allows directory access."})
			case "meet":
				f.Symbol = "video"
				f.Name, f.Description = "Google Meet", "Check transcription status and import speaker-labelled transcripts for a specific call."
			case "drive":
				f.Symbol = "externaldrive"
				f.Name, f.Description = "Google Drive", "Find files, read documents and inspect sharing."
				f.Fields = append(f.Fields, connector.Field{Key: "write", Type: "toggle", Label: "Create and manage files available to this app"})
			}
		case "github", "linear":
			f.Symbol = map[string]string{"github": "chevron.left.forwardslash.chevron.right", "linear": "checklist"}[id]
			f.Name = map[string]string{"github": "GitHub", "linear": "Linear"}[id]
			f.Description = "Official " + f.Name + " MCP server"
			f.Fields = append(f.Fields, connector.Field{Key: "token", Type: "secret", Required: true, Label: map[string]string{"github": "Personal access token", "linear": "API key"}[id], Hint: map[string]string{"github": "Automatic checks need a classic token with the notifications scope."}[id]}, connector.Field{Key: "write", Type: "toggle", Label: "Connect to the read/write endpoint", Hint: "Changes always require separate approval."})
		case "homeassistant":
			f.Symbol = "house"
			f.Name, f.Description = "Home Assistant", "As soon as you connect, Pip sees all your devices, including cameras, locks and presence. It asks before every action. You can then leave out rooms and devices or share only a few."
			f.Fields = append(f.Fields, connector.Field{Key: "url", Type: "url", Label: "Home Assistant URL", Required: true, Placeholder: "https://home.example.org", Hint: "The address you open in your browser."}, connector.Field{Key: "allowHTTP", Type: "toggle", Label: "Allow plain HTTP on a trusted private network"}, connector.Field{Key: "token", Type: "secret", Required: true, Label: "Long-lived access token", Hint: "Create it in Home Assistant under your profile, Security. A separate user without administrator rights is enough."})
		case "slack":
			f.Symbol = "number"
			f.Name, f.Description, f.Authorization = "Slack", "Pip can list conversations, read channels and threads, and check profiles and reactions. Sending always requires approval.", "oauth"
			f.Fields = append(f.Fields, connector.Field{Key: "events", Type: "toggle", Label: "Receive DMs, mentions, thread replies and reactions", Hint: "Enables background reads for this account. Pip will assess incoming messages and reactions. You can change access in Permissions."})
		case "t3code":
			f.Symbol = "terminal"
			f.Name, f.Description, f.Authorization = "T3 Code", "Pip follows the coding threads in the projects you pick and tells you when an agent needs you. It can read, never answer, approve or start anything.", "oauth"
			f.Fields = append(f.Fields, connector.Field{Key: "url", Type: "url", Label: "T3 Code address", Required: true, Placeholder: "https://your-computer.example/mcp", Hint: "In T3 Code, open Settings, Sharing & access and copy the MCP URL. Turn on T3 Connect if Waddleby runs on another computer. On the next page, choose Read only."})
		case "notion":
			f.Symbol = "book.closed"
			f.Name, f.Description, f.Authorization = "Notion", "Official Notion MCP server · Sign in to one workspace at a time", "oauth"
		}
		return f
	case "mcp":
		return connector.Form{Version: 1, Name: "MCP server", Icon: id, Kind: "mcp", Description: "Selected tools from a trusted HTTPS server", Authorization: "direct", Fields: []connector.Field{
			{Key: "name", Type: "text", Label: "Server name", Required: true, Placeholder: "library"},
			{Key: "url", Type: "url", Label: "Server URL", Required: true, Placeholder: "https://example.org/mcp"},
			{Key: "token", Type: "secret", Label: "Bearer token (optional)"},
			{Key: "tools", Type: "list", Label: "Tool allowlist", Required: true, Placeholder: "search, read_item", Hint: "Only these tools can be discovered. Re-enter the token when changing the URL or tools."},
		}}
	default:
		return connector.Form{}
	}
}

type Values map[string]any

func Public(form connector.Form, e Entry) Values {
	raw, _ := json.Marshal(e)
	var fields Values
	_ = json.Unmarshal(raw, &fields)
	out := Values{"id": e.ID, "name": e.Name}
	for _, f := range form.Fields {
		// A saved acknowledgement is evidence for that revision only.
		// Never pre-check a required risk acknowledgement on the next edit.
		if f.Type == "secret" || f.Type == "file" || form.Warning != "" && f.Type == "toggle" && f.Required {
			continue
		}
		if v, ok := e.Values[f.Key]; ok {
			out[f.Key] = v
		} else if v, ok := fields[f.Key]; ok && f.Key != "values" && f.Key != "credentials" {
			out[f.Key] = v
		}
	}
	return out
}

// Bind accepts only inputs declared in the currently deployed form. Extensions
// store secret values separately, even if a later manifest retypes a field.
func Bind(service string, form connector.Form, values Values, remove bool, previous []Entry) (Entry, error) {
	var e Entry
	id, _ := values["id"].(string)
	if _, ok := values["id"]; ok && id == "" && values["id"] != "" {
		return e, ErrInvalid
	}
	var old Entry
	if id != "" {
		i := slices.IndexFunc(previous, func(x Entry) bool { return x.ID == id })
		if i < 0 {
			return e, ErrConflict
		}
		old = previous[i]
	}
	if remove {
		if id == "" || len(values) != 1 {
			return e, ErrInvalid
		}
		return Entry{ID: id}, nil
	}
	known := !daily.Known(service) && Definition(service).Version != 0 && !slices.Contains([]string{"pending", "login"}, form.Authorization)
	typed := Values{"id": id}
	e.ID = id
	if !known {
		e.Values = Values{}
		e.Credentials = map[string]string{}
	}
	used := 0
	for _, field := range form.Fields {
		v, exists := values[field.Key]
		if exists {
			used++
		}
		if !exists && field.Type != "secret" && field.Type != "file" {
			if field.Required {
				return e, ErrInvalid
			}
			continue
		}
		switch field.Type {
		case "toggle":
			if _, ok := v.(bool); !ok {
				return e, ErrInvalid
			}
		case "number":
			if _, ok := v.(float64); !ok {
				return e, ErrInvalid
			}
		case "list":
			list, ok := v.([]any)
			if !ok || field.Required && len(list) == 0 || len(list) > 128 {
				return e, ErrInvalid
			}
			for _, item := range list {
				s, ok := item.(string)
				if !ok || strings.TrimSpace(s) == "" {
					return e, ErrInvalid
				}
			}
		default:
			s, ok := v.(string)
			if !ok && exists || len(s) > 8192 {
				return e, ErrInvalid
			}
			if field.Type == "secret" || field.Type == "file" {
				if field.Type == "secret" && strings.ContainsAny(s, "\r\n") {
					return e, ErrInvalid
				}
				if s == "" {
					if field.Key == "token" && known {
						s = old.Token
					} else {
						s = old.Credentials[field.Key]
					}
					if s != "" {
						for _, other := range form.Fields {
							if other.Type == "url" && values[other.Key] != Public(form, old)[other.Key] {
								return e, ErrInvalid
							}
						}
					}
				}
				if field.Required && strings.TrimSpace(s) == "" {
					return e, ErrInvalid
				}
				if !known {
					if s != "" {
						e.Credentials[field.Key] = s
					}
					continue
				}
				// Let File.Edit also enforce endpoint/tool binding on preserved credentials.
				if values[field.Key] == nil {
					continue
				}
			}
			if field.Required && strings.TrimSpace(s) == "" && field.Type != "secret" && field.Type != "file" {
				return e, ErrInvalid
			}
			if field.Type == "url" && s != "" {
				u, err := url.Parse(s)
				if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && (u.Scheme != "http" || values["allowHTTP"] != true && (service != "t3code" || t3code.Origin(s) == "")) {
					return e, ErrInvalid
				}
			}
			if field.Type == "select" && !slices.ContainsFunc(field.Options, func(o connector.Option) bool { return o.Value == s }) {
				return e, ErrInvalid
			}
		}
		if known {
			typed[field.Key] = v
		} else if field.Key == "name" {
			e.Name = v.(string)
		} else {
			e.Values[field.Key] = v
		}
	}
	if _, ok := values["id"]; ok {
		used++
	}
	if used != len(values) {
		return e, ErrInvalid
	}
	if known {
		raw, err := json.Marshal(typed)
		if err != nil || json.Unmarshal(raw, &e, json.RejectUnknownMembers(true)) != nil {
			return e, ErrInvalid
		}
	}
	// Retain stored context when a form no longer edits these preferences.
	if known && form.Kind == "connector" {
		e.Area = old.Area
		e.People = old.People
		e.Projects = old.Projects
	}
	return e, nil
}
