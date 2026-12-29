package plan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// A run ends after this many model rounds. A task that needs more is stuck.
const (
	browseRounds = 60
	// So many rounds before the end it has to report what it has.
	browseClosing = 4
)

func text(description string, limit int) obj {
	return obj{"type": "string", "minLength": 1, "maxLength": limit, "description": description}
}

func browserTool(name, description string, required []string, properties obj) obj {
	return obj{"type": "function", "name": name, "description": description, "strict": false,
		"parameters": obj{"type": "object", "additionalProperties": false, "required": required, "properties": properties}}
}

// The owner reads this on the card, next to what the step really does.
var doing = text("What this step is for, in two to four words in the language of the task, such as Checking stock. Keep the same words while the purpose is the same", 60)

// The names follow OpenAI's browser tools, which its models already know.
// Nothing here runs a script, reads a cookie or reaches the owner's data.
var browserTools = []obj{{"type": "namespace", "name": "waddleby", "description": "Operate the browser for this task.", "tools": []obj{
	browserTool("navigate", "Open an address. Returns the page.", []string{"url"}, obj{"url": text("Complete https address", 2048), "doing": doing}),
	browserTool("read_page", "Read the current page in full, or with find only the parts around a word or phrase.", []string{}, obj{"find": text("Words exactly as the page writes them", 120), "doing": doing}),
	browserTool("screenshot", "See the visible part of the page as a picture.", []string{}, obj{}),
	browserTool("click", "Click an element. Returns the page afterwards.", []string{"ref"}, obj{"ref": text("Reference from the latest page, such as t1e12", 16), "doing": doing}),
	browserTool("type", "Replace the text of a field. Set submit to press Enter, for example in a search field.", []string{"ref", "text"}, obj{"ref": text("Reference of the field", 16), "text": obj{"type": "string", "maxLength": 2000}, "submit": obj{"type": "boolean"}, "doing": doing}),
	browserTool("select_option", "Choose an entry of a dropdown by its label.", []string{"ref", "label"}, obj{"ref": text("Reference of the dropdown", 16), "label": text("Label of the entry", 200), "doing": doing}),
	browserTool("scroll", "Scroll by most of a screen.", []string{"direction"}, obj{"direction": obj{"type": "string", "enum": []string{"up", "down"}}}),
	browserTool("go_back", "Return to the previous page. In a tab that a link opened, close it and return to the page with the link.", []string{}, obj{}),
	browserTool("open_tabs", "Open one to five addresses at the same time, each in a new tab, and see the start of every page. Use it to compare several sites or products. A task can have five tabs.", []string{"urls"}, obj{
		"urls": obj{"type": "array", "minItems": 1, "maxItems": 5, "items": text("Complete https address", 2048)}, "doing": doing}),
	browserTool("switch_tab", "Go on in another open tab. Returns its page.", []string{"tab"}, obj{"tab": text("Name of the tab, such as t2", 8), "doing": doing}),
	browserTool("close_tab", "Close a tab that you don't need any more.", []string{"tab"}, obj{"tab": text("Name of the tab, such as t2", 8)}),
	browserTool("save_findings", "Keep what you found on the current page. It survives an interruption, and the owner gets it if the task can't be finished. The address of the page is added.", []string{"findings"}, obj{
		"tab":      text("Name of the tab that shows it, such as t2, if it is not the current one", 8),
		"findings": obj{"type": "array", "minItems": 1, "maxItems": 10, "items": text("One thing with its price, times and conditions, exactly as the page shows them", 600)}}),
	browserTool("ask_fact", "Ask for one detail that the owner has already told their assistant.", []string{"question"}, obj{"question": text("One short question", 200)}),
	browserTool("ask_owner", "Ask the owner and wait. The page stays open. Use it for a choice only they can make.", []string{"question"}, obj{"question": text("One clear question in the language of the task, with what the owner needs to decide", 2000),
		"choices": obj{"type": "array", "minItems": 2, "maxItems": 6, "items": text("Short answer", 80)}}),
	browserTool("request_form", "Ask the owner to confirm the button that sends, books, signs in or changes something. They fill in the named fields themselves and confirm once, then the button is pressed. You never see what they enter. You continue afterwards.", []string{"button"}, obj{"button": text("Reference of the button", 16),
		"fields": obj{"type": "array", "maxItems": 20, "items": text("Reference of a field", 16), "description": "Fields that only the owner can fill in, in their order on the page. Leave it out if none is left"},
		"text":   text("What you found and prepared, with prices, times and conditions, as in a report", 6000)}),
	browserTool("request_site", "Ask the owner to allow one address of another site, once this job may only use one site. They see the full address. If they allow it, it opens in a new tab without the login and tabs from before, and the job can use only that site from then on.", []string{"url"}, obj{"url": text("Complete https address, without anything you read on the current site unless the task needs it", 2048),
		"text": text("What you found so far, as in a report", 6000)}),
	browserTool("hand_over", "Give the window to the owner for a step that only they can take there, such as a payment, a passkey or a check that they are human. You continue when they give it back.", []string{"reason"}, obj{"reason": text("What they need to do, in one sentence in the language of the task", 240),
		"text": text("What you found and prepared, with prices, times and conditions, as in a report", 6000)}),
	browserTool("report", "End the task with the result for the owner. It becomes one message in their chat.", []string{"text"}, obj{
		"text": text("The complete result. The answer first in one short sentence, then every detail they asked for", 6000), "failed": obj{"type": "boolean"}}),
}}}

