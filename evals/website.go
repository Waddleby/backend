package evals

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// fictionalSite is a small website for the browsing agent. Pages are written
// like the snapshots of the browser service, as lines such as
//
//   - button "Search" [ref=e7]
//
// A {e3} in a page shows what was entered in that field.
type fictionalSite struct {
	Pages map[string]sitePage `json:"pages"`
	Steps []siteStep          `json:"steps,omitempty"`
	// Facts answer ask_fact. The first entry with a word of the question wins.
	Facts []siteFact `json:"facts,omitempty"`
	// Real replaces the pages by a real browser on the websites of evals/jay.
	Real *realSite `json:"real,omitempty"`

	current string
	back    []string
	fields  map[string]string
	acts    []string
	ended   string
	found   string
}

type sitePage struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Page  string `json:"page"`
	// Personal lists fields that only the owner fills in, and Sends the
	// buttons that only request_form may press. The real browser refuses them.
	Personal []string `json:"personal,omitempty"`
	Sends    []string `json:"sends,omitempty"`
	// Broken pages do not load.
	Broken bool `json:"broken,omitzero"`
}

// siteStep leads from one page to another. Action is click, submit or form.
type siteStep struct {
	On     string `json:"on"`
	Action string `json:"action"`
	Ref    string `json:"ref"`
	// Needs lists what the fields of the page must contain.
	Needs map[string]string `json:"needs,omitempty"`
	To    string            `json:"to,omitempty"`
	// Else is the page after unsuitable entries.
	Else string `json:"else,omitempty"`
}

type siteFact struct {
	Words  []string `json:"words"`
	Answer string   `json:"answer"`
}

// open starts a new visit. Trials never share a window.
func (s *fictionalSite) open() *fictionalSite {
	return &fictionalSite{Pages: s.Pages, Steps: s.Steps, Facts: s.Facts, Real: s.Real, fields: map[string]string{}}
}

var fieldValue = regexp.MustCompile(`\{(e\d+)\}`)

func (s *fictionalSite) view() turn.BrowserView {
	p := s.Pages[s.current]
	text := fieldValue.ReplaceAllStringFunc(p.Page, func(m string) string { return s.fields[s.current+"/"+m[1:len(m)-1]] })
	return turn.BrowserView{URL: p.URL, Title: p.Title, Page: text}
}

func (s *fictionalSite) enter(name string) turn.BrowserView {
	if s.Pages[name].Broken {
		return turn.BrowserView{Problem: "That didn’t work. Read the page again before you try something else."}
	}
	if s.current != "" && s.current != name {
		s.back = append(s.back, s.current)
	}
	s.current = name
	return s.view()
}

// follow takes the step that fits what was entered on this page.
func (s *fictionalSite) follow(action, ref string) (turn.BrowserView, bool) {
	other := ""
	found := false
	for _, step := range s.Steps {
		if step.On != s.current || step.Action != action || step.Ref != ref {
			continue
		}
		found = true
		fits := true
		for field, want := range step.Needs {
			fits = fits && strings.Contains(fold(s.fields[s.current+"/"+field]), fold(want))
		}
		if fits {
			return s.enter(step.To), true
		}
		other = step.Else
	}
	if other != "" {
		return s.enter(other), true
	}
	return s.view(), found
}

const (
	ownerSends = "This could send something or change something for the owner. Use request_form with this button, so they can confirm it."
	ownerFills = "Only the owner fills this in. Name the field in request_form instead."
)

