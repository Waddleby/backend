package inference

import (
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/turn"
)

type fields = map[string]string

func (s *session) step(kind, name string, started time.Time, failed bool, input, output fields) {
	if s.started.IsZero() || len(s.steps) >= 128 {
		return
	}
	now := time.Now()
	if started.IsZero() {
		started = now
	}
	s.steps = append(s.steps, turn.Step{Kind: kind, Name: name, StartMS: max(0, started.Sub(s.started).Milliseconds()), DurationMS: now.Sub(started).Milliseconds(), Failed: failed, Input: input, Output: output})
}

// Project a few display fields. Never serialize prompts, tool envelopes, file
// contents, connector responses or saved note bodies into the attempt record.
var traceRef = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var sensitiveField = regexp.MustCompile("(?i)authorization|bearer|password|passphrase|secret|api[ _-]?key|token|cookie|private key|://|@|[a-z0-9_+/=-]{40,}|[0-9]{9,}")

func displayValue(value string) string {
	if len(value) > 180 || sensitiveField.MatchString(value) || strings.ContainsAny(value, "\r\n\t\x00") {
		return "Hidden"
	}
	return value
}

func stepInput(tool string, raw []byte) fields {
	var arg object
	if tool == "unrecognized_tool" || json.Unmarshal(raw, &arg) != nil {
		return nil
	}
	if tool == "list_mcp_tools" || tool == "inspect_mcp_tool" || tool == "call_mcp_tool" {
		return traceMCPInput(arg)
	}
	input := fields{}
	for _, key := range []string{"scope", "category", "kind", "section", "background", "cadence", "offset", "status", "operation", "integration"} {
		if value, ok := arg[key]; ok {
			switch v := value.(type) {
			case string:
				input[key] = displayValue(v)
			case float64:
				input[key] = fmt.Sprint(v)
			}
		}
	}
	switch tool {
	case "look_up":
		if q, ok := arg["question"].(string); ok {
			input["query"] = displayValue(q)
		}
	case "memory_search", "search_context", "inspect_records", "read_today":
		if q, ok := arg["query"].(string); ok && (tool != "search_context" || arg["kind"] != "people") {
			input["query"] = displayValue(q)
		}
	case "memory_read", "read_context":
		if ref, ok := arg["ref"].(string); ok && traceRef.MatchString(ref) {
			input["ref"] = ref
		}
	case "read_skill", "consult_topic":
		if name, ok := arg["name"].(string); ok {
			input["name"] = displayValue(name)
		}
	case "create_topic", "create_task", "start_worker", "use_browser":
		if title, ok := arg["title"].(string); ok {
			input["title"] = displayValue(title)
		}
	}
	if len(input) < len(arg) {
		input["hidden fields"] = strconv.Itoa(len(arg) - len(input))
	}
	if len(arg) == 0 {
		input["arguments"] = "None"
	}
	return input
}

func stepResult(tool, result string, failed, proposed bool) fields {
	if failed {
		output := fields{"status": "Rejected"}
		// The tool protocol uses fixed validation guidance on rejection.
		if result != "" {
			output["reason"] = displayValue(result)
		}
		return output
	}
	if proposed {
		return fields{"status": "Proposal accepted"}
	}
	output := fields{"status": "Succeeded"}
	switch tool {
	case "list_mcp_tools", "call_mcp_tool", "inspect_mcp_tool":
		traceMCPOutput(tool, result, output)
		output["response bytes"] = strconv.Itoa(len(result))
	case "memory_search", "memory_read":
		var page turn.MemoryPage
		if json.Unmarshal([]byte(result), &page) == nil && page.Status != "" {
			output["status"] = page.Status
			output["matches"] = strconv.Itoa(len(page.Items))
			for i, item := range page.Items {
				if tool == "memory_read" {
					delete(output, "matches")
					output["scope"] = item.Scope
					output["category"] = item.Category
					output["revision"] = strconv.FormatInt(item.Revision, 10)
				} else {
					match := fmt.Sprintf("%s · %s · revision %d", item.Scope, item.Category, item.Revision)
					if item.Body != "" && traceRef.MatchString(item.Ref) {
						match += turn.NoteMark + item.Ref
					}
					output[fmt.Sprintf("match %d", i+1)] = match
				}
			}
			if page.Next > 0 {
				output["next offset"] = strconv.Itoa(page.Next)
			}
		}
	default:
		// Result envelopes vary by tool. Project counts, never arbitrary values.
		var page object
		if json.Unmarshal([]byte(result), &page) == nil {
			for _, key := range []string{"entities", "results", "items", "total", "next"} {
				switch v := page[key].(type) {
				case []any:
					output[key] = strconv.Itoa(len(v))
				case float64:
					output[key] = fmt.Sprint(v)
				}
			}
		}
		output["response bytes"] = strconv.Itoa(len(result))
	}
	return output
}