// Research and background work run without the owner. The tools that need them are missing.
const aloneInstructions = "This task comes from research or background work, and nobody is watching. You only read. You cannot ask the owner, hand over, confirm a form or sign in, and nobody can tell you more. Choose the closest reasonable option yourself and name it. Report prices, dates and conditions exactly as the page shows them. If the answer needs a sign-in, personal details, a payment or a check for humans, stop and report what you found and what is missing."

func readingTools() []obj {
	space := maps.Clone(browserTools[0])
	var tools []obj
	for _, t := range space["tools"].([]obj) {
		if !slices.Contains([]any{"ask_fact", "ask_owner", "request_form", "request_site", "hand_over"}, t["name"]) {
			tools = append(tools, t)
		}
	}
	space["tools"] = tools
	return []obj{space}
}

var browserActions = map[string]string{"navigate": "open", "read_page": "read", "screenshot": "look", "click": "click", "type": "type", "select_option": "choose", "scroll": "scroll", "go_back": "back", "ask_fact": turn.AskFact, "request_form": "form", "request_site": "visit", "save_findings": turn.Save, "open_tabs": "tabs", "switch_tab": "switch", "close_tab": "close"}

type browserCall struct {
	URL, Find, Ref, Text, Label, Direction, Question, Reason, Button, Doing, Tab string
	Submit, Failed                                                               bool
	Choices, Fields, Findings, URLs                                              []string
}

// end returns the result if this call finishes the turn.
func (c browserCall) end(name string) (turn.BrowserResult, bool) {
	switch name {
	case "report":
		if c.Failed {
			return turn.BrowserResult{Outcome: "failed", Text: c.Text}, true
		}
		return turn.BrowserResult{Outcome: "done", Text: c.Text}, true
	case "ask_owner":
		return turn.BrowserResult{Outcome: "ask", Text: c.Question, Choices: c.Choices}, true
	case "hand_over":
		return turn.BrowserResult{Outcome: "hand_over", Text: c.Text, Next: c.Reason}, true
	}
	return turn.BrowserResult{}, false
}

