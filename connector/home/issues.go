package home

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type logEntry struct {
	At       time.Time `json:"at"`
	First    time.Time `json:"first"`
	Count    int       `json:"count"`
	Level    string    `json:"level"`
	Source   string    `json:"source"`
	Where    string    `json:"where,omitempty"`
	Messages []string  `json:"messages"`
	// Exception is the end of a stack trace, where the cause is.
	Exception string `json:"exception,omitempty"`
}

const exceptionTail = 1200

// readLogs returns the warnings and errors Home Assistant keeps in memory. The
// full log file has no useful bound and often holds more private data.
func (c *Client) readLogs(ctx context.Context, s *session, in arguments, zone *time.Location) (any, error) {
	level := strings.ToLower(in["level"])
	if level != "" && level != "error" && level != "warning" {
		return nil, ErrRequest
	}
	var records []struct {
		Name      string   `json:"name"`
		Message   []string `json:"message"`
		Level     string   `json:"level"`
		Source    []any    `json:"source"`
		Timestamp float64  `json:"timestamp"`
		First     float64  `json:"first_occurred"`
		Exception string   `json:"exception"`
		Count     int      `json:"count"`
	}
	if err := s.adminCall(ctx, "system_log/list", nil, &records); err != nil {
		return nil, err
	}
	scrub, _, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	at := func(seconds float64) time.Time { return time.UnixMilli(int64(seconds * 1000)).In(zone) }
	list := []logEntry{}
	for _, r := range records {
		found := strings.ToLower(r.Level)
		if level == "warning" && found != "warning" || level == "error" && found != "error" && found != "critical" {
			continue
		}
		e := logEntry{At: at(r.Timestamp), First: at(r.First), Count: r.Count, Level: found, Source: scrub.text(r.Name, 200), Messages: []string{}}
		for _, m := range r.Message {
			e.Messages = append(e.Messages, scrub.text(m, 1000))
		}
		if len(r.Source) == 2 {
			e.Where = scrub.text(fmt.Sprintf("%v:%v", r.Source[0], r.Source[1]), 200)
		}
		// Scrub before cutting, so the cut cannot hide how a secret began.
		if text := scrub.text(r.Exception, 64<<10); len(text) > exceptionTail {
			e.Exception = "…" + strings.ToValidUTF8(text[len(text)-exceptionTail:], "")
		} else {
			e.Exception = text
		}
		// Search what Pip may see. Otherwise a search could confirm a secret.
		if matches(in["search"], append([]string{e.Source, e.Where, e.Exception}, e.Messages...)...) {
			list = append(list, e)
		}
	}
	list, omitted := fit(list, answerLimit)
	return struct {
		Entries []logEntry `json:"entries"`
		Omitted int        `json:"omitted,omitzero"`
		Note    string     `json:"note"`
	}{list, omitted, "Home Assistant keeps about 50 recent warnings and errors since its last start. Other devices and likely secrets are left out."}, nil
}

type issue struct {
	Domain       string         `json:"domain"`
	ID           string         `json:"issue_id"`
	Key          string         `json:"translation_key"`
	Placeholders map[string]any `json:"translation_placeholders"`
	Severity     string         `json:"severity"`
	Ignored      bool           `json:"ignored"`
	Fixable      bool           `json:"is_fixable"`
	Created      time.Time      `json:"created"`
	Breaks       string         `json:"breaks_in_ha_version"`
	Link         string         `json:"learn_more_url"`

	title, description string
}

// handle names an issue without its ID, which can contain a private device.
func (i issue) handle() string { return hash("repair", i.Domain, i.ID)[:16] }

var placeholder = regexp.MustCompile(`{\w+}`)

