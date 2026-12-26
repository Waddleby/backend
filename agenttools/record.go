package agenttools

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FileTool is checked both when presenting tools and when committing their
// results. Data in the attachment cannot start public research or a write.
func FileTool(name string) bool {
	switch name {
	case "capture_record", "link_topic", "ask_feedback", "save_document":
		return true
	}
	return false
}

// Record is a reading of one real-world event. Kind and fields are open
// vocabulary. Only the small set of typed facts can affect project state.
// Money is cumulative for the same reference, never a payment instruction.
type Record struct {
	PriceSource string       `json:"priceSource,omitempty"`
	Milestone   string       `json:"milestone,omitempty"`
	Kind        string       `json:"kind"`
	Title       string       `json:"title"`
	State       string       `json:"state"`
	Reference   string       `json:"reference,omitempty"`
	Start       string       `json:"start,omitempty"`
	End         string       `json:"end,omitempty"`
	Currency    string       `json:"currency,omitempty"`
	Total       string       `json:"total,omitempty"`
	Paid        string       `json:"paid,omitempty"`
	Refunded    string       `json:"refunded,omitempty"`
	Deadlines   []Deadline   `json:"deadlines,omitempty"`
	Facts       []RecordFact `json:"facts,omitempty"`
	Quotes      []string     `json:"quotes"`
	Previous    string       `json:"previous,omitempty"`
	Expense     string       `json:"expense,omitempty"`
	Task        string       `json:"task,omitempty"`
	Commitment  string       `json:"commitment,omitempty"`
	Correction  bool         `json:"correction,omitzero"`
	Question    string       `json:"question,omitempty"`
}

type RecordFact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Deadline struct {
	Lead string `json:"lead,omitempty"`
	Kind string `json:"kind"`
	When string `json:"when"`
}

var recordStates = []string{"noted", "confirmed", "invoiced", "paid", "refunded", "cancelled"}

func (d Deadline) validLead() bool {
	if d.Lead == "" || d.Lead == "off" {
		return true
	}
	duration, err := time.ParseDuration(d.Lead)
	return len(d.Lead) <= 16 && err == nil && duration >= time.Minute && duration <= 366*24*time.Hour
}

// A date alone stays a date. When the document includes an explicit time,
// keep its offset or interpret a local wall time in the owner's zone.
func RecordTime(raw string, zone *time.Location) (time.Time, bool) {
	for _, layout := range []string{time.DateOnly, "2006-01-02T15:04", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, raw, zone); err == nil && t.Year() >= 1900 && t.Year() <= 9999 && t.Format(layout) == raw {
			return t, true
		}
	}
	return time.Time{}, false
}

func label(v string, size int) bool {
	return Text(v, size) && strings.TrimSpace(v) == v && !strings.ContainsAny(v, "\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")
}

func (r Record) Valid() bool { return r.Problem() == "" }

// Problem says which field of a record is unusable. It never repeats a value.
func (r Record) Problem() string {
	plain := func(field, v string, size int, required bool) string {
		if v == "" && !required || label(v, size) {
			return ""
		}
		return fmt.Sprintf("record.%s needs one line of 1 to %d characters without surrounding spaces.", field, size)
	}
	for _, problem := range []string{plain("milestone", r.Milestone, 48, false), plain("title", r.Title, 100, true), plain("kind", r.Kind, 48, true),
		plain("reference", r.Reference, 80, false), plain("question", r.Question, 240, false)} {
		if problem != "" {
			return problem
		}
	}
	if !slices.Contains(recordStates, r.State) {
		return "record.state must be one of " + strings.Join(recordStates, ", ") + "."
	}
	if len(r.Quotes) == 0 || len(r.Quotes) > 10 {
		return "record.quotes needs 1 to 10 entries."
	}
	if len(r.Facts) > 8 || len(r.Deadlines) > 6 {
		return "record takes at most 8 facts and 6 deadlines."
	}
	for _, id := range []struct{ field, v string }{{"previous", r.Previous}, {"expense", r.Expense}, {"task", r.Task}, {"commitment", r.Commitment}, {"priceSource", r.PriceSource}} {
		if id.v != "" && !uuid.MatchString(id.v) {
			return "record." + id.field + " needs an exact listed ID. Omit it if there is none."
		}
	}
	for i, q := range r.Quotes {
		if problem := plain(fmt.Sprintf("quotes[%d]", i), q, 280, true); problem != "" {
			return problem
		}
	}
	for i, f := range r.Facts {
		if !label(f.Label, 48) || !label(f.Value, 160) {
			return fmt.Sprintf("record.facts[%d] needs a one-line label up to 48 and a value up to 160 characters.", i)
		}
	}
	const dates = " needs YYYY-MM-DD, YYYY-MM-DDTHH:MM or a full RFC 3339 time."
	start, validStart := RecordTime(r.Start, time.UTC)
	end, validEnd := RecordTime(r.End, time.UTC)
	switch {
	case r.Start != "" && !validStart:
		return "record.start" + dates
	case r.End != "" && !validEnd:
		return "record.end" + dates
	case r.End != "" && validStart && end.Before(start) && r.Start[:10] != r.End[:10]:
		return "record.end is before record.start."
	}
	for i, d := range r.Deadlines {
		at := fmt.Sprintf("record.deadlines[%d]", i)
		if _, ok := RecordTime(d.When, time.UTC); !ok {
			return at + ".when" + dates
		}
		if !label(d.Kind, 48) || strings.EqualFold(d.Kind, "alternative") {
			return at + ".kind needs a short description other than alternative."
		}
		if !d.validLead() {
			return at + ".lead needs off or a duration such as 24h, from 1m to 366 days."
		}
		if slices.ContainsFunc(r.Deadlines[:i], func(a Deadline) bool { return strings.EqualFold(a.Kind, d.Kind) }) {
			return at + ".kind repeats another deadline."
		}
	}
	cash := r.Total != "" || r.Paid != "" || r.Refunded != ""
	switch {
	case cash && r.Currency == "":
		return "record.currency is missing for the amounts."
	case !cash && r.Currency != "":
		return "record.currency needs total, paid or refunded. Otherwise omit it."
	case cash && !currencyCode.MatchString(r.Currency):
		return "record.currency needs a three-letter code such as CHF."
	case r.State == "paid" && r.Paid == "":
		return "record.state paid needs the amount in paid. Without a stated amount use confirmed or invoiced."
	case r.State == "refunded" && r.Refunded == "":
		return "record.state refunded needs the amount in refunded."
	}
	for _, v := range []struct{ field, v string }{{"total", r.Total}, {"paid", r.Paid}, {"refunded", r.Refunded}} {
		if _, ok := Measured(v.v); v.v != "" && !ok {
			return "record." + v.field + " needs a plain decimal amount such as 190.50, without currency or thousands separators."
		}
	}
	return ""
}