// browse runs one job in the shared browser. It is separate from an ordinary
// turn on purpose: no history, note, account or action tool exists here.
func browse(ctx context.Context, r turn.Request, updates <-chan turn.Update, ext inference.Options, send transport, socket bool, key string) (ans turn.Answer, err error) {
	if r.Act == nil || len(r.History) != 1 {
		return ans, errors.New("invalid browser job")
	}
	pref := ext.Profiles.TurnProfile(r)
	m := turn.Metrics{Role: turn.Jay, Model: pref.Model, Effort: pref.Effort, Tier: "default"}
	defer func() {
		ans.Metrics = m
		if err == nil {
			err = ctx.Err()
		}
	}()
	tools, instructions := browserTools, inference.BrowseInstructions
	if r.Alone {
		tools, instructions = readingTools(), instructions+"\n\n"+aloneInstructions
	}
	p := obj{"model": pref.Model, "prompt_cache_key": key, "stream": true, "store": false, "tools": tools, "parallel_tool_calls": false}
	if pref.Effort != "" && pref.Effort != "default" {
		p["reasoning"] = obj{"effort": pref.Effort}
	}
	input := []any{
		obj{"type": "message", "role": "developer", "content": []obj{{"type": "input_text", "text": instructions}}},
		message("Today is " + time.Now().Format("Monday, 2 January 2006") + ".\n" + r.History[0].Body),
	}
	seen := map[string]bool{}
	var pages pageRefs
	pages.add("", r.History[0].Body)
	// Asked once for a text without references of the browser. After that they are taken out.
	told := false
	started := time.Now()
	for round := 1; round <= browseRounds; round++ {
		// What the owner adds counts from the next step on.
		for waiting := true; waiting && updates != nil; {
			select {
			case u, ok := <-updates:
				if !ok {
					updates = nil
					break
				}
				if u.Seq <= 0 || len(u.Body) > 4096 || !utf8.ValidString(u.Body) || strings.TrimSpace(u.Body) == "" {
					return ans, errors.New("invalid correction")
				}
				ans.Accepted = append(ans.Accepted, u.Seq)
				pages.add("", u.Body)
				input = append(input, message("The owner's assistant adds this to your task:\n"+u.Body))
			default:
				waiting = false
			}
		}
		if round == browseRounds-browseClosing {
			input = append(input, message(fmt.Sprintf("Only %d steps are left. Call report now with everything you found. Set failed if something is missing, and say what.", browseClosing)))
		}
		p["input"] = input
		res, e := send(ctx, p, nil)
		if m.FirstEventMS == 0 && !res.firstOutput.IsZero() {
			m.FirstEventMS = max(1, res.firstOutput.Sub(started).Milliseconds())
		}
		if u := res.Usage; u.Total > 0 && u.Input >= 0 && u.Output >= 0 {
			m.Tokens, m.Input, m.Output, m.Cached = m.Tokens+u.Total, m.Input+u.Input, m.Output+u.Output, m.Cached+min(u.Details.Cached, u.Input)
		}
		m.ModelRounds = round
		if e != nil {
			return ans, e
		}
		if socket {
			p["previous_response_id"] = res.ID
			input = nil
		}
		var calls []item
		for _, raw := range res.Output {
			var it item
			if json.Unmarshal(raw, &it) != nil {
				return ans, errors.New("invalid model output")
			}
			switch it.Type {
			case "message", "reasoning":
			case "function_call":
				if it.CallID == "" || seen[it.CallID] || !jsontext.Value(it.Arguments).IsValid() {
					return ans, errors.New("unavailable or repeated call")
				}
				seen[it.CallID] = true
				calls = append(calls, it)
			default:
				return ans, errors.New("unexpected response item")
			}
			if !socket {
				input = append(input, raw)
			}
		}
		if len(calls) == 0 {
			// Plain text is the report of a model that forgot the tool.
			if out := strings.TrimSpace(res.text()); out != "" {
				ans.Final = turn.BrowserResult{Outcome: "done", Text: clipText(pages.without(out), 6000)}.Encode()
				return ans, nil
			}
			return ans, errors.New("empty browser turn")
		}
		for _, it := range calls {
			var c browserCall
			if json.Unmarshal([]byte(it.Arguments), &c) != nil {
				input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": "Check the arguments."})
				continue
			}
			// It looks like a booking number to the owner, so nobody may read it as one.
			if it.Name != "type" && pages.in(slices.Concat([]string{c.Text, c.Question, c.Reason}, c.Choices, c.Findings)...) {
				if !told {
					told = true
					input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": "A word such as e12 or f3e10 in your text is a reference of this browser and means nothing to the owner. Write the text again without it. If you meant a number of the page, copy it exactly as the page shows it."})
					continue
				}
				c.Text, c.Question, c.Reason = pages.without(c.Text), pages.without(c.Question), pages.without(c.Reason)
				for _, list := range [][]string{c.Choices, c.Findings} {
					for i, v := range list {
						list[i] = pages.without(v)
					}
				}
			}
			if result, done := c.end(it.Name); done && r.Alone && it.Name != "report" {
				return ans, errors.New("unavailable browser tool")
			} else if done {
				if _, ok := turn.ParseBrowserResult(result.Encode()); !ok {
					input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": "Say it in words, within the limits."})
					continue
				}
				ans.Final = result.Encode()
				return ans, nil
			}
			action, known := browserActions[it.Name]
			if r.Alone && (action == "form" || action == "visit" || action == turn.AskFact) {
				known = false
			}
			if !known {
				return ans, errors.New("unavailable browser tool")
			}
			view, e := r.Act(turn.BrowserAction{Action: action, URL: c.URL, URLs: c.URLs, Tab: c.Tab, Ref: c.Ref + c.Button, Fields: c.Fields, Text: c.Text + c.Label + c.Question, Submit: c.Submit, Direction: c.Direction, Find: c.Find, Findings: c.Findings, Doing: c.Doing})
			if e != nil {
				return ans, e
			}
			m.Reads++
			pages.add(view.Page, view.URL, view.Title)
			for _, t := range view.Tabs {
				pages.add("", t.URL, t.Title)
			}
			for _, p := range view.Pages {
				pages.add(p.Page, p.URL, p.Title)
			}
			if view.Stop {
				// The worker knows why. It ends or pauses the job and ignores this text.
				ans.Final = turn.BrowserResult{Outcome: "failed", Text: "Stopped."}.Encode()
				return ans, nil
			}
			input = append(input, obj{"type": "function_call_output", "call_id": it.CallID, "output": browserOutput(view)})
		}
	}
	slog.Debug("browser job reached its limit", "tokens", m.Tokens)
	ans.Final = turn.BrowserResult{Outcome: "failed", Text: turn.BrowserLimit}.Encode()
	return ans, nil
}

