package agenttools

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Areas are owner-defined keys. Keep category and project identifiers separate.
func AreaName(s string) bool {
	return Text(s, 48) && strings.TrimSpace(s) == s && s == strings.ToLower(s) &&
		strings.IndexFunc(s, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_- ", r)
		}) < 0
}

// RepositoryArea files one repository, or every repository of an owner written
// as owner/*. An empty area keeps it out of every area.
type RepositoryArea struct {
	Name string `json:"name"`
	Area string `json:"area"`
}

type AttentionEdit struct {
	Account string   `json:"account,omitempty"`
	Minutes int      `json:"minutes,omitzero"`
	Person  string   `json:"person,omitempty"`
	Alert   string   `json:"alert,omitempty"`
	Mode    string   `json:"mode"`
	Area    string   `json:"area,omitempty"`
	Digest  string   `json:"digest,omitempty"`
	Days    []string `json:"days,omitempty"`
	Start   string   `json:"start,omitempty"`
	End     string   `json:"end,omitempty"`
	// The complete list for a GitHub account. Nil leaves it unchanged. Only the
	// settings offer it, so the tool schema leaves it out.
	Repositories []RepositoryArea `json:"repositories,omitzero"`
}

// SignIn reports when questions about new sign-ins may appear.
func (c AttentionEdit) SignIn() (when string, ok bool) {
	when, ok = strings.CutPrefix(c.Mode, "sign_in_")
	return when, ok && slices.Contains([]string{"now", "morning", "off"}, when)
}

// AttentionLimit is how many notification settings one message can change. They
// stay on this server and can be changed back, so a list of accounts fits.
const AttentionLimit = 12

// setting names what an edit changes. Two edits of one turn must not change the
// same thing, because the second would silently undo the first.
func (c AttentionEdit) setting() string {
	switch c.Mode {
	case "account", "auto_account":
		return "account " + c.Account
	case "classify":
		return "alert " + c.Alert
	case "priority", "normal":
		return "person " + strings.ToLower(c.Person)
	case "work", "work_briefs", "personal", "anytime":
		return "area " + c.Area
	}
	if _, ok := c.SignIn(); ok {
		return "sign-in"
	}
	return c.Mode // today, hours, quiet and meeting exist once.
}

const maxRepositories = 64

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,39}/(?:\*|[A-Za-z0-9_.-]{1,100})$`)

func validRepositories(rows []RepositoryArea) bool {
	seen := map[string]bool{}
	for _, r := range rows {
		name := strings.ToLower(r.Name)
		if !repositoryName.MatchString(r.Name) || seen[name] || r.Area != "" && !AreaName(r.Area) {
			return false
		}
		seen[name] = true
	}
	return len(rows) <= maxRepositories
}

var clock = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

var dayModes = []string{"work", "busy", "off", "travel", "vacation", "auto"}

func (c AttentionEdit) Valid() bool { return c.Problem() == "" }

// The fields that each mode takes. A field of another mode is a mistake.
var attentionFields = map[string][]string{
	"today": {"area"}, "hours": {"days", "start", "end"}, "quiet": {"start", "end"},
	"work": {"area", "digest"}, "work_briefs": {"area", "digest"}, "personal": {"area", "digest"}, "anytime": {"area"},
	"classify": {"area", "alert"}, "priority": {"person"}, "normal": {"person"}, "meeting": {"minutes"},
	"account": {"account", "area", "repositories"}, "auto_account": {"account", "repositories"}, "sign_in_now": {}, "sign_in_morning": {}, "sign_in_off": {},
}

// Problem says what keeps an edit from being complete, in words the model can
// act on. It never repeats a value.
func (c AttentionEdit) Problem() string {
	fields, ok := attentionFields[c.Mode]
	if !ok {
		return "attention.mode is unknown."
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"account", c.Account != ""}, {"minutes", c.Minutes != 0}, {"person", c.Person != ""}, {"alert", c.Alert != ""}, {"area", c.Area != ""},
		{"digest", c.Digest != ""}, {"days", c.Days != nil}, {"start", c.Start != ""}, {"end", c.End != ""}, {"repositories", c.Repositories != nil}} {
		if f.set && !slices.Contains(fields, f.name) {
			takes := "no other field"
			if len(fields) > 0 {
				takes = "only " + strings.Join(fields, ", ")
			}
			return "attention." + f.name + " does not belong to mode " + c.Mode + ", which takes " + takes + "."
		}
	}
	switch c.Mode {
	case "today":
		if !slices.Contains(dayModes, c.Area) {
			return "For mode today, area must be one of " + strings.Join(dayModes, ", ") + "."
		}
	case "account", "auto_account":
		if !Text(c.Account, 96) {
			return "attention.account needs the exact account ID from list_mcp_tools."
		}
		if c.Area != "" && !AreaName(c.Area) {
			return areaProblem
		}
		if !validRepositories(c.Repositories) {
			return "attention.repositories needs different names like owner/repository or owner/*."
		}
	case "priority", "normal":
		if strings.TrimSpace(c.Person) != c.Person || len([]rune(c.Person)) < 2 || !Text(c.Person, 160) || strings.ContainsAny(c.Person, "\r\n,") {
			return "attention.person needs one name of at least two letters, without a comma."
		}
	case "meeting":
		if c.Minutes < 1 || c.Minutes > 120 {
			return "attention.minutes must be between 1 and 120."
		}
	case "classify":
		if !AreaName(c.Area) {
			return areaProblem
		}
		if c.Alert != "reply" && !uuid.MatchString(c.Alert) {
			return "attention.alert must be reply or the ref of a delivered alert."
		}
	case "hours":
		if !validSubset(c.Days, briefDays) {
			return "attention.days needs every working day once, from " + strings.Join(briefDays, ", ") + "."
		}
		if !clock.MatchString(c.Start) || !clock.MatchString(c.End) {
			return "attention.start and attention.end need times like 08:30."
		}
		if c.Start >= c.End {
			return "attention.start must be before attention.end on the same day."
		}
	case "quiet":
		if !clock.MatchString(c.Start) || !clock.MatchString(c.End) {
			return "attention.start and attention.end need times like 22:30. They may cross midnight."
		}
	case "work", "work_briefs", "personal", "anytime":
		if !AreaName(c.Area) {
			return areaProblem
		}
		if c.Digest != "" && (!Text(c.Digest, 80) || strings.TrimSpace(c.Digest) != c.Digest) {
			return "attention.digest needs the plain title of a digest."
		}
	}
	return ""
}

const areaProblem = "attention.area needs one lower-case area name such as work or personal."

func attentionSchema() map[string]any {
	hour := map[string]any{"type": "string", "pattern": clock.String()}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"mode"}, "properties": map[string]any{
		"mode":    map[string]any{"type": "string", "enum": []string{"today", "hours", "quiet", "work", "work_briefs", "personal", "anytime", "classify", "priority", "normal", "meeting", "account", "auto_account", "sign_in_now", "sign_in_morning", "sign_in_off"}},
		"account": map[string]any{"type": "string", "maxLength": 96},
		"person":  map[string]any{"type": "string", "maxLength": 160}, "minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": 120},
		"alert": map[string]any{"type": "string", "maxLength": 36},
		"area":  map[string]any{"type": "string", "maxLength": 48}, "digest": map[string]any{"type": "string", "maxLength": 80},
		"days":  map[string]any{"type": "array", "minItems": 1, "maxItems": 7, "uniqueItems": true, "items": map[string]any{"type": "string", "enum": briefDays}},
		"start": hour, "end": hour,
	}}
}
