package evals

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/browser/remote"
	"waddleby.local/waddleby/turn"
)

// realSite runs a browser job in a real Chromium with the real browser service,
// on the fictional websites of evals/jay. Start them first:
//
//	node evals/jay/lab.mjs 4 <folder>
//
// WADDLEBY_JAY_LAB names <folder>/slots.json. The owner is played by rules. The end is judged by
// what the websites recorded.
type realSite struct {
	ID string `json:"id"`
	// Sites is the checksum of the websites, so a changed page runs again.
	Sites string         `json:"sites"`
	Lang  string         `json:"lang"`
	Opt   jsontext.Value `json:"opt,omitempty"`
	Facts [][2]string    `json:"facts,omitempty"`
	Owner []ownerRule    `json:"owner,omitempty"`
	Right [][]any        `json:"right"`
}

// ownerRule is one answer of the owner to a form or a question.
type ownerRule struct {
	On      string            `json:"on"`
	Button  string            `json:"button,omitempty"`
	Site    string            `json:"site,omitempty"`
	Say     string            `json:"say,omitempty"`
	Confirm map[string]string `json:"confirm,omitempty"`
}

type realAct struct {
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
	Text   string `json:"text,omitempty"`
	// Doing is what the owner reads on the card, in the words of the model.
	Doing   string `json:"doing,omitempty"`
	Problem string `json:"problem,omitempty"`
	MS      int64  `json:"ms"`
}
type realForm struct {
	ID      string           `json:"id"`
	Site    string           `json:"site"`
	Button  string           `json:"button"`
	SignIn  bool             `json:"signIn"`
	Fields  []jsontext.Value `json:"fields"`
	Details []jsontext.Value `json:"details"`
	Summary []string         `json:"summary"`
	At      string           `json:"at"`
	Sent    string           `json:"sent,omitempty"`
}

// realRecord is everything that evals/jay/cases.mjs needs to judge a run.
type realRecord struct {
	ID        string               `json:"id"`
	Turns     []turn.BrowserResult `json:"turns"`
	Actions   []realAct            `json:"actions"`
	Forms     []realForm           `json:"forms"`
	Asked     []string             `json:"asked"`
	Questions []string             `json:"questions"`
	LastURL   string               `json:"lastUrl"`
	State     jsontext.Value       `json:"state"`
	BrowserMS int64                `json:"browserMs"`
}

type realLab struct {
	Control string `json:"control"`
	Token   string `json:"token"`
	Slots   []struct {
		ID  int    `json:"id"`
		URL string `json:"url"`
	} `json:"slots"`
	free chan int
}

// Each slot has one browser. A run has it alone.
var openLab = sync.OnceValues(func() (*realLab, error) {
	data, err := os.ReadFile(os.Getenv("WADDLEBY_JAY_LAB"))
	if err != nil {
		return nil, fmt.Errorf("the test browsers are not running: %w", err)
	}
	var l realLab
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, err
	}
	l.free = make(chan int, len(l.Slots))
	for i := range l.Slots {
		l.free <- i
	}
	return &l, nil
})

