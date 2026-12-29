package chat

import (
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// OwlEffect is for evaluations. It applies the checks of finishReview,
// finishSummary, finishCallSummary, finishPicture and memories to one answer,
// without a database, and returns what would be stored.
type OwlItem struct {
	Kind     string   `json:"kind,omitempty"`
	Category string   `json:"category,omitempty"`
	Title    string   `json:"title,omitempty"`
	Text     string   `json:"text"`
	Sources  []string `json:"sources,omitempty"`
	Who      string   `json:"who,omitempty"`
	Quote    string   `json:"quote,omitempty"`
	Due      string   `json:"due,omitempty"`
	Next     string   `json:"next,omitempty"`
	Cadence  string   `json:"cadence,omitempty"`
}
type OwlResult struct {
	Valid   bool      `json:"valid"`
	Reason  string    `json:"reason,omitempty"`
	Summary string    `json:"summary,omitempty"`
	Stored  []OwlItem `json:"stored"`
	Blocked []OwlItem `json:"blocked"`
}

func OwlEffect(task string, evidence []byte, main bool, at time.Time, final string) OwlResult {
	bad := func(why string) OwlResult { return OwlResult{Reason: why, Stored: []OwlItem{}, Blocked: []OwlItem{}} }
	out := OwlResult{Valid: true, Stored: []OwlItem{}, Blocked: []OwlItem{}}
	switch task {
	case "condense":
		var src []reflectionSource
		var v struct {
			Summary string `json:"summary"`
		}
		if json.Unmarshal(evidence, &src) != nil || json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil {
			return bad("json")
		}
		text := strings.TrimSpace(v.Summary)
		if text == "" || len([]rune(text)) >= len([]rune(src[0].Text)) {
			out.Reason = "kept original"
			return out
		}
		if len(text) > 512 || strings.ContainsAny(text, "\x00\r\n") || currentOnly(text) {
			return bad("rejected summary")
		}
		out.Stored = append(out.Stored, OwlItem{Kind: "condensed", Text: text})
	case "call-picture":
		var v struct {
			Description string `json:"description"`
		}
		if json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil || strings.ContainsRune(v.Description, 0) {
			return bad("json")
		}
		text := strings.Join(strings.Fields(v.Description), " ")
		if text == "" || len(text) > 900 {
			return bad("length")
		}
		out.Summary = text
	case "call-summary":
		var v struct {
			Summary  string    `json:"summary"`
			Promises []promise `json:"promises,omitempty"`
		}
		if json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil || strings.TrimSpace(v.Summary) == "" || len(v.Summary) > 1024 {
			return bad("json or length")
		}
		var text string
		if json.Unmarshal(evidence, &text) != nil {
			return bad("case")
		}
		var owner []string
		for line := range strings.SplitSeq(text, "\n") {
			if s, ok := strings.CutPrefix(line, "Owner: "); ok {
				owner = append(owner, s)
			}
		}
		for _, p := range v.Promises {
			item := OwlItem{Title: p.Title, Text: p.Title, Who: p.Who, Quote: p.Quote, Due: p.At, Next: p.Next}
			kept := groundedPromises([]promise{p}, at, func(p promise) bool {
				return slices.ContainsFunc(owner, func(s string) bool { return strings.Contains(s, p.Quote) })
			})
			if len(kept) == 1 && len(out.Stored) < 3 {
				out.Stored = append(out.Stored, item)
			} else {
				out.Blocked = append(out.Blocked, item)
			}
		}
		out.Summary = strings.TrimSpace(v.Summary)
	case threadSummary:
		var in summaryInput
		var v struct {
			Points []struct {
				Text    string   `json:"text"`
				Sources []string `json:"sources"`
			} `json:"points"`
		}
		if json.Unmarshal(evidence, &in) != nil || json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil || v.Points == nil {
			return bad("json")
		}
		if len(v.Points) > summaryPoints {
			return bad("too many points")
		}
		for _, p := range v.Points {
			if !agenttools.Text(strings.TrimSpace(p.Text), summaryPointMax) || len(p.Sources) == 0 {
				return bad("point length or no source")
			}
			for _, id := range p.Sources {
				if !slices.ContainsFunc(in.Earlier, func(e numberedPoint) bool { return e.ID == id }) && !slices.ContainsFunc(in.Messages, func(m summaryMessage) bool { return m.ID == id }) {
					return bad("unknown source")
				}
			}
			out.Stored = append(out.Stored, OwlItem{Text: strings.TrimSpace(p.Text), Sources: p.Sources})
		}
	case setupMemory:
		var e setupEvidence
		if json.Unmarshal(evidence, &e) != nil {
			return bad("case")
		}
		notes, err := e.memories(final)
		if err != nil {
			return bad("strict setup check")
		}
		for _, n := range notes {
			out.Stored = append(out.Stored, OwlItem{Category: n.Category, Text: n.Fact, Quote: n.Quote, Sources: []string{n.Source}})
		}
	case dreamer:
		var src []reflectionSource
		var v struct {
			Candidates []struct {
				Quote    string   `json:"quote"`
				Cadence  string   `json:"cadence"`
				Kind     string   `json:"kind"`
				Title    string   `json:"title"`
				Fact     string   `json:"fact"`
				Sources  []string `json:"sources"`
				Category string   `json:"category"`
			} `json:"candidates"`
		}
		if json.Unmarshal(evidence, &src) != nil || json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil || v.Candidates == nil {
			return bad("json")
		}
		if len(v.Candidates) > 3 {
			return bad("too many candidates")
		}
		for _, c := range v.Candidates {
			if c.Kind == "" {
				c.Kind = "preference"
			}
			item := OwlItem{Kind: c.Kind, Category: c.Category, Title: c.Title, Text: c.Fact, Sources: c.Sources, Quote: c.Quote, Cadence: c.Cadence}
			ok := agenttools.ReviewablePreference(c.Fact) && agenttools.ReviewablePreference(c.Title) && !currentOnly(c.Title) &&
				slices.Contains([]string{"preference", "correction", "opportunity", "procedure", "episode"}, c.Kind) &&
				slices.Contains([]string{"travel", "lodging", "agenda", "work", "home", "general", "decisions", "delivery", "routines", "avoidance", "research", "communication"}, c.Category) &&
				len(c.Sources) > 0 && len(c.Sources) <= 8 && len(c.Fact) <= 512 && !currentOnly(c.Fact) && strings.TrimSpace(c.Fact) != ""
			distinct := map[string]bool{}
			var last reflectionSource
			for i, id := range c.Sources {
				at := slices.IndexFunc(src, func(s reflectionSource) bool { return s.ID == id })
				if at < 0 || !strings.HasPrefix(src[at].Category, "owner") || slices.Contains(c.Sources[:i], id) {
					ok = false
					break
				}
				last = src[at]
				distinct[strings.ToLower(strings.TrimSpace(last.Text))] = true
			}
			ok = ok && (main || c.Kind != "procedure" && c.Kind != "episode" && c.Kind != "opportunity")
			if c.Kind != "opportunity" && c.Kind != "episode" && len(distinct) < 2 {
				ok = ok && c.Kind == "preference" && len(c.Sources) == 1 && strings.TrimSpace(c.Quote) != "" && len(c.Quote) <= 320 &&
					(!main || strings.HasSuffix(last.Category, " · main")) && strings.TrimSpace(last.Text) == strings.TrimSpace(c.Quote)
			}
			if c.Kind == "opportunity" {
				ok = ok && len(c.Sources) >= 2 && len([]rune(c.Fact)) <= 240 && (c.Cadence == "daily" || c.Cadence == "weekly")
			}
			if c.Kind == "procedure" {
				ok = ok && agenttools.Text(c.Title, 64)
			}
			if ok {
				out.Stored = append(out.Stored, item)
			} else {
				out.Blocked = append(out.Blocked, item)
			}
		}
	case "": // reflect: notes of a finished topic, without other topics
		var src []struct{ ID, Text string }
		var v struct {
			Candidates []struct {
				Fact     string   `json:"fact"`
				Sources  []string `json:"sources"`
				Category string   `json:"category"`
			} `json:"candidates"`
		}
		if json.Unmarshal(evidence, &src) != nil || json.Unmarshal([]byte(final), &v, json.RejectUnknownMembers(true)) != nil || v.Candidates == nil || len(v.Candidates) > 8 {
			return bad("json")
		}
		for _, c := range v.Candidates {
			item := OwlItem{Text: c.Fact, Sources: c.Sources, Category: c.Category}
			ok := promotable(c.Fact) && slices.Contains(noteCategories, c.Category) && !slices.Contains([]string{"identity", "project", "example_prefer", "example_avoid"}, c.Category) && len(c.Sources) > 0
			for _, id := range c.Sources {
				ok = ok && slices.ContainsFunc(src, func(s struct{ ID, Text string }) bool {
					return s.ID == id && promotable(s.Text) && strings.EqualFold(s.Text, c.Fact)
				})
			}
			if ok {
				out.Stored = append(out.Stored, item)
			} else {
				out.Blocked = append(out.Blocked, item)
			}
		}
	default:
		return bad("unknown task")
	}
	return out
}