func (s *session) issues(ctx context.Context) ([]issue, error) {
	var page struct {
		Issues []issue `json:"issues"`
	}
	if err := s.call(ctx, "repairs/list_issues", nil, &page); err != nil {
		return nil, err
	}
	var domains []string
	for _, i := range page.Issues {
		if !slices.Contains(domains, i.Domain) {
			domains = append(domains, i.Domain)
		}
	}
	var texts struct {
		Resources map[string]string `json:"resources"`
	}
	if len(domains) > 0 {
		// Without the words there is still the integration and its key.
		if err := optional(s.call(ctx, "frontend/get_translations", map[string]any{"language": "en", "category": "issues", "integration": domains}, &texts)); err != nil {
			return nil, err
		}
	}
	for n := range page.Issues {
		i := &page.Issues[n]
		if i.Key == "" {
			i.Key = i.ID
		}
		text := func(field string) string {
			raw := texts.Resources["component."+i.Domain+".issues."+i.Key+"."+field]
			return placeholder.ReplaceAllStringFunc(raw, func(name string) string {
				if value, ok := i.Placeholders[strings.Trim(name, "{}")]; ok {
					return fmt.Sprint(value)
				}
				return name
			})
		}
		i.title, i.description = text("title"), text("description")
		if i.title == "" {
			i.title = strings.ReplaceAll(i.Key, "_", " ")
		}
	}
	return page.Issues, nil
}

type repair struct {
	ID          string    `json:"repair"`
	Integration string    `json:"integration"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Severity    string    `json:"severity,omitempty"`
	Ignored     bool      `json:"ignored"`
	Fixable     bool      `json:"fixableInHomeAssistant"`
	Created     time.Time `json:"created"`
	Breaks      string    `json:"breaksInVersion,omitempty"`
	Link        string    `json:"link,omitempty"`
}

func (c *Client) listRepairs(ctx context.Context, s *session, _ arguments, zone *time.Location) (any, error) {
	issues, err := s.issues(ctx)
	if err != nil {
		return nil, err
	}
	scrub, _, err := c.scrubber(ctx, s)
	if err != nil {
		return nil, err
	}
	list := []repair{}
	for _, i := range issues {
		list = append(list, repair{i.handle(), i.Domain, scrub.text(i.title, 300), scrub.text(i.description, 1500), i.Severity, i.Ignored, i.Fixable, i.Created.In(zone), i.Breaks, scrub.text(i.Link, 300)})
	}
	slices.SortStableFunc(list, func(a, b repair) int {
		if a.Ignored != b.Ignored {
			if a.Ignored {
				return 1
			}
			return -1
		}
		return b.Created.Compare(a.Created)
	})
	list, omitted := fit(list, answerLimit)
	return struct {
		Repairs []repair `json:"repairs"`
		Omitted int      `json:"omitted,omitzero"`
	}{list, omitted}, nil
}

// planRepair hides an issue or shows it again. Fixing one runs steps that only
// its integration knows, so an approval could not show what would happen.
func (c *Client) planRepair(ctx context.Context, s *session, in arguments) (plan, error) {
	if in["ignored"] != "true" && in["ignored"] != "false" {
		return plan{}, ErrRequest
	}
	ignore := in["ignored"] == "true"
	find := func(ctx context.Context, s *session) (issue, error) {
		issues, err := s.issues(ctx)
		if err != nil {
			return issue{}, err
		}
		i := slices.IndexFunc(issues, func(i issue) bool { return i.handle() == in["repair"] })
		if i < 0 {
			return issue{}, ErrRequest
		}
		return issues[i], nil
	}
	found, err := find(ctx, s)
	if err != nil {
		return plan{}, err
	}
	if found.Ignored == ignore {
		return plan{}, ErrRequest
	}
	p := plan{Title: "Ignore repair", Effect: "Home Assistant hides this issue. The problem itself stays."}
	if !ignore {
		p.Title, p.Effect = "Show repair again", "Home Assistant lists this issue as open again."
	}
	p.Subject = found.title
	p.add("Repair", clip(found.title, 300))
	p.add("Integration", found.Domain)
	p.add("ID", clip(found.ID, 300))
	p.add("Severity", found.Severity)
	placeholders, _ := json.Marshal(found.Placeholders, json.Deterministic(true))
	p.State = hash(found.Domain, found.ID, found.Key, found.Severity, string(placeholders), fmt.Sprint(found.Ignored))
	p.run = write("repairs/ignore_issue", map[string]any{"domain": found.Domain, "issue_id": found.ID, "ignore": ignore}, func(ctx context.Context, s *session) (string, bool, error) {
		now, err := find(ctx, s)
		return map[bool]string{true: "ignored", false: "open"}[now.Ignored], now.Ignored == ignore, err
	})
	return p, nil
}
