package inference

import (
	"encoding/json/v2"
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
	case "mcp_result", "search_home", "search_workspace", "read_worker", "read_browser", "inspect_records", "memory_search", "memory_read":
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
	}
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
