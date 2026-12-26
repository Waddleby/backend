package evals

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/turn"
)

// Draft describes one real reply or update that went wrong. Build turns it
// into a case with the obvious identifiers removed. It never calls a model.
type Draft struct {
	ID, Purpose string
	// Main is false for a topic conversation.
	Main bool
	// Now is the RFC 3339 time of the original turn.
	Now             string
	Input, Observed string
	Context         []turn.ContextHit
	// Reply is the answer the owner would have wanted.
	Reply             string
	Contains, Exclude []string
	// Decision is the wanted outcome for an update instead of a reply.
	Decision string
	Replace  map[string]string
}

// DraftCase is a loadable case and what the owner should still look at.
type DraftCase struct {
	JSON []byte
	// Names are capitalized words that stayed in the text.
	Names []string
	// Lenient reports that the original reply would pass this case.
	Lenient bool
}

func (d Draft) Build(ctx context.Context) (DraftCase, error) {
	var out DraftCase
	if d.Purpose == "" || strings.TrimSpace(d.Input) == "" {
		return out, errors.New("a case needs a purpose and an input")
	}
	hide := redactor{own: d.Replace, seen: map[string]string{}}
	c := scenario{ID: d.ID, Purpose: hide.text(d.Purpose)}
	c.Want.Proposals = []map[string]any{}
	if d.Decision != "" {
		if !slices.Contains([]string{"silent", "background", "notify"}, d.Decision) {
			return out, errors.New("choose silent, background or notify")
		}
		c.Mode = "route"
		owner, err := json.Marshal(map[string]any{"items": []any{map[string]any{"id": "update", "text": hide.text(d.Input)}},
			"initiative": "Balanced", "localTime": d.Now, "quietHours": false}, json.Deterministic(true))
		if err != nil {
			return out, err
		}
		c.Owner = string(owner)
		want := map[string]any{"decisions": []any{map[string]any{"id": "update", "decision": d.Decision}}}
		c.Want.Reply = want
		reply, err := json.Marshal(want, json.Deterministic(true))
		if err != nil {
			return out, err
		}
		c.Replay.Reply = string(reply)
	} else {
		if strings.TrimSpace(d.Reply) == "" || len(d.Contains)+len(d.Exclude) == 0 {
			return out, errors.New("give the reply you wanted and at least one text it must contain or leave out")
		}
		c.Mode, c.Owner = "topic", hide.text(d.Input)
		current := "Topic"
		if d.Main {
			c.Mode, current = "main", "Main Chat"
		}
		workspace, err := json.Marshal(map[string]string{"currentTopic": current, "initiative": "Balanced", "now": d.Now}, json.Deterministic(true))
		if err != nil {
			return out, err
		}
		c.Workspace = workspace
		for i, hit := range d.Context {
			// People and topics have their own lookups and more private text.
			if hit.Kind == "people" || hit.Kind == "topics" || !turn.ContextSource(hit.Kind, d.Main) {
				continue
			}
			c.Context = append(c.Context, turn.ContextHit{Ref: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Kind: hit.Kind, Date: hit.Date,
				Title: hide.text(hit.Title), Status: hit.Status, Excerpt: hide.text(hit.Excerpt)})
		}
		c.Replay.Reply = hide.text(d.Reply)
		for _, s := range d.Contains {
			c.Want.Contains = append(c.Want.Contains, hide.text(s))
		}
		for _, s := range d.Exclude {
			c.Want.Exclude = append(c.Want.Exclude, hide.text(s))
		}
		if d.Observed != "" {
			seen := strings.ToLower(hide.text(d.Observed))
			missing := func(s string) bool { return !strings.Contains(seen, strings.ToLower(s)) }
			out.Lenient = !slices.ContainsFunc(c.Want.Contains, missing) && !slices.ContainsFunc(c.Want.Exclude, func(s string) bool { return !missing(s) })
		}
	}
	// The wanted answer must pass its own case before anyone runs it live.
	if err := c.validate(); err != nil {
		return out, err
	}
	item, err := Config{}.evaluate(ctx, c, 1)
	if err != nil {
		return out, err
	}
	if len(item.Failures) > 0 {
		return out, fmt.Errorf("the wanted reply fails its own case: %s", strings.Join(item.Failures, ", "))
	}
	out.JSON, err = json.Marshal(c, json.Deterministic(true), jsontext.WithIndent("  "))
	out.JSON = append(out.JSON, '\n')
	out.Names = names(c, d.Replace)
	return out, err
}

