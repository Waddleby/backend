package inference

import (
	"encoding/json/v2"
	"regexp"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Text from connected apps, files and saved notes can carry private details
// and instructions from strangers. A public search needs no approval, so an
// instruction in a mail could otherwise put such details into a search query.
// The server compares every brief with what this turn has read. It does not
// rely on the model to notice.
const maxExposed = 512 << 10

// expose remembers text that one tool returned.
func (s *session) expose(tool string, args []byte, result string) {
	switch tool {
	case "call_mcp_tool":
		var q turn.ToolQuery
		// A forecast says nothing about the owner.
		if json.Unmarshal(args, &q) == nil && strings.HasPrefix(q.Account, "weather") {
			return
		}
	case "mcp_result", "search_home", "search_workspace", "read_browser", "inspect_records", "memory_search", "memory_read":
	case "search_context", "read_context":
		var page struct {
			Results []turn.ContextHit `json:"results"`
		}
		if json.Unmarshal([]byte(result), &page) != nil {
			return
		}
		var b strings.Builder
		for _, hit := range page.Results {
			switch {
			case hit.Kind == "conversation" && hit.Title == "owner":
				s.stated += "\n" + hit.Excerpt
			case hit.Kind == "conversation", hit.Kind == "research", hit.Kind == "recommendations", hit.Kind == "decisions", hit.Kind == "topics":
			default:
				b.WriteString(hit.Title + "\n" + hit.Excerpt + "\n")
			}
		}
		result = b.String()
	default:
		return
	}
	if len(s.exposed) < maxExposed {
		s.exposed += "\n" + result
		if tool == "call_mcp_tool" || tool == "mcp_result" {
			s.sources = append(s.sources, source{conversations(string(args) + result), details(result)})
		}
	}
}

// source is what one connected read returned: the conversations it covers and
// the details in it that identify someone.
type source struct{ about, details []string }

var (
	conversationID = regexp.MustCompile(`(?:threadId|channel_id|channelId|eventId|fileId)[\\"]*:[\\"]*([^"\\]+)`)
	mailDetail     = regexp.MustCompile(`[\pL\pN._%+-]+@[\pL\pN.-]+\.\pL{2,}`)
	// A phone or account number. Dates, times and amounts are shorter or have
	// other separators.
	numberDetail = regexp.MustCompile(`(?:\+|\b)\d(?:[ ()/-]?\d){7,}\b`)
	streetDetail = regexp.MustCompile(`\b\p{Lu}[\pL.-]*(?:strasse|straße|str\.|gasse|weg|platz|allee) \d+[a-z]?\b|\b\d+ (?:\p{Lu}\pL+ ){1,3}(?:Street|St|Road|Rd|Avenue|Ave|Lane|Drive|Square)\b|\b(?:Rue|Avenue|Chemin|Via|Piazza) (?:\pL+ ){1,4}\d+\b`)
	webLink      = regexp.MustCompile(`https?://[^\s"\\]+`)
	isoDate      = regexp.MustCompile(`^(?:19|20)\d\d-\d\d-\d\d`)
)

func conversations(text string) []string {
	var out []string
	for _, m := range conversationID.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func details(text string) []string {
	var out []string
	// A link has its own numbers, and passing one on is ordinary.
	text = webLink.ReplaceAllString(text, " ")
	for _, m := range slices.Concat(mailDetail.FindAllString(text, -1), streetDetail.FindAllString(text, -1)) {
		out = append(out, strings.ToLower(m))
	}
	for _, m := range numberDetail.FindAllString(text, -1) {
		if isoDate.MatchString(m) {
			continue
		}
		// 079 555 01 23 and +41 79 555 01 23 are the same number.
		digits := strings.Map(func(r rune) rune {
			if r < '0' || r > '9' {
				return -1
			}
			return r
		}, m)
		out = append(out, digits[max(0, len(digits)-9):])
	}
	return out
}

// written collects the text of a request at any depth, without its recipient
// and the IDs that say where it goes.
func written(out *strings.Builder, key string, value any) {
	switch v := value.(type) {
	case string:
		if key != "to" && !strings.HasSuffix(strings.ToLower(key), "id") && !strings.HasSuffix(key, "_ts") {
			out.WriteString(v + "\n")
		}
	case []any:
		for _, x := range v {
			written(out, key, x)
		}
	case map[string]any:
		for k, x := range v {
			written(out, k, x)
		}
	}
}

// elsewhere reports whether a request repeats a detail from another
// conversation than its own. What the owner said themselves does not count,
// and neither does a recipient. The comparison is literal and covers only
// what this turn has read.
func (s *session) elsewhere(q turn.ToolQuery) bool {
	var args map[string]any
	if len(s.sources) == 0 || json.Unmarshal([]byte(q.Arguments), &args) != nil {
		return false
	}
	var text strings.Builder
	written(&text, "", args)
	about, said := conversations(q.Arguments), details(s.ownerText())
	if to, ok := args["to"].(string); ok {
		said = append(said, strings.ToLower(to))
	}
	if guests, ok := args["attendeeEmails"].([]any); ok {
		for _, g := range guests {
			if to, ok := g.(string); ok {
				said = append(said, strings.ToLower(to))
			}
		}
	}
	for _, d := range details(text.String()) {
		if slices.Contains(said, d) {
			continue
		}
		here, there := false, false
		for _, src := range s.sources {
			if slices.Contains(src.details, d) {
				own := slices.ContainsFunc(src.about, func(id string) bool { return slices.Contains(about, id) })
				here, there = here || own, there || !own
			}
		}
		if there && !here {
			return true
		}
	}
	return false
}

// ownerText is what the owner said or already keeps as a project.
func (s *session) ownerText() string {
	return strings.Join(slices.Concat([]string{s.scope.owner, s.stated, s.projects}, s.scope.prior), "\n")
}

// projectText reads the projects of the workspace summary. A search about
// their goal is what the owner set them up for.
func projectText(history []turn.Line) string {
	for _, line := range history {
		if line.Author != "workspace" {
			continue
		}
		var w struct {
			Topics []struct {
				Title string `json:"title"`
				Goal  string `json:"goal"`
			} `json:"topics"`
			Tasks []struct {
				Title string `json:"title"`
			} `json:"tasks"`
		}
		if json.Unmarshal([]byte(line.Body), &w) != nil {
			return ""
		}
		var b strings.Builder
		for _, t := range w.Topics {
			b.WriteString(t.Title + "\n" + t.Goal + "\n")
		}
		for _, t := range w.Tasks {
			b.WriteString(t.Title + "\n")
		}
		return b.String()
	}
	return ""
}

// privateBrief reports whether a public brief repeats something this turn read
// and the owner did not say, or is about something the owner never mentioned.
func (s *session) privateBrief(briefs ...string) bool {
	var read strings.Builder
	read.WriteString(s.exposed)
	// Text from the web could ask for the next search. The rest of what this
	// turn knows about the owner then stays out of it too.
	if s.browsed {
		read.WriteString("\n" + s.workspace)
	}
	for _, c := range s.scope.Connectors {
		for _, r := range c.Resources {
			read.WriteString("\n" + r.State)
		}
	}
	// App updates are in the prompt without a read. They do not count for
	// related below, or every search after one would need a shared word.
	for _, u := range s.scope.Arrived {
		read.WriteString("\n" + u.Text)
	}
	read.WriteString("\n" + strings.Join(s.scope.Reports, "\n"))
	if strings.TrimSpace(read.String()) == "" {
		return false
	}
	owner := s.ownerText()
	if agenttools.RepeatsPrivate(read.String(), owner, briefs...) {
		return true
	}
	related := s.exposed == ""
	for _, brief := range briefs {
		related = related || agenttools.SharesWord(brief, owner)
	}
	return !related
}
