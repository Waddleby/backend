package agenttools

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Areas are owner-defined keys. Keep category and project identifiers separate.
func AreaName(s string) bool {
	return Text(s, 48) && strings.TrimSpace(s) == s && s == strings.ToLower(s) &&
		strings.IndexFunc(s, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_- ", r)
		}) < 0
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
}

// SignIn reports when questions about new sign-ins may appear.
func (c AttentionEdit) SignIn() (when string, ok bool) {
	when, ok = strings.CutPrefix(c.Mode, "sign_in_")
	return when, ok && slices.Contains([]string{"now", "morning", "off"}, when)
}

var clock = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

var dayModes = []string{"work", "busy", "off", "travel", "vacation", "auto"}

func (c AttentionEdit) Valid() bool {
	if c.Mode == "today" {
		return slices.Contains(dayModes, c.Area) && c.Account == "" && c.Person == "" && c.Alert == "" && c.Minutes == 0 && c.Digest == "" && c.Days == nil && c.Start == "" && c.End == ""
	}
	if c.Account != "" || c.Mode == "account" || c.Mode == "auto_account" {
		return Text(c.Account, 96) && (c.Mode == "account" && (c.Area == "" || AreaName(c.Area)) || c.Mode == "auto_account" && c.Area == "") && c.Person == "" && c.Minutes == 0 && c.Days == nil && c.Start == "" && c.End == "" && c.Digest == "" && c.Alert == ""
	}
	if c.Mode == "priority" || c.Mode == "normal" || c.Mode == "meeting" {
		if c.Alert != "" || c.Start != "" || c.End != "" || c.Area != "" || c.Days != nil || c.Digest != "" {
			return false
		}
		if c.Mode == "meeting" {
			return c.Person == "" && c.Minutes > 0 && c.Minutes <= 120
		}
		return c.Minutes == 0 && strings.TrimSpace(c.Person) == c.Person && len([]rune(c.Person)) >= 2 && Text(c.Person, 160) && !strings.ContainsAny(c.Person, "\r\n,")
	}
	if c.Minutes != 0 || c.Person != "" {
		return false
	}
	if c.Mode == "classify" {
		return AreaName(c.Area) && (c.Alert == "reply" || uuid.MatchString(c.Alert)) && c.Digest == "" && c.Days == nil && c.Start == "" && c.End == ""
	}
	if c.Alert != "" {
		return false
	}
	if _, ok := c.SignIn(); ok {
		return c.Area == "" && c.Digest == "" && c.Days == nil && c.Start == "" && c.End == ""
	}
	switch c.Mode {
	case "hours":
		start, e := time.Parse("15:04", c.Start)
		end, f := time.Parse("15:04", c.End)
		return c.Area == "" && c.Digest == "" && e == nil && f == nil && start.Format("15:04") == c.Start && end.Format("15:04") == c.End && start.Before(end) && validSubset(c.Days, briefDays)
	case "quiet":
		// Quiet hours may cross midnight. Equal ends turn them off.
		return c.Area == "" && c.Digest == "" && c.Days == nil && clock.MatchString(c.Start) && clock.MatchString(c.End)
	case "work", "work_briefs", "personal", "anytime":
		return AreaName(c.Area) && (c.Digest == "" || c.Mode != "anytime" && Text(c.Digest, 80) && strings.TrimSpace(c.Digest) == c.Digest) && c.Start == "" && c.End == "" && c.Days == nil
	}
	return false
}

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