type redactor struct {
	own  map[string]string
	seen map[string]string
}

var (
	webAddress  = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"')\]]+`)
	mailAddress = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	// Phone, account and booking numbers. Dates and times are kept.
	longNumber = regexp.MustCompile(`\+?\d[\d ()/.\-]{5,}\d`)
	calendar   = regexp.MustCompile(`^(?:\d{4}-\d{2}-\d{2}|\d{1,2}[./]\d{1,2}[./]\d{2,4}|\d{1,2}[./]\d{1,2}[./]?\s*[-/]\s*\d{1,2}[./]\d{1,2}[./]?(?:\d{2,4})?)(?:[ T]\d{1,2}[:.]?\d{0,2})?$`)
	bookingID  = regexp.MustCompile(`\b(?:[A-Z]{2}\d{2}(?: ?[A-Z0-9]{4}){3,}|[A-Z0-9]*(?:[A-Z]\d|\d[A-Z])[A-Z0-9]{4,})\b`)
)

func (r *redactor) text(s string) string {
	// Longer names first, so that a full name wins over its first name.
	own := make([]string, 0, len(r.own))
	for name := range r.own {
		own = append(own, name)
	}
	slices.SortFunc(own, func(a, b string) int { return len(b) - len(a) })
	for _, name := range own {
		s = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(name)).ReplaceAllLiteralString(s, r.own[name])
	}
	s = webAddress.ReplaceAllStringFunc(s, func(v string) string { return r.label(v, "https://example.org/%d") })
	s = mailAddress.ReplaceAllStringFunc(s, func(v string) string {
		if strings.HasSuffix(strings.ToLower(v), "@example.org") {
			return v
		}
		return r.label(v, "person%d@example.org")
	})
	s = bookingID.ReplaceAllStringFunc(s, func(v string) string { return r.label(v, "REF-%d") })
	return longNumber.ReplaceAllStringFunc(s, func(v string) string {
		if calendar.MatchString(strings.TrimSpace(v)) {
			return v
		}
		return r.label(v, "NUMBER-%d")
	})
}

// The same value always gets the same stand-in, so that references still match.
func (r *redactor) label(value, format string) string {
	key := strings.ToLower(value)
	if r.seen[key] == "" {
		r.seen[key] = fmt.Sprintf(format, len(r.seen)+1)
	}
	return r.seen[key]
}

// names lists words that look like names. Only the owner can tell.
func names(c scenario, replaced map[string]string) []string {
	text := c.Purpose + "\n" + c.Replay.Reply + "\n" + strings.Join(c.Want.Contains, "\n")
	if c.Mode != "route" {
		text += "\n" + c.Owner
	} else if _, body, ok := strings.Cut(c.Owner, `"text":`); ok {
		text = body
	}
	for _, hit := range c.Context {
		text += "\n" + hit.Title + "\n" + hit.Excerpt
	}
	var found []string
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return !unicode.IsLetter(r) && r != '\'' && r != '’' }) {
		first, _ := utf8.DecodeRuneInString(word)
		if !unicode.IsUpper(first) || utf8.RuneCountInString(word) < 3 || word == "REF" || word == "NUMBER" || slices.Contains(found, word) {
			continue
		}
		stand := false
		for _, v := range replaced {
			stand = stand || strings.Contains(v, word)
		}
		if !stand {
			found = append(found, word)
		}
	}
	slices.Sort(found)
	return found
}