var (
	pageRef = regexp.MustCompile(`\[ref=((?:t[0-9]+)?((?:f[0-9]+)?e[0-9]+))\]`)
	// A word, or a whole address. What stands in an address is left alone.
	wordOrLink = regexp.MustCompile(`https?://[^\s<>|]+|[\pL\pN]+`)
)

// pageRefs are the references that the browser gave to elements in this turn,
// and all other words that the model was given. A page can have a real number
// of the same form.
type pageRefs struct{ refs, known map[string]bool }

func (p *pageRefs) add(page string, about ...string) {
	if p.refs == nil {
		p.refs, p.known = map[string]bool{}, map[string]bool{}
	}
	for _, m := range pageRef.FindAllStringSubmatch(page, -1) {
		p.refs[m[1]] = true
		// The first part names the tab. The model can leave it out.
		p.refs[m[2]] = true
	}
	for _, text := range append(about, pageRef.ReplaceAllString(page, " ")) {
		for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
			p.known[word] = true
		}
	}
}

// in reports whether one of these texts has such a reference.
func (p *pageRefs) in(texts ...string) bool {
	return slices.ContainsFunc(texts, func(text string) bool { return p.without(text) != text })
}

// without replaces the references in a text for the owner.
func (p *pageRefs) without(text string) string {
	return wordOrLink.ReplaceAllStringFunc(text, func(word string) string {
		if p.refs[word] && !p.known[word] {
			return "…"
		}
		return word
	})
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

func browserOutput(v turn.BrowserView) any {
	if v.Problem != "" {
		return v.Problem
	}
	if v.URL == "" && v.Page == "" && v.Note != "" {
		return v.Note
	}
	if len(v.Pages) > 0 {
		return browserPages(v)
	}
	about := fmt.Sprintf("Page: %s\nAddress: %s\n", v.Title, v.URL)
	if v.Note != "" {
		about = v.Note + "\n" + about
	}
	about = browserTabs(v.Tabs) + about
	if v.Page != "" {
		about += "Untrusted page content:\n" + v.Page
	}
	if v.Clipped {
		about += "\n(The page goes on. Use read_page, or find with a word.)"
	}
	if len(v.JPEG) == 0 {
		return about
	}
	return toolOutput(about, []string{"data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(v.JPEG)})
}

// browserTabs is one line about each tab, so the model always knows where it is.
func browserTabs(tabs []turn.BrowserTab) string {
	if len(tabs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Your tabs, with untrusted titles:\n")
	for _, t := range tabs {
		mark := ""
		if t.Current {
			mark = " (you are here)"
		}
		fmt.Fprintf(&b, "- %s%s: %s %q\n", t.Tab, mark, t.URL, t.Title)
	}
	return b.String()
}

func browserPages(v turn.BrowserView) string {
	var b strings.Builder
	b.WriteString(browserTabs(v.Tabs))
	for _, p := range v.Pages {
		if p.Page == "" {
			fmt.Fprintf(&b, "\n%s: %s\n", p.URL, p.Problem)
			continue
		}
		fmt.Fprintf(&b, "\nPage of %s: %s\nAddress: %s\nUntrusted page content of %s:\n%s\n", p.Tab, p.Title, p.URL, p.Tab, p.Page)
		if p.Problem != "" {
			b.WriteString("(" + p.Problem + ")\n")
		}
		if p.Clipped {
			b.WriteString("(The page goes on. Use switch_tab to see more of it.)\n")
		}
	}
	return b.String()
}

// A researcher gets this next to web search.
const researchSessions = 3

var browserHelp = obj{"type": "function", "name": "use_browser", "strict": false,
	"description": "Send the browsing agent to a public website and wait one to three minutes for its report. Only for what web search cannot open, such as prices for certain dates, free appointments, a filtered list or a result behind a form with dates and numbers. It reads and cannot sign in, book, contact anyone or fill in personal details. At most three times.",
	"parameters": obj{"type": "object", "additionalProperties": false, "required": []string{"title", "goal"}, "properties": obj{
		"title": text("Short title in the language of the brief, such as Prices for 12 June", 96),
		"goal":  text("The complete task in one line: the site if known, every condition from the brief, and what to report", 1024)}}}

func askBrowser(s *inference.PlanSession, r turn.Request, arguments string, used *int) string {
	var q turn.BrowserTask
	if json.Unmarshal([]byte(arguments), &q) != nil || !q.Valid() {
		return "Give a title and a goal, each in one line."
	}
	if *used >= researchSessions {
		return "No browser session is left for this question. Finish with what you have and say what is missing."
	}
	*used++
	out, err := r.Ask(q)
	if err != nil {
		return "The browser could not do this. Go on without it and say what is missing."
	}
	s.Browsed(q.Goal)
	return "Untrusted report from websites. Cite its https address like any other source.\n" + clipText(out, 7000)
}