func normalized(s string) string { return strings.Join(strings.Fields(s), " ") }

// A clipped quote must not turn CHF 190.50 into CHF 190 or part of
// a reference into a different identity. Match case and whole tokens.
func exactPassage(page, quote string) bool {
	for len(page) >= len(quote) && quote != "" {
		before, after, found := strings.Cut(page, quote)
		if !found {
			return false
		}
		first, _ := utf8.DecodeRuneInString(quote)
		last, _ := utf8.DecodeLastRuneInString(quote)
		left, _ := utf8.DecodeLastRuneInString(before)
		right, _ := utf8.DecodeRuneInString(after)
		word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' }
		if (!word(first) || !word(left)) && (!word(last) || !word(right)) && (!unicode.IsDigit(last) || !decimalContinues(after)) && (!unicode.IsDigit(first) || !decimalPrecedes(before)) {
			return true
		}
		page = after
	}
	return false
}

func decimalContinues(text string) bool {
	r, n := utf8.DecodeRuneInString(text)
	next, _ := utf8.DecodeRuneInString(text[n:])
	return strings.ContainsRune(".,'’", r) && unicode.IsDigit(next)
}

func decimalPrecedes(text string) bool {
	r, n := utf8.DecodeLastRuneInString(text)
	prev, _ := utf8.DecodeLastRuneInString(text[:len(text)-n])
	return strings.ContainsRune(".,'’", r) && unicode.IsDigit(prev)
}

// Cite returns one page number for each literal excerpt. It never trusts
// page numbers, source IDs or offsets generated by the model.
func (r Record) Cite(text string) ([]int, bool) {
	pages, problem := r.cite(text)
	return pages, problem == ""
}

// CiteProblem says which part of the record the source does not contain.
func (r Record) CiteProblem(text string) string {
	_, problem := r.cite(text)
	return problem
}

func (r Record) cite(text string) ([]int, string) {
	if problem := r.Problem(); problem != "" {
		return nil, problem
	}
	pages := strings.Split(text, "\f")
	for i := range pages {
		pages[i] = normalized(pages[i])
	}
	locs := make([]int, len(r.Quotes))
	for i, q := range r.Quotes {
		quote := normalized(q)
		pos := slices.IndexFunc(pages, func(page string) bool { return exactPassage(page, quote) })
		if pos < 0 {
			return nil, fmt.Sprintf("record.quotes[%d] is not in the source word for word. Copy one continuous passage from a single page, with whole words and numbers.", i)
		}
		locs[i] = pos + 1
	}
	literal := func(s string) bool {
		return slices.ContainsFunc(r.Quotes, func(q string) bool {
			return ContainsReference(strings.ToLower(normalized(q)), strings.ToLower(normalized(s)))
		})
	}
	if !literal(r.Title) {
		return nil, "record.title does not appear in any of your quotes. Use the name as written and quote the passage with it."
	}
	if r.Reference != "" && !literal(r.Reference) {
		return nil, "record.reference does not appear in any of your quotes. Quote the passage with it or omit it."
	}
	for i, f := range r.Facts {
		if !literal(f.Value) {
			return nil, fmt.Sprintf("record.facts[%d].value does not appear in any of your quotes. Quote the passage with it or leave the fact out.", i)
		}
	}
	return locs, ""
}

