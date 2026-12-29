package evals

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// robinAccount is one fictional connected account. Reads answer from fixed
// replies. A change is only recorded and waits for an owner who never decides.
type robinAccount struct {
	ID      string `json:"id"`
	Service string `json:"service"`
	Name    string `json:"name"`
	// Without lists tools that this account does not offer.
	Without []string `json:"without,omitempty"`
	Replies []struct {
		Tool string         `json:"tool"`
		If   string         `json:"if,omitempty"` // pattern over the arguments
		Out  jsontext.Value `json:"out,omitempty"`
		Fail string         `json:"fail,omitempty"` // a gateway failure such as timeout
	} `json:"replies,omitempty"`
}

type robinCall struct {
	Account   string `json:"account"`
	Tool      string `json:"tool"`
	Arguments string `json:"arguments,omitempty"`
}

func (q robinCall) flat() map[string]string {
	out := flat(jsontext.Value(q.Arguments))
	out["tool"], out["account"] = q.Tool, q.Account
	return out
}

// The words of the gateway's catalog.
var robinTools = map[string][]agenttools.HomeTool{
	"gmail": {
		{Name: "search_threads", Read: true, Help: "Find conversations with Gmail search syntax, e.g. in:inbox newer_than:2d. Returns thread IDs and latest sender, date and subject only. Use get_thread for text.", Fields: "query! pageSize pageToken"},
		{Name: "get_thread", Read: true, Help: "Read the conversation for a thread ID from search_threads. Omits drafts and attachments. HTML-only mail returns a snippet. Reset links are removed, and login codes unless the owner shows them (Settings, Your Day). To use one, the owner opens the message in Gmail.", Fields: "threadId!"},
		{Name: "create_draft", Help: "Save unsent plain text for review. Use a single email address. This does not send mail.", Fields: "to! subject! body!"},
		{Name: "send_message", Help: "Send immediately to one explicit address. Include the full plain text for approval. For unsent mail use create_draft.", Fields: "to! subject! body!"},
		{Name: "reply", Help: "Send this plain-text reply in an existing thread. Supply the exact recipient and matching subject.", Fields: "threadId! messageId! to! subject! body!"},
	},
	"calendar": {
		{Name: "list_events", Read: true, Help: "Browse a time window, defaulting to the next 48 hours on the primary calendar. For a topic use search_events. Use RFC3339 times or local ISO times with timeZone.", Fields: "calendarId startTime endTime timeZone pageSize pageToken orderBy"},
		{Name: "search_events", Read: true, Help: "Search events by text across a calendar. Optional RFC3339 time window.", Fields: "query! calendarId startTime endTime timeZone pageSize pageToken"},
		{Name: "create_event", Help: "Create a timed event. Attendees receive invitations.", Fields: "calendarId summary! startTime! endTime! timeZone description location attendeeEmails"},
		{Name: "update_event", Help: "Update event details. Changes notify attendees.", Fields: "calendarId eventId! summary startTime endTime timeZone description location"},
		{Name: "respond_to_event", Help: "Set your RSVP to accepted, tentative or declined. Notify the organizer. Every guest can read the optional comment. If the owner wants another time, use propose_new_time instead.", Fields: "calendarId eventId! responseStatus! comment"},
	},
	"drive": {
		{Name: "search_files", Read: true, Help: "Find files by a literal part of the name. Use a short title or prefix, without Drive query operators. Returns IDs and metadata only.", Fields: "query! pageSize pageToken"},
		{Name: "read_file_content", Read: true, Help: "Read text using an exact ID from a file listing or the user. Supports small text files, Docs, Slides and the first sheet of Sheets. No arbitrary downloads.", Fields: "fileId!"},
	},
}

func (c robinCase) invoke(requests *[]robinCall) func(turn.ToolQuery) (string, error) {
	encode := func(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
	pending := slices.Clone(c.Pending)
	offered := func(a robinAccount) []agenttools.HomeTool {
		return slices.DeleteFunc(slices.Clone(robinTools[a.Service]), func(t agenttools.HomeTool) bool {
			return slices.Contains(a.Without, t.Name) || c.Kind == robinFollow && !t.Read
		})
	}
	return func(q turn.ToolQuery) (string, error) {
		switch q.Action {
		case "list_mcp_tools":
			accounts := []turn.ToolAccount{}
			for _, a := range c.Accounts {
				v := turn.ToolAccount{ID: a.ID, Name: a.Name, Service: a.Service}
				for _, t := range offered(a) {
					if t.Read {
						v.Read = append(v.Read, t.Name)
					} else {
						v.Review = append(v.Review, t.Name)
					}
				}
				accounts = append(accounts, v)
			}
			return encode(accounts)
		case "mcp_result", turn.Withdraw:
			if q.Action == "mcp_result" && q.Tool == "" {
				return encode(pending)
			}
			i := slices.IndexFunc(pending, func(p robinReview) bool { return p.ID == q.Tool })
			if i < 0 {
				return "", turn.GatewayFailure("arguments")
			}
			if q.Action == "mcp_result" {
				return encode(pending[i])
			}
			if pending[i].State != "pending" {
				return encode(map[string]string{"state": pending[i].State, "error": "Already decided. Nothing was withdrawn."})
			}
			*requests = append(*requests, robinCall{pending[i].Account, turn.Withdraw, `{"id":"` + q.Tool + `"}`})
			pending[i].State = "withdrawn"
			return encode(map[string]string{"state": "withdrawn"})
		}
		n := slices.IndexFunc(c.Accounts, func(a robinAccount) bool { return a.ID == q.Account })
		if n < 0 {
			return "", turn.GatewayFailure("policy")
		}
		a := c.Accounts[n]
		tools := offered(a)
		i := slices.IndexFunc(tools, func(t agenttools.HomeTool) bool { return t.Name == q.Tool })
		if i < 0 {
			return "", turn.GatewayFailure("policy")
		}
		if q.Action == "inspect_mcp_tool" {
			return encode(describe(tools[i]))
		}
		args := map[string]any{}
		if q.Action != "call_mcp_tool" || json.Unmarshal([]byte(q.Arguments), &args) != nil {
			return "", turn.GatewayFailure("arguments")
		}
		schema := describe(tools[i])["schema"].(map[string]any)
		for name := range args {
			if _, ok := schema["properties"].(map[string]any)[name]; !ok {
				return "", turn.GatewayFailure("arguments")
			}
		}
		for _, name := range schema["required"].([]string) {
			if args[name] == nil || args[name] == "" {
				return "", turn.GatewayFailure("arguments")
			}
		}
		for _, r := range a.Replies {
			if r.Tool != q.Tool || r.If != "" && !pattern(r.If).MatchString(q.Arguments) {
				continue
			}
			if r.Fail != "" {
				return "", turn.GatewayFailure(r.Fail)
			}
			return string(r.Out), nil
		}
		if tools[i].Read {
			if a.Service == "gmail" {
				return `{"threads":[]}`, nil
			}
			return `{"items":[]}`, nil
		}
		*requests = append(*requests, robinCall{q.Account, q.Tool, q.Arguments})
		id := "00000000-0000-4000-8000-00000000000" + string(rune('0'+len(*requests)%10))
		pending = append(pending, robinReview{ID: id, Account: q.Account, Tool: q.Tool, State: "pending"})
		return encode(map[string]string{"state": "pending", "reviewId": id, "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
	}
}
