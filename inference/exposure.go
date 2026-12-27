package inference

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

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
	case "mcp_result", "search_home", "search_workspace", "read_worker", "inspect_records", "memory_search", "memory_read":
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
	seen, said := tokens(read.String()), tokens(owner)
	related := s.exposed == ""
	for _, brief := range briefs {
		words := tokens(brief)
		for i, w := range words {
			// An amount or number of some length identifies something.
			if w.number() && contains(seen, words[i:i+1]) && !contains(said, words[i:i+1]) {
				return true
			}
			// Two capitalized words in a row are often a name.
			if i+2 <= len(words) && w.capital && words[i+1].capital && containsName(seen, words[i:i+2]) && !contains(said, words[i:i+2]) {
				return true
			}
			// Four words in a row are a quotation.
			if i+4 <= len(words) && contains(seen, words[i:i+4]) && !contains(said, words[i:i+4]) {
				return true
			}
		}
		related = related || agenttools.SharesWord(brief, owner)
	}
	return !related
}

type token struct {
	text    string
	capital bool
}

// number skips years and small counts, which appear everywhere.
func (t token) number() bool {
	digits := strings.TrimLeft(t.text, "0")
	if len(digits) < 3 || strings.Trim(digits, "0123456789") != "" {
		return false
	}
	return len(digits) != 4 || digits < "1900" || digits > "2100"
}

// tokens splits text into words. Separators inside a number are dropped, so
// 9,400 and 9’400 are the same.
func tokens(text string) []token {
	var out []token
	var word strings.Builder
	capital := false
	flush := func() {
		if word.Len() > 0 {
			out = append(out, token{strings.ToLower(word.String()), capital})
			word.Reset()
		}
	}
	var last rune
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if word.Len() == 0 {
				capital = unicode.IsUpper(r)
			}
			word.WriteRune(r)
		} else {
			// Invalid text is one byte wide, whatever the rune says.
			_, width := utf8.DecodeRuneInString(text[i:])
			grouped := strings.ContainsRune(",'’\u00a0\u202f", r) && unicode.IsDigit(last) && threeDigits(text[i+width:])
			if !grouped {
				flush()
			}
		}
		last = r
	}
	flush()
	return out
}

func threeDigits(s string) bool {
	n := 0
	for _, r := range s {
		if !unicode.IsDigit(r) {
			break
		}
		n++
	}
	return n == 3
}

func contains(all, run []token) bool { return find(all, run, false) }

func containsName(all, run []token) bool { return find(all, run, true) }

func find(all, run []token, name bool) bool {
	for i := 0; i+len(run) <= len(all); i++ {
		match := true
		for k, w := range run {
			if all[i+k].text != w.text || name && !all[i+k].capital {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