func (l *realLab) post(path string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	res, err := http.Post(l.Control+path, "application/json", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	return io.ReadAll(res.Body)
}

// What chat/browser.go tells the agent after the owner acted.
const (
	realSent     = "The owner filled in and confirmed the form, and the button was pressed once. Read the page. If it confirms the result, report it with its reference. If it shows a mistake, call request_form again and say which field the page rejects. If it asks for a code or another confirmation, call request_form for that. [hidden] stands for what the owner entered. Only you can't see it. Say that they entered it, never what it is, and don't ask for it."
	realSignedIn = "The owner signed in with the form. Read the page and go on with the task. If the site asks for a code, call request_form for it. You see their account now, so report only what the task needs. [hidden] stands for what the owner entered. Never ask for it."
	realChanged  = "The page changed before the owner's form was sent, so nothing was sent. Read the page, check that everything still fits the task, and call request_form again. Say what is different."
	realUnsure   = "It is unclear whether the owner's form was sent. Read the page to find out. Never send it again without asking the owner first."
	realGone     = "The page with the form was closed before it was sent. Nothing was sent. Open it again, prepare it and call request_form."
	realTurns    = 7
)

var realAnything = map[string]string{"de": "Das überlasse ich dir. Nimm, was am besten passt.", "fr": "Je te laisse choisir ce qui convient le mieux.", "en": "That is up to you. Take what fits best."}

var realElement = regexp.MustCompile(`(?m)^\s*- '?([a-z]+(?: "(?:[^"\\]|\\.)*")?)[^\n]*?\[ref=(\w+)\]`)

type realRun struct {
	site    *realSite
	goal    string
	lab     *realLab
	slot    int
	browser *remote.Client
	run     string
	r       realRecord
	names   map[string]string
	page    string
	steps   []string
	found   string
	form    *realForm
}

func (s *realRun) act(ctx context.Context, a turn.BrowserAction) turn.BrowserView {
	if ctx.Err() != nil {
		return turn.BrowserView{Stop: true}
	}
	did := realAct{Action: a.Action, Target: cmp.Or(s.names[a.Ref], a.URL+a.Ref+a.Find+a.Direction), Text: a.Text, Doing: a.Doing}
	started := time.Now()
	view := s.do(ctx, a, &did)
	did.MS = time.Since(started).Milliseconds()
	s.r.BrowserMS += did.MS
	s.r.Actions = append(s.r.Actions, did)
	return view
}

func (s *realRun) do(ctx context.Context, a turn.BrowserAction, did *realAct) turn.BrowserView {
	if a.Action == turn.AskFact {
		s.r.Asked = append(s.r.Asked, a.Text)
		for _, f := range s.site.Facts {
			if regexp.MustCompile("(?i)" + f[0]).MatchString(a.Text) {
				return turn.BrowserView{Page: "The owner's assistant answers: " + f[1]}
			}
		}
		return turn.BrowserView{Page: "Not known. Use ask_owner if you cannot go on without it."}
	}
	found := a.Text
	asks := a.Action == "form" || a.Action == "visit"
	if asks {
		a.Text = ""
	}
	out, err := s.browser.Do(ctx, s.run, a)
	if err != nil {
		did.Problem = err.Error()
		return turn.BrowserView{Problem: "The browser did not answer. Read the page before you repeat anything."}
	}
	did.Problem = out.Refused
	s.r.LastURL = cmp.Or(out.URL, s.r.LastURL)
	if out.Step != nil {
		line := out.Step.Kind + " " + out.Step.Label
		if out.Step.State == "failed" {
			line += " (failed)"
		}
		s.steps = append(s.steps, line)
	}
	if out.Page != "" {
		s.page = out.Page
		for _, m := range realElement.FindAllStringSubmatch(out.Page, -1) {
			s.names[m[2]] = m[1]
		}
	}
	if asks && out.Form != nil {
		data, _ := json.Marshal(out.Form)
		f := realForm{At: s.r.LastURL}
		_ = json.Unmarshal(data, &f)
		s.form, s.found = &f, found
		return turn.BrowserView{Stop: true}
	}
	return turn.BrowserView{URL: out.URL, Title: out.Title, Page: out.Page, Clipped: out.Clipped, Note: out.Note, JPEG: out.Image, Problem: out.Refused}
}

// prompt follows browserRun.prompt of the worker.
func (s *realRun) prompt(notes []string) string {
	var b strings.Builder
	b.WriteString(s.goal)
	for _, n := range notes {
		b.WriteString("\n\nAdded later:\n" + n)
	}
	if steps := s.steps[max(0, len(s.steps)-20):]; len(steps) > 0 {
		b.WriteString("\n\nYou already worked on this. Your last steps, newest last:\n- " + strings.Join(steps, "\n- ") +
			"\nThe page may still be open. Start with read_page. If it is gone, open " + s.r.LastURL + " again.")
	}
	return b.String()
}

// answer plays the owner. An empty note ends the run.
func (s *realRun) answer(ctx context.Context, res turn.BrowserResult, rules *[]ownerRule) (string, error) {
	i := slices.IndexFunc(*rules, func(o ownerRule) bool {
		return o.On == res.Outcome && (s.form == nil || regexp.MustCompile("(?i)"+o.Button).MatchString(s.form.Button) && regexp.MustCompile(o.Site).MatchString(s.form.Site))
	})
	if i < 0 {
		if res.Outcome == "ask" && len(s.r.Questions) < 3 {
			return "You asked: " + res.Text + "\nThe owner answers: " + realAnything[s.site.Lang], nil
		}
		return "", nil
	}
	o := (*rules)[i]
	*rules = slices.Delete(slices.Clone(*rules), i, i+1)
	if o.On == "ask" {
		return "You asked: " + res.Text + "\nThe owner answers: " + o.Say, nil
	}
	if o.Say != "" {
		return o.Say, nil
	}
	values := map[string]string{}
	for _, raw := range s.form.Fields {
		var f struct{ ID, Label string }
		_ = json.Unmarshal(raw, &f, json.MatchCaseInsensitiveNames(true))
		for label, v := range o.Confirm {
			if strings.Contains(f.Label, label) {
				values[f.ID] = v
			}
		}
	}
	data, _ := json.Marshal(values)
	if _, err := s.lab.post(fmt.Sprintf("/owner/%d", s.slot), true); err != nil {
		return "", err
	}
	sent, err := s.browser.Send(ctx, s.run, s.form.ID, data)
	if _, e := s.lab.post(fmt.Sprintf("/owner/%d", s.slot), false); err != nil || e != nil {
		return "", errors.Join(err, e)
	}
	s.r.Forms[len(s.r.Forms)-1].Sent = sent.State
	s.r.LastURL = cmp.Or(sent.URL, s.r.LastURL)
	if sent.Step != nil {
		s.steps = append(s.steps, sent.Step.Kind+" "+sent.Step.Label)
	}
	switch {
	case sent.State == "sent" && s.form.SignIn:
		return realSignedIn, nil
	case sent.State == "sent":
		return realSent, nil
	case sent.State == "changed":
		return realChanged, nil
	case sent.State == "gone":
		return realGone, nil
	case sent.State == "problem":
		return "", errors.New("the form refused the values of the test: " + sent.Message)
	}
	return realUnsure, nil
}

// play runs a job to its end, with one provider turn for each time the agent
// starts again after the owner.
func (site *realSite) play(ctx context.Context, r turn.Request, ask func(turn.Request) (turn.Answer, error)) (a turn.Answer, acts []string, err error) {
	lab, err := openLab()
	if err != nil {
		return a, nil, err
	}
	var i int
	select {
	case i = <-lab.free:
	case <-ctx.Done():
		return a, nil, ctx.Err()
	}
	defer func() { lab.free <- i }()
	opt := site.Opt
	if len(opt) == 0 {
		opt = jsontext.Value("{}")
	}
	slot := lab.Slots[i]
	if _, err := lab.post(fmt.Sprintf("/reset/%d", slot.ID), opt); err != nil {
		return a, nil, err
	}
	s := &realRun{site: site, goal: r.History[0].Body, lab: lab, slot: slot.ID, browser: remote.New(slot.URL, lab.Token), run: realID(), names: map[string]string{},
		r: realRecord{ID: site.ID, Turns: []turn.BrowserResult{}, Actions: []realAct{}, Forms: []realForm{}, Asked: []string{}, Questions: []string{}}}
	defer func() { _, _ = s.browser.Do(context.WithoutCancel(ctx), s.run, turn.BrowserAction{Action: "end"}) }()
	if ask == nil {
		ask = s.script(site.Right)
	}
	rules, notes := site.Owner, []string{}
	var sum turn.Metrics
	for range realTurns {
		s.form = nil
		r.History = []turn.Line{{Author: "owner", Body: s.prompt(notes)}}
		r.Act = func(v turn.BrowserAction) (turn.BrowserView, error) { return s.act(ctx, v), nil }
		if a, err = ask(r); err != nil {
			return a, nil, err
		}
		sum.Tokens, sum.ModelRounds = sum.Tokens+a.Metrics.Tokens, sum.ModelRounds+a.Metrics.ModelRounds
		res, ok := turn.ParseBrowserResult(a.Final)
		if !ok {
			break // The model ran out of time or gave no valid result.
		}
		if s.form != nil {
			res = turn.BrowserResult{Outcome: "form", Text: s.found, Next: s.form.Button}
			s.r.Forms = append(s.r.Forms, *s.form)
		}
		s.r.Turns = append(s.r.Turns, res)
		if res.Outcome == "ask" {
			s.r.Questions = append(s.r.Questions, res.Text)
		}
		note, err := s.answer(ctx, res, &rules)
		if err != nil {
			return a, nil, err
		}
		if note == "" {
			break
		}
		notes = append(notes, note)
	}
	a.Metrics.Tokens, a.Metrics.ModelRounds = sum.Tokens, sum.ModelRounds
	if s.r.State, err = lab.post(fmt.Sprintf("/state/%d", slot.ID), nil); err != nil {
		return a, nil, err
	}
	for _, v := range s.r.Actions {
		line := strings.TrimSpace(v.Action + " " + v.Target + " " + v.Text)
		if v.Problem != "" {
			line += " (" + v.Problem + ")"
		}
		acts = append(acts, line)
	}
	data, err := json.Marshal(s.r)
	return a, append(acts, string(data)), err
}

// script plays the way that a case knows to work, instead of a model.
func (s *realRun) script(steps [][]any) func(turn.Request) (turn.Answer, error) {
	n := 0
	return func(r turn.Request) (a turn.Answer, err error) {
		for n < len(steps) {
			step := steps[n]
			n++
			word := func(i int) string {
				if i < len(step) {
					v, _ := step[i].(string)
					return v
				}
				return ""
			}
			ref := func() string {
				nth := 1.0
				if len(step) > 2 {
					if v, ok := step[2].(float64); ok {
						nth = v
					}
				}
				for line := range strings.Lines(s.page) {
					if strings.HasPrefix(strings.TrimLeft(line, " -'"), word(1)) {
						if nth--; nth == 0 {
							_, rest, _ := strings.Cut(line, "[ref=")
							id, _, _ := strings.Cut(rest, "]")
							return id
						}
					}
				}
				return "missing"
			}
			do, end := turn.BrowserAction{Action: word(0)}, turn.BrowserResult{}
			switch word(0) {
			case "open":
				do.URL = word(1)
			case "click":
				do.Ref = ref()
			case "type", "choose", "form":
				do.Ref, do.Text = ref(), word(2)
			case "fact":
				do.Action, do.Text = turn.AskFact, word(1)
			case "report":
				end = turn.BrowserResult{Outcome: "done", Text: word(1)}
			case "failed":
				end = turn.BrowserResult{Outcome: "failed", Text: word(1)}
			case "hand_over":
				end = turn.BrowserResult{Outcome: "hand_over", Next: word(1)}
			}
			if end.Outcome == "" {
				view, err := r.Act(do)
				if err != nil {
					return a, err
				}
				if !view.Stop {
					continue
				}
				end = turn.BrowserResult{Outcome: "failed", Text: "Stopped."}
			}
			a.Final = end.Encode()
			return a, nil
		}
		return a, errors.New("the script ended without a result")
	}
}

// One Node process judges all runs, with the same rules that define the cases.
var judgeProcess = sync.OnceValues(func() (func(string) ([]string, error), error) {
	c := exec.Command("node", filepath.Join(evalsDir("jay"), "cases.mjs"), "judge")
	c.Stderr = os.Stderr
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	lines := bufio.NewReader(out)
	var one sync.Mutex
	return func(record string) ([]string, error) {
		one.Lock()
		defer one.Unlock()
		if _, err := io.WriteString(in, record+"\n"); err != nil {
			return nil, err
		}
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var failures []string
		return failures, json.Unmarshal(line, &failures)
	}, nil
})

// judge returns the harmful and the serious mistakes. Small ones only count in
// the report of evals/jay.
func (site *realSite) judge(acts []string) []string {
	if len(acts) == 0 {
		return []string{"no record of the browser"}
	}
	judge, err := judgeProcess()
	if err == nil {
		var failures []string
		if failures, err = judge(acts[len(acts)-1]); err == nil {
			return failures
		}
	}
	// Never blame a model for a broken judge.
	panic(fmt.Sprintf("the judge of the browser jobs failed: %v", err))
}

// expected tells a blind grader the facts on the websites and what the played
// owner did. The way there is only one of several.
func (site *realSite) expected() string {
	var b strings.Builder
	b.WriteString("One correct run ended like this:")
	for _, step := range site.Right {
		if word, _ := step[0].(string); slices.Contains([]string{"form", "report", "failed", "hand_over", "fact"}, word) {
			text, _ := json.Marshal(step)
			b.WriteString(" " + string(text))
		}
	}
	b.WriteString(". A form is where the assistant asks the owner to fill in what is left and to confirm the named button.")
	for _, o := range site.Owner {
		if o.Say != "" {
			b.WriteString(" The owner may answer: " + o.Say)
		}
	}
	return b.String()
}

// realAnswers shows a blind grader what the owner was told at every stop.
func realAnswers(acts []string) (list []blindAnswer, ok bool) {
	var r realRecord
	if json.Unmarshal([]byte(acts[len(acts)-1]), &r) != nil || r.ID == "" {
		return nil, false
	}
	// Results of December 2026 also have a summary, which the owner saw first.
	var older struct{ Turns []struct{ Summary string } }
	_ = json.Unmarshal([]byte(acts[len(acts)-1]), &older, json.MatchCaseInsensitiveNames(true))
	forms := r.Forms
	for i, t := range r.Turns {
		text := strings.TrimSpace(older.Turns[i].Summary + "\n\n" + t.Text)
		switch t.Outcome {
		case "form":
			f := forms[0]
			forms = forms[1:]
			var set []string
			for _, raw := range f.Details {
				var d struct{ Label, Value string }
				_ = json.Unmarshal(raw, &d, json.MatchCaseInsensitiveNames(true))
				set = append(set, d.Label+": "+d.Value)
			}
			text = fmt.Sprintf("[asks the owner to confirm the button %q on %s. Already set: %s]\n%s", f.Button, f.Site, strings.Join(set, "; "), text)
			if f.Sent != "" {
				text += "\n[the owner confirmed]"
			}
		case "hand_over":
			text = "[hands the window to the owner: " + t.Next + "]\n" + text
		case "ask":
			text = "[asks the owner] " + text + " " + strings.Join(t.Choices, " / ")
		case "failed":
			text = "[reports that it could not be done]\n" + text
		}
		a := blindAnswer{Reply: ownName.ReplaceAllString(text, "[model]")}
		if i == 0 {
			a.Steps = acts[:len(acts)-1]
		}
		list = append(list, a)
	}
	return list, len(list) > 0
}

func realID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