// Only project structured public parameters and bounded result metadata.
// Never persist arbitrary request objects, credentials, content or headers.
func compactFields(v any) string {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return "Hidden"
	}
	return boundedField(string(data))
}
func boundedField(text string) string {
	if len(text) <= 256 {
		return text
	}
	n := 253
	for !utf8.ValidString(text[:n]) {
		n--
	}
	return text[:n] + "…"
}

func traceMCPInput(arg object) fields {
	out := fields{}
	for _, k := range []string{"account", "tool"} {
		if v, ok := arg[k].(string); ok {
			out[k] = displayValue(v)
		}
	}
	if raw, ok := arg["arguments"].(string); ok {
		var params object
		if json.Unmarshal([]byte(raw), &params) != nil || params == nil {
			out["arguments"] = "Invalid object"
			return out
		}
		selected := object{}
		for name, value := range params {
			switch name {
			case "query", "q", "fullText", "startTime", "endTime", "timeMin", "timeMax", "timeZone", "orderBy", "since", "until", "before", "after", "page", "pageSize", "limit", "maxResults", "perPage", "status", "state", "type", "filter", "excludeContentSnippets", "includeArchived", "assignee", "sort", "direction", "owner", "repo", "number", "issue_number", "pullNumber", "id", "fileId", "calendarId", "eventId", "threadId", "messageId":
				switch v := value.(type) {
				case bool, float64:
					selected[name] = v
				case string:
					selected[name] = displayValue(v)
				}
			}
		}
		out["arguments"] = compactFields(selected)
		if len(selected) < len(params) {
			out["hidden fields"] = strconv.Itoa(len(params) - len(selected))
		}
	}
	if len(out) == 0 {
		out["arguments"] = "None"
	}
	return out
}

func traceMCPOutput(tool, result string, out fields) {
	if tool == "list_mcp_tools" {
		var accounts []turn.ToolAccount
		if json.Unmarshal([]byte(result), &accounts) == nil {
			out["accounts"] = strconv.Itoa(len(accounts))
			for i, a := range accounts[:min(8, len(accounts))] {
				names := []string{}
				for _, name := range a.Read {
					names = append(names, displayValue(name))
				}
				out[fmt.Sprintf("match %d", i+1)] = boundedField(displayValue(a.Name) + " · " + displayValue(a.ID) + " · " + strings.Join(names, ", "))
			}
		}
		return
	}
	var data object
	if json.Unmarshal([]byte(result), &data) != nil {
		return
	}
	if tool == "inspect_mcp_tool" {
		for _, key := range []string{"name", "mode", "description"} {
			if value, ok := data[key].(string); ok {
				out[key] = displayValue(value)
			}
		}
		if v, ok := data["read"].(bool); ok {
			out["read only"] = strconv.FormatBool(v)
		}
		schema, _ := data["schema"].(object)
		props, _ := schema["properties"].(object)
		var names []string
		for key, value := range props {
			prop, _ := value.(object)
			name := displayValue(key)
			if typ, ok := prop["type"].(string); ok {
				name += " (" + displayValue(typ) + ")"
			}
			names = append(names, name)
		}
		slices.Sort(names)
		out["parameters"] = boundedField(strings.Join(names, ", "))
		var required []string
		if keys, ok := schema["required"].([]any); ok {
			for _, k := range keys {
				if name, ok := k.(string); ok {
					required = append(required, displayValue(name))
				}
			}
		}
		if len(required) > 0 {
			out["required"] = boundedField(strings.Join(required, ", "))
		} else {
			out["required"] = "None"
		}
		return
	}
	for _, key := range []string{"events", "threads", "messages", "files", "issues", "results", "items", "labels", "calendars", "notifications", "data"} {
		if rows, ok := data[key].([]any); ok {
			out["results"] = fmt.Sprintf("%d %s", len(rows), key)
			for i, row := range rows[:min(len(rows), 5)] {
				if r, ok := row.(object); ok {
					if selected := traceResultFields(r); len(selected) > 0 {
						out[fmt.Sprintf("match %d", i+1)] = compactFields(selected)
					}
				}
			}
			break
		}
	}
	if selected := traceResultFields(data); len(selected) > 0 {
		out["result"] = compactFields(selected)
	}
	if data["nextPageToken"] != nil || data["nextCursor"] != nil {
		out["next"] = "Available"
	}
}
func traceResultFields(data object) object {
	out := object{}
	for _, key := range []string{"id", "name", "title", "summary", "subject", "state", "status", "type", "modifiedTime", "updatedAt", "timeZone", "accessRole", "error"} {
		if value, ok := data[key].(string); ok {
			out[key] = displayValue(value)
		}
	}
	for _, key := range []string{"start", "end"} {
		if date, ok := data[key].(object); ok {
			for _, k := range []string{"date", "dateTime"} {
				if v, ok := date[k].(string); ok {
					out[key] = displayValue(v)
				}
			}
		}
	}
	return out
}