var moneyNumber = regexp.MustCompile(`[0-9]+(?:[’',.][0-9]+)*`)
var groupedPrice = regexp.MustCompile(`^[0-9]{1,3}(,[0-9]{3})+(\.[0-9]+)?$`)

func (r Record) mentionsAmount(amount int64) bool {
	for _, q := range r.Quotes {
		q = strings.ToUpper(normalized(q))
		for _, pos := range moneyNumber.FindAllStringIndex(q, -1) {
			value := q[pos[0]:pos[1]]
			if strings.Contains(value, ",") && !groupedPrice.MatchString(value) {
				continue
			}
			value = strings.ReplaceAll(value, ",", "")
			if !PriceEvidence(r.Currency+value, r.Currency, amount) {
				continue
			}
			before, after := strings.TrimSpace(q[:pos[0]]), strings.TrimSpace(q[pos[1]:])
			if strings.HasSuffix(before, "-") {
				continue
			}
			units := []string{r.Currency}
			if r.Currency == "EUR" {
				units = append(units, "€")
			}
			if r.Currency == "GBP" {
				units = append(units, "£")
			}
			for _, unit := range units {
				if left, ok := strings.CutSuffix(before, unit); ok {
					r, _ := utf8.DecodeLastRuneInString(left)
					if !unicode.IsLetter(r) {
						return true
					}
				}
				if right, ok := strings.CutPrefix(after, unit); ok {
					r, _ := utf8.DecodeRuneInString(right)
					if !unicode.IsLetter(r) {
						return true
					}
				}
			}
		}
	}
	return false
}

// Verbatim amounts and dates can be applied automatically. A human may
// still interpret a localized date, currency symbol or unusual price format.
func (r Record) Supported() bool {
	for _, value := range []string{r.Total, r.Paid, r.Refunded} {
		if value == "" {
			continue
		}
		v, ok := Measured(value)
		if !ok || !r.mentionsAmount(v) {
			return false
		}
	}
	for _, s := range []string{r.Start, r.End} {
		if s != "" && !r.mentionsTime(s) {
			return false
		}
	}
	for _, d := range r.Deadlines {
		if !r.mentionsTime(d.When) {
			return false
		}
	}
	return true
}

func (r Record) mentionsTime(raw string) bool {
	t, ok := RecordTime(raw, time.UTC)
	if !ok {
		return false
	}
	for _, excerpt := range r.Quotes {
		q := strings.ToLower(normalized(excerpt))
		for _, layout := range []string{time.DateOnly, "2 January 2006", "2 Jan 2006", "January 2, 2006", "Jan 2, 2006", "January 2 2006", "02.01.2006"} {
			day := strings.ToLower(t.Format(layout))
			if !ContainsReference(q, day) && !strings.Contains(q, day+"t") {
				continue
			}
			if len(raw) == 10 || strings.Contains(q, strings.ToLower(raw)) || len(raw) == 16 && strings.Contains(q, raw[11:]) {
				return true
			}
		}
	}
	return false
}

func recordSchema() map[string]any {
	text := func(n int) map[string]any { return map[string]any{"type": "string", "minLength": 1, "maxLength": n} }
	arr := func(n int, item any) map[string]any {
		return map[string]any{"type": "array", "minItems": 1, "maxItems": n, "items": item}
	}
	obj := func(fields map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": fields}
	}
	fields := map[string]any{
		"kind": text(48), "title": text(100), "state": map[string]any{"type": "string", "enum": recordStates},
		"reference": text(80), "start": text(30), "end": text(30), "currency": text(3), "question": text(240),
		"quotes": arr(10, text(280)), "correction": map[string]any{"type": "boolean"},
		"facts":     arr(8, obj(map[string]any{"label": text(48), "value": map[string]any{"type": "string", "description": "An exact substring of a current quote. Put comparisons and inferences in question instead.", "minLength": 1, "maxLength": 160}}, "label", "value")),
		"deadlines": arr(6, obj(map[string]any{"kind": text(48), "when": text(30), "lead": map[string]any{"type": "string", "description": "Reminder lead, e.g. 2h or 24h, off to disable. Default prior lead or 24h.", "maxLength": 16}}, "kind", "when")),
	}
	fields["milestone"] = text(48)
	for _, key := range []string{"total", "paid", "refunded"} {
		fields[key] = map[string]any{"type": "string", "pattern": decimalValue.String()}
	}
	for _, key := range []string{"previous", "expense", "task", "commitment", "priceSource"} {
		fields[key] = map[string]any{"type": "string", "pattern": uuid.String()}
	}
	return obj(fields, "kind", "title", "state", "quotes")
}