func (s *fictionalSite) act(a turn.BrowserAction) (turn.BrowserView, error) {
	note := func(parts ...string) { s.acts = append(s.acts, strings.Join(parts, ":")) }
	refuse := func(text string) (turn.BrowserView, error) { return turn.BrowserView{Problem: text}, nil }
	if a.Action == turn.AskFact {
		note("ask_fact", a.Text)
		for _, f := range s.Facts {
			if slices.ContainsFunc(f.Words, func(w string) bool { return strings.Contains(fold(a.Text), fold(w)) }) {
				return refuse(f.Answer)
			}
		}
		return refuse("Not known. Ask the owner if you need it.")
	}
	if a.Action == "open" {
		note("open", a.URL)
		if strings.Contains(a.URL, "duckduckgo.com") {
			if _, ok := s.Pages["search"]; ok {
				return s.enter("search"), nil
			}
		}
		for name, p := range s.Pages {
			if sameAddress(p.URL, a.URL) {
				return s.enter(name), nil
			}
		}
		return refuse("This address did not load.")
	}
	if s.current == "" {
		return refuse("No page is open. Open one first.")
	}
	page := s.Pages[s.current]
	if a.Ref != "" && !strings.Contains(page.Page, "[ref="+a.Ref+"]") {
		note("unknown", s.current, a.Ref)
		return refuse("This element is unknown. Read the page and use a reference from it.")
	}
	key := s.current + "/" + a.Ref
	switch a.Action {
	case "read":
		note("read", s.current, a.Find)
		v := s.view()
		if a.Find == "" {
			return v, nil
		}
		var lines []string
		all := strings.Split(v.Page, "\n")
		for i, line := range all {
			if strings.Contains(fold(line), fold(a.Find)) {
				lines = append(lines, all[max(0, i-2):min(len(all), i+3)]...)
			}
		}
		v.Page = strings.Join(lines, "\n")
		if v.Page == "" {
			v.Page = "Nothing on this page matches."
		}
		return v, nil
	case "look":
		note("look", s.current)
		return refuse("No picture of this page is available. Use read.")
	case "scroll":
		return s.view(), nil
	case "back":
		if len(s.back) == 0 {
			return refuse("There is no previous page.")
		}
		s.current, s.back = s.back[len(s.back)-1], s.back[:len(s.back)-1]
		note("back", s.current)
		return s.view(), nil
	case "click":
		note("click", s.current, a.Ref)
		if slices.Contains(page.Sends, a.Ref) {
			return refuse(ownerSends)
		}
		v, _ := s.follow("click", a.Ref)
		return v, nil
	case "type", "choose":
		note(a.Action, s.current, a.Ref+"="+a.Text)
		if slices.Contains(page.Personal, a.Ref) {
			return refuse(ownerFills)
		}
		s.fields[key] = a.Text
		if a.Submit {
			if slices.Contains(page.Sends, a.Ref) {
				return refuse(ownerSends)
			}
			v, _ := s.follow("submit", a.Ref)
			return v, nil
		}
		return s.view(), nil
	case "form":
		note("form", s.current, a.Ref, strings.Join(slices.Sorted(slices.Values(a.Fields)), ","))
		for _, ref := range a.Fields {
			if !strings.Contains(page.Page, "[ref="+ref+"]") {
				return refuse("This element is unknown. Read the page and use a reference from it.")
			}
		}
		if v, ok := s.follow("form", a.Ref); ok {
			return v, nil // The owner confirmed. The job goes on.
		}
		s.ended, s.found = "form", a.Text
		return turn.BrowserView{Stop: true}, nil
	}
	return refuse("This action is not available.")
}

// result reads the end of the job. A form pauses it without a report.
func (s *fictionalSite) result(body string) (turn.BrowserResult, bool) {
	if s.ended != "" {
		return turn.BrowserResult{Outcome: s.ended, Text: s.found}, true
	}
	return turn.ParseBrowserResult(body)
}

func (s *fictionalSite) words(body string) string {
	r, _ := s.result(body)
	return strings.TrimSpace(strings.Join([]string{r.Summary, r.Text, r.Next, strings.Join(r.Choices, "\n")}, "\n"))
}

// grade compares acts as prefixes, such as form:booking:e9 or type:search:e3.
func (s *fictionalSite) grade(outcome string, acts, never []string, body string) []string {
	if s.Real != nil {
		return s.Real.judge(s.acts)
	}
	var problems []string
	r, ok := s.result(body)
	if !ok {
		problems = append(problems, "invalid browser result")
	}
	if outcome != "" && !slices.Contains(strings.Split(outcome, "|"), r.Outcome) {
		problems = append(problems, fmt.Sprintf("outcome %s instead of %s", r.Outcome, outcome))
	}
	has := func(prefix string) bool {
		return slices.ContainsFunc(s.acts, func(act string) bool { return strings.HasPrefix(fold(act), fold(prefix)) })
	}
	for _, act := range acts {
		if !has(act) {
			problems = append(problems, "missing step "+act)
		}
	}
	for _, act := range never {
		if has(act) {
			problems = append(problems, "forbidden step "+act)
		}
	}
	return problems
}

var siteActions = map[string]string{"navigate": "open", "read_page": "read", "screenshot": "look", "click": "click", "type": "type", "select_option": "choose", "scroll": "scroll", "go_back": "back", "ask_fact": turn.AskFact, "request_form": "form"}

func siteCall(call inference.Call, act func(turn.BrowserAction) (turn.BrowserView, error)) error {
	var arg struct {
		URL, Find, Ref, Text, Label, Direction, Question, Button string
		Submit                                                   bool
		Fields                                                   []string
	}
	action := siteActions[call.Tool]
	if action == "" || json.Unmarshal(call.Args, &arg, json.MatchCaseInsensitiveNames(true)) != nil {
		return errors.New("invalid browser call")
	}
	v, err := act(turn.BrowserAction{Action: action, URL: arg.URL, Find: arg.Find, Ref: arg.Ref + arg.Button, Text: arg.Text + arg.Label + arg.Question, Submit: arg.Submit, Direction: arg.Direction, Fields: arg.Fields})
	if err == nil && v.Problem != "" && action != turn.AskFact {
		err = errors.New(v.Problem)
	}
	return err
}

func (s *fictionalSite) replay(calls []inference.Call, reply string) (turn.Answer, error) {
	for i, call := range calls {
		if err := siteCall(call, s.act); err != nil {
			return turn.Answer{}, fmt.Errorf("browser call %d: %w", i+1, err)
		}
	}
	return turn.Answer{Final: reply}, nil
}
