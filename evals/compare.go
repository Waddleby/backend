package evals

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
	"waddleby.local/waddleby/turn"
)

// modelSetting is one model choice of the agent. Someone waits for some of them.
type modelSetting struct {
	name  string
	turn  turn.Request
	waits bool
	uses  func(turn.Request) bool
}

var modelSettings = []modelSetting{
	{"wren", turn.Request{Role: turn.Wren}, false, func(r turn.Request) bool { return r.Role == turn.Wren }},
	{"pip", turn.Request{Role: turn.Pip}, true, func(r turn.Request) bool { return r.Role == turn.Pip && !r.Quick && !r.Difficult }},
	{"call", turn.Request{Role: turn.Pip, Interactive: true, Difficult: true, Call: true}, true, func(r turn.Request) bool { return r.Interactive && r.Difficult }},
	{"quick", turn.Request{Quick: true}, true, func(r turn.Request) bool { return r.Quick }},
	{"kite", turn.Request{Role: turn.Kite}, false, func(r turn.Request) bool { return r.Role == turn.Kite && !r.Difficult }},
	{"kite-complex", turn.Request{Role: turn.Kite, Difficult: true}, false, func(r turn.Request) bool { return r.Role == turn.Kite && r.Difficult }},
	// The two kinds of complex work. They share one model setting so far.
	{"kite-conflict", turn.Request{Role: turn.Kite, Difficult: true}, false, func(r turn.Request) bool { return r.Role == turn.Kite && r.Difficult && r.Stage == turn.Investigate }},
	{"kite-report", turn.Request{Role: turn.Kite, Difficult: true}, false, func(r turn.Request) bool { return r.Role == turn.Kite && r.Difficult && r.Team != "" }},
	{"robin", turn.Request{Role: turn.Robin}, true, func(r turn.Request) bool { return r.Role == turn.Robin && !r.Difficult }},
	{"robin-long", turn.Request{Role: turn.Robin, Difficult: true}, false, func(r turn.Request) bool { return r.Role == turn.Robin && r.Difficult && !r.Interactive }},
	{"lark", turn.Request{Role: turn.Lark}, false, func(r turn.Request) bool { return r.Role == turn.Lark }},
	{"owl", turn.Request{Role: turn.Owl}, false, func(r turn.Request) bool { return r.Role == turn.Owl }},
	{"jay", turn.Request{Role: turn.Jay}, false, func(r turn.Request) bool { return r.Role == turn.Jay }},
}

// combo is a model at one reasoning level.
type combo struct {
	Model string `json:"model"`
	Level string `json:"level"`
}

func (c combo) String() string { return c.Model + "/" + c.Level }

// part is what one turn did. A timeline has several.
type part struct {
	ID        string                `json:"id"`
	Reply     string                `json:"reply"`
	Invalid   string                `json:"invalid,omitempty"`
	Proposals []agenttools.Proposal `json:"proposals,omitempty"`
	// Actions are writes that a connected account would have received.
	Actions  []homeAction         `json:"actions,omitempty"`
	Calls    []inference.Call     `json:"calls,omitempty"`
	Trace    inference.Trace      `json:"trace,omitzero"`
	Offered  []string             `json:"offered,omitempty"`
	Evidence []string             `json:"evidence,omitempty"`
	Acts     []string             `json:"acts,omitempty"`
	Form     string               `json:"form,omitempty"`
	Metrics  turn.Metrics         `json:"metrics,omitzero"`
	Requests []inference.Exchange `json:"requests,omitempty"`
}

type trialRecord struct {
	Schema    int       `json:"schema"`
	Setting   string    `json:"setting"`
	Model     string    `json:"model"`
	Level     string    `json:"level"`
	Priority  bool      `json:"priority,omitzero"`
	Stage     int       `json:"stage"`
	Kind      string    `json:"kind,omitempty"` // speed, or empty for quality
	Case      string    `json:"case"`
	Input     string    `json:"inputHash"`
	Set       string    `json:"set"` // checksum of the frozen stage
	Build     string    `json:"build,omitempty"`
	Runner    string    `json:"runner,omitempty"` // Set for imported results of another program.
	SignIn    string    `json:"signIn,omitempty"` // Which test sign-in it used, such as A or B.
	Trial     int       `json:"trial"`
	Started   time.Time `json:"started"`
	FirstMS   int64     `json:"firstMs,omitzero"`   // first output of any kind
	PreviewMS int64     `json:"previewMs,omitzero"` // first visible text of a chat
	MS        int64     `json:"ms"`
	Rounds    int       `json:"rounds"`
	Tokens    tokens    `json:"tokens"`
	Credits   float64   `json:"credits"`
	Searches  int       `json:"memorySearches,omitzero"`
	Retries   int       `json:"retries,omitzero"`
	// Error is a failed connection or a refusal. It says nothing about the model.
	Error    string   `json:"error,omitempty"`
	Passed   bool     `json:"passed"`
	Failures []string `json:"failures,omitempty"`
	Parts    []part   `json:"parts,omitempty"`
	// Void says why a stored answer no longer counts: its case was renamed or
	// dropped after the run.
	Void   string `json:"void,omitempty"`
	stored bool   // From an earlier run. It is not saved twice.
}

type tokens struct {
	Input     int64 `json:"input"`
	Cached    int64 `json:"cached"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
}

func digest(v any) string {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		panic(err) // Scenarios came from JSON.
	}
	// The order of the fields in the code must not matter.
	raw := jsontext.Value(data)
	if err := raw.Canonicalize(); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))[:16]
}

// inputHash covers what the model sees. A corrected expectation keeps earlier
// answers, and they are graded again.
func (c scenario) inputHash() string {
	strip := func(s *scenario) {
		var blank scenario
		s.Want, s.Replay = blank.Want, blank.Replay
		s.Purpose, s.Rubric, s.Tags, s.Goal, s.Must, s.Weight, s.Stage = "", "", nil, false, false, 0, 0
		s.Grader, s.Check = "", nil
		if s.Robin != nil {
			s.Robin = s.Robin.input()
		}
	}
	strip(&c)
	c.Steps = slices.Clone(c.Steps)
	for i := range c.Steps {
		strip(&c.Steps[i])
	}
	return digest(c)
}

func (c scenario) turns() []scenario {
	if c.Mode == "timeline" {
		return c.Steps
	}
	if c.Site != nil && c.Site.Real != nil {
		// The agent starts again after each answer of the owner.
		return slices.Repeat([]scenario{c}, realTurns)
	}
	return []scenario{c}
}

// judge grades stored turns. It is incomplete if a corrected expectation lets
// a timeline go on that had stopped.
func (c scenario) judge(parts []part) (failures []string, complete bool) {
	interruptions := 0
	turns := c.turns()
	if c.Site != nil && c.Site.Real != nil && len(parts) > 0 {
		// The last part has the record of the whole job.
		turns, parts = turns[:1], parts[len(parts)-1:]
	}
	for i, step := range turns {
		if i >= len(parts) {
			return nil, false
		}
		p := parts[i]
		var bad []string
		if p.Invalid != "" {
			bad = []string{p.Invalid}
		} else {
			if step.Site != nil {
				step.Site = step.Site.open()
				step.Site.acts, step.Site.found = p.Acts, p.Form
				if p.Form != "" {
					step.Site.ended = "form"
				}
			}
			a := turn.Answer{Final: p.Reply, Proposals: p.Proposals, Metrics: p.Metrics}
			t := p.Trace
			// A refused call that the model corrects, or a source that is down,
			// is no mistake by itself. The summary counts them.
			t.Offered, t.Evidence, t.Rejected = p.Offered, p.Evidence, nil
			var item result
			n := item.interruptions(step.Mode, a)
			interruptions += n
			bad = step.mistakes(p, a, t, true)
			if want := step.Want.Interruptions; want != nil && *want != n {
				bad = append(bad, "interruption count")
			}
		}
		if len(bad) > 0 {
			if c.Mode == "timeline" {
				for j := range bad {
					bad[j] = step.ID + ": " + bad[j]
				}
			}
			return bad, true
		}
	}
	if n := c.Want.Interruptions; c.Mode == "timeline" && n != nil && *n != interruptions {
		return []string{"interruption count"}, true
	}
	return nil, true
}

// mistakes grades one turn with the checks of its case, or with the program
// that its role needs.
func (c scenario) mistakes(p part, a turn.Answer, t inference.Trace, live bool) []string {
	switch {
	case c.Robin != nil:
		return c.Robin.judge(c.Must, a, p.Actions, p.Calls)
	case c.Grader != "" && !live:
		return nil // The control answer has no tool requests to check.
	case c.Grader == "owl":
		return append(c.grade(a, t, live), c.checked(p)...)
	case c.Grader != "":
		return c.checked(p)
	}
	return append(c.grade(a, t, live), c.gradeRequests(a, p.Actions)...)
}

// Comparison runs one setting. Home holds the sets, results and shared limits.
type Comparison struct {
	Home, Setting string
	Models        []string
	Levels        []string
	Parallel      int
	Repeats       int // Runs of each case in the full set, at least 2.
	Fake          bool
	Build         string
	Skills        inference.Skills
	Out           io.Writer
	// Tiers makes speed measure standard and Priority side by side.
	Tiers bool
	// BlindTrial picks the run that graders see, by default the first.
	BlindTrial int

	setting   modelSetting
	candidate *candidate    // A later model against stored results.
	sizes     []trialRecord // Stored runs of the reference, also with older instructions.
	drift     float64       // How much slower the service is than when those were stored.
	cases     []scenario
	shared    *shared
	run       func(context.Context, turn.Request, <-chan turn.Update, func(string) error, inference.Options) (turn.Answer, error)
	dir       string
	frozen    freeze
	records   map[combo][]trialRecord
	dropped   map[string]string
	// tier belongs to the one speed turn that runs. Empty is as in production.
	tier string
}

// freeze fixes the cases of each stage before their first run.
type freeze struct {
	Stages  map[string]frozenStage `json:"stages"`
	History []frozenStage          `json:"history,omitempty"`
}

type frozenStage struct {
	Stage    int       `json:"stage"`
	Checksum string    `json:"checksum"`
	Cases    []string  `json:"cases"`
	At       time.Time `json:"at"`
	Reason   string    `json:"reason,omitempty"`
}

func (m *Comparison) sets() string { return filepath.Join(m.Home, "sets", m.Setting) }

func (m *Comparison) freezeFile() string { return filepath.Join(m.Home, "frozen", m.Setting+".json") }

// Open reads the frozen cases and earlier results.
func (m *Comparison) Open() error {
	i := slices.IndexFunc(modelSettings, func(s modelSetting) bool { return s.name == m.Setting })
	if i < 0 {
		var names []string
		for _, s := range modelSettings {
			names = append(names, s.name)
		}
		return fmt.Errorf("role must be one of %s", strings.Join(names, ", "))
	}
	m.setting = modelSettings[i]
	m.drift = 1
	if err := readJSON(filepath.Join(m.Home, "candidate.json"), &m.candidate); err != nil {
		return err
	}
	for _, model := range m.Models {
		if !slices.Contains(m.models(), model) {
			return fmt.Errorf("model must be one of %s", strings.Join(m.models(), ", "))
		}
	}
	root := m.Home
	if m.Fake {
		root = filepath.Join(m.Home, "fake")
	}
	m.dir = filepath.Join(root, "results", m.Setting)
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	var err error
	if m.shared, err = openShared(root); err != nil {
		return err
	}
	if m.Fake {
		m.shared.unit = 10 * time.Millisecond
	}
	// Unseen cases stay in their own folder.
	for _, dir := range []string{m.sets(), filepath.Join(m.sets(), "unseen")} {
		if names, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(names) == 0 {
			continue
		}
		list, err := load(dir, nil)
		if err != nil {
			return err
		}
		m.cases = append(m.cases, list...)
	}
	seen := map[string]bool{}
	for i := range m.cases {
		c := &m.cases[i]
		if seen[c.ID] || c.Stage < 0 || c.Stage > 3 {
			return fmt.Errorf("%s: needs a unique id and a stage from 0 to 3", c.ID)
		}
		seen[c.ID] = true
		c.Must = c.Must || c.Stage == 0
		if c.Weight <= 0 {
			c.Weight = 1
		}
		c.production = true
		c.Steps = slices.Clone(c.Steps)
		for j := range c.Steps {
			c.Steps[j].production = true
		}
	}
	slices.SortStableFunc(m.cases, func(a, b scenario) int {
		must := func(c scenario) int {
			if c.Must {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Stage, b.Stage), cmp.Compare(must(a), must(b)), strings.Compare(a.ID, b.ID))
	})
	if err := readJSON(m.freezeFile(), &m.frozen); err != nil {
		return err
	}
	if err := readJSON(filepath.Join(m.dir, "dropped.json"), &m.dropped); err != nil {
		return err
	}
	return m.readRecords()
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func (m *Comparison) stage(n int) []scenario {
	return slices.DeleteFunc(slices.Clone(m.cases), func(c scenario) bool { return c.Stage != n })
}

func (m *Comparison) checksum(stage int) frozenStage {
	f := frozenStage{Stage: stage, At: time.Now()}
	var sums []string
	for _, c := range m.stage(stage) {
		f.Cases = append(f.Cases, c.ID)
		sums = append(sums, c.ID+" "+digest(c))
	}
	slices.Sort(sums)
	f.Checksum = digest(sums)
	return f
}

// Most cases of a stage. Fewer turns are better than a complete picture of a
// model that is out anyway.
var stageSize = [4][2]int{{3, 4}, {6, 12}, {15, 30}, {10, 60}}

// Freeze checks the cases of a stage offline and fixes them.
func (m *Comparison) Freeze(ctx context.Context, stage int, reason string) error {
	if stage < 0 || stage > 3 {
		return errors.New("stage must be 0 to 3")
	}
	cases := m.stage(stage)
	if n := len(cases); n < stageSize[stage][0] || n > stageSize[stage][1] {
		return fmt.Errorf("stage %d has %d cases, expected %d to %d", stage, n, stageSize[stage][0], stageSize[stage][1])
	}
	for _, c := range cases {
		used := false
		history := timeline{}
		for _, step := range c.turns() {
			var r turn.Request
			var err error
			if c.Mode == "timeline" {
				r, _, err = history.prepare(step)
			} else {
				r, err = step.request()
			}
			if err != nil {
				return fmt.Errorf("%s: %w", c.ID, err)
			}
			used = used || m.setting.uses(r)
		}
		if !used {
			return fmt.Errorf("%s does not use the setting %s. Check mode, call and hard", c.ID, m.Setting)
		}
		item, err := Config{Skills: m.Skills}.evaluate(ctx, c, 1)
		if err != nil || len(item.Failures) > 0 {
			return fmt.Errorf("offline control failed for %s: %s", c.ID, cmp.Or(strings.Join(item.Failures, ", "), fmt.Sprint(err)))
		}
		if c.Robin != nil {
			if err := c.Robin.catches(ctx, c.ID, c.Must, m.Skills); err != nil {
				return err
			}
		}
	}
	next := m.checksum(stage)
	key := fmt.Sprint(stage)
	if old, ok := m.frozen.Stages[key]; ok {
		if old.Checksum == next.Checksum {
			_, err := fmt.Fprintf(m.Out, "stage %d is already frozen: %s\n", stage, old.Checksum)
			return err
		}
		if reason == "" {
			return errors.New("this stage was frozen before. Give a --reason for the change")
		}
		m.frozen.History = append(m.frozen.History, old)
	}
	next.Reason = reason
	if err := os.MkdirAll(filepath.Dir(m.freezeFile()), 0o700); err != nil {
		return err
	}
	if m.frozen.Stages == nil {
		m.frozen.Stages = map[string]frozenStage{}
	}
	m.frozen.Stages[key] = next
	data, err := json.Marshal(m.frozen, json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := replaceFile(m.freezeFile(), data); err != nil {
		return err
	}
	_, err = fmt.Fprintf(m.Out, "stage %d frozen: %d cases, checksum %s\n", stage, len(cases), next.Checksum)
	return err
}

func (m *Comparison) checkFrozen(upTo int) error {
	for stage := 0; stage <= upTo; stage++ {
		old, ok := m.frozen.Stages[fmt.Sprint(stage)]
		if !ok {
			return fmt.Errorf("stage %d is not frozen yet", stage)
		}
		if now := m.checksum(stage); now.Checksum != old.Checksum {
			return fmt.Errorf("the cases of stage %d changed after they were frozen", stage)
		}
	}
	return nil
}

func (m *Comparison) file(c combo) string {
	return filepath.Join(m.dir, c.Model+"-"+c.Level+".jsonl")
}

func (m *Comparison) readRecords() error {
	m.records = map[combo][]trialRecord{}
	byID := map[string]scenario{}
	for _, c := range m.cases {
		byID[c.ID] = c
	}
	var all []combo
	for _, model := range m.models() {
		for _, level := range m.levels(model) {
			all = append(all, combo{model, level})
		}
	}
	if m.candidate != nil {
		all = append(all, m.current())
	}
	for _, c := range all {
		list, err := readTrials(m.file(c))
		if err != nil {
			return err
		}
		if m.candidate != nil && c == m.current() {
			stored, err := readTrials(filepath.Join(m.Home, "stored", m.Setting+".jsonl"))
			if err != nil {
				return err
			}
			for i := range stored {
				stored[i].stored = true
			}
			list = append(list, slices.DeleteFunc(stored, func(r trialRecord) bool { return r.Model != c.Model || r.Level != c.Level })...)
		}
		{
			for _, r := range list {
				s, ok := byID[r.Case]
				if !ok || r.Error != "" || r.Input != s.inputHash() {
					continue
				}
				failures, complete := s.judge(r.Parts)
				if !complete {
					continue
				}
				r.Failures, r.Passed = failures, len(failures) == 0
				m.records[c] = append(m.records[c], r)
			}
		}
	}
	return nil
}

func readTrials(path string) ([]trialRecord, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []trialRecord
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, 64<<20)
	for n := 1; lines.Scan(); n++ {
		var r trialRecord
		// A crash can cut the last line. That trial runs again.
		if json.Unmarshal(lines.Bytes(), &r) == nil {
			list = append(list, r)
		}
	}
	return list, lines.Err()
}

func appendTrial(path string, r trialRecord) error {
	data, err := json.Marshal(r, json.Deterministic(true))
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// Close a line that a crash cut short.
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
			data = append([]byte("\n"), data...)
		}
	}
	_, err = f.Write(append(data, '\n'))
	return errors.Join(err, f.Sync(), f.Close())
}

type refusal int

const (
	modelFault refusal = iota
	planLimit
	tooBusy
	broken
	fatal
)

// classify separates what the model did from what happened around it.
func classify(err error) refusal {
	if errors.Is(err, errStopped) || errors.Is(err, errBudget) || errors.Is(err, context.Canceled) {
		return fatal
	}
	if errors.Is(err, turn.ErrOverloaded) {
		return tooBusy
	}
	if plan.Disconnected(err) {
		return broken
	}
	status, code, ok := plan.Refused(err)
	if !ok {
		for _, text := range []string{"login", "sign in", "sign-in", "registration", "private configuration", "token exchange", "token response", "plan permission", "wrong response model", "saved pages"} {
			if strings.Contains(strings.ToLower(err.Error()), text) {
				return fatal
			}
		}
		return modelFault
	}
	switch {
	case strings.Contains(code, "usage_limit") || code == "insufficient_quota":
		return planLimit
	case strings.Contains(code, "policy") || code == "invalid_prompt":
		return modelFault
	case status == 429 || status == 403 || status >= 500 || strings.Contains(code, "rate_limit") || strings.Contains(code, "overloaded") || code == "server_error":
		return tooBusy
	case status == 200:
		return broken
	}
	return fatal
}

// Research and browser jobs have no time limit of their own.
const longest = 15 * time.Minute

// attempt runs one trial once. An error means that nothing can be said about
// the model.
func (m *Comparison) attempt(ctx context.Context, c combo, s scenario, trial int) (trialRecord, error) {
	r := trialRecord{Schema: 1, Setting: m.Setting, Model: c.Model, Level: c.Level, Stage: s.Stage, Case: s.ID, Input: s.inputHash(), Trial: trial, Build: m.Build}
	r.Set = m.frozen.Stages[fmt.Sprint(s.Stage)].Checksum
	var lock sync.Mutex
	steps := s.turns()
	cfg := Config{Live: true, Saved: true, Skills: m.Skills}
	cfg.Provider = func(ctx context.Context, q turn.Request, updates <-chan turn.Update, emit func(string) error, opts inference.Options) (turn.Answer, error) {
		release, err := m.shared.begin(ctx, m.Setting, s.Stage == 3)
		if err != nil {
			return turn.Answer{}, err
		}
		defer release()
		p := part{ID: steps[len(r.Parts)].ID}
		model := opts.Profiles.TurnProfile(q).Model
		tested := m.setting.uses(q)
		if tested {
			model = c.Model
			opts.Use = &inference.Preference{Model: c.Model, Effort: c.Level}
			opts.Tier = m.tier
		}
		priority := (q.Call || q.Quick || m.tier == "priority") && m.tier != "default"
		started := time.Now()
		var first int64
		opts.Observed = func(x inference.Exchange) {
			lock.Lock()
			defer lock.Unlock()
			if first == 0 && x.FirstMS > 0 {
				first = x.Started.Sub(started).Milliseconds() + x.FirstMS
			}
			p.Requests = append(p.Requests, x)
			p.Calls = append(p.Calls, x.Calls...)
			rate := m.rates(model)
			spent := (float64(x.Input-x.Cached)*rate[0] + float64(x.Cached)*rate[1] + float64(x.Output)*rate[2]) / 1e6
			if priority {
				spent *= 2
			}
			_ = m.shared.spend(m.Setting, spent, s.Stage == 3)
			if tested {
				r.Credits += spent
				r.Tokens.Input += x.Input
				r.Tokens.Cached += x.Cached
				r.Tokens.Output += x.Output
				r.Tokens.Reasoning += x.Reasoning
			}
		}
		if emit != nil {
			show := emit
			emit = func(delta string) error {
				if r.PreviewMS == 0 && tested && delta != "" {
					r.PreviewMS = max(1, time.Since(started).Milliseconds())
				}
				return show(delta)
			}
		}
		live := ctx
		if q.Long {
			var stop context.CancelFunc
			live, stop = context.WithTimeout(ctx, longest)
			defer stop()
		}
		if r.Started.IsZero() {
			r.Started = started
		}
		a, err := m.run(live, q, updates, emit, opts)
		if err != nil && ctx.Err() == nil {
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				p.Invalid = "model timeout"
			case classify(err) == modelFault:
				p.Invalid = "invalid output: " + err.Error()
			default:
				return a, err
			}
			err = nil
		}
		if err != nil {
			return a, err
		}
		if tested {
			r.MS += time.Since(started).Milliseconds()
			r.Rounds += a.Metrics.ModelRounds
			r.Searches += a.Metrics.MemorySearches
			r.Priority = priority
			if r.FirstMS == 0 {
				r.FirstMS = first
			}
		}
		p.Metrics = a.Metrics
		r.Parts = append(r.Parts, p)
		return a, nil
	}
	cfg.Seen = func(step scenario, a turn.Answer, t inference.Trace, actions []homeAction) {
		p := &r.Parts[len(r.Parts)-1]
		p.Reply, p.Proposals, p.Actions = a.Final, a.Proposals, slices.Clone(actions)
		p.Trace, p.Offered, p.Evidence = t, t.Offered, t.Evidence
		if step.Site != nil {
			p.Acts = step.Site.acts
			if step.Site.ended == "form" {
				p.Form = cmp.Or(step.Site.found, " ")
			}
		}
	}
	if _, err := cfg.evaluate(ctx, s, trial); err != nil {
		return r, err
	}
	var complete bool
	if r.Failures, complete = s.judge(r.Parts); !complete {
		// The harness stopped a timeline that the stored grades would continue.
		return r, fmt.Errorf("%s: %w", s.ID, errors.New("grading of a timeline is inconsistent"))
	}
	r.Passed = len(r.Failures) == 0
	return r, nil
}

// trial repeats what failed for reasons outside the model.
func (m *Comparison) trial(ctx context.Context, c combo, s scenario, trial int, kind string) (trialRecord, error) {
	for try := 0; ; try++ {
		r, err := m.attempt(ctx, c, s, trial)
		r.Retries, r.Kind = try, kind
		if err == nil {
			return r, nil
		}
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		r.Error = err.Error()
		switch classify(err) {
		case planLimit:
			return r, errors.Join(err, m.shared.stop("The plan's limit is reached ("+err.Error()+"). Pip and Wren at home are affected too."))
		case tooBusy:
			if err := m.shared.refused(); err != nil {
				return r, err
			}
		case broken:
			if err := pause(ctx, time.Duration(try+1)*2*m.shared.unit); err != nil {
				return r, err
			}
		default:
			return r, err
		}
		if try == 4 {
			return r, fmt.Errorf("gave up after %d tries: %w", try+1, err)
		}
		if err := appendTrial(filepath.Join(m.dir, "errors.jsonl"), r); err != nil {
			return r, err
		}
	}
}

// Start connects the provider and keeps a second process away from these results.
func (m *Comparison) start() (stop func(), err error) {
	lock, ok, err := tryLock(filepath.Join(m.dir, "lock"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("another process already runs %s", m.Setting)
	}
	if err := m.shared.stopped(); err != nil {
		_ = lock.Close()
		return nil, err
	}
	if m.run != nil {
		return func() { _ = lock.Close() }, nil
	}
	if m.Fake {
		m.run = m.pretend
		return func() { _ = lock.Close() }, nil
	}
	p := plan.New(m.shared.limits.PlanDir)
	p.Connecting = m.shared.connecting
	m.run = p.Run
	return func() { p.Close(); _ = lock.Close() }, nil
}

type job struct {
	combo combo
	s     scenario
	trial int
}

func (j job) key() string { return fmt.Sprintf("%s|%s|%d", j.combo, j.s.ID, j.trial) }

// Run plays one stage and stops every combination as soon as it is decided.
func (m *Comparison) Run(ctx context.Context, stage int) error {
	if stage < 0 || stage > 3 {
		return errors.New("stage must be 0 to 3")
	}
	if err := m.checkFrozen(stage); err != nil {
		return err
	}
	before := m.decide(stage)
	if before.blocked != "" {
		return errors.New(before.blocked)
	}
	if err := m.refuse(before, stage); err != nil {
		return err
	}
	stop, err := m.start()
	if err != nil {
		return err
	}
	defer stop()
	type outcome struct {
		job job
		r   trialRecord
		err error
	}
	results := make(chan outcome)
	running := map[string]bool{}
	var failed error
	for {
		if failed == nil {
			for _, j := range m.decide(stage).jobs {
				if len(running) >= max(1, m.Parallel) {
					break
				}
				if running[j.key()] || !m.selected(j.combo) {
					continue
				}
				running[j.key()] = true
				go func() {
					r, err := m.trial(ctx, j.combo, j.s, j.trial, "")
					results <- outcome{j, r, err}
				}()
			}
		}
		if len(running) == 0 {
			break
		}
		o := <-results
		delete(running, o.job.key())
		if o.err != nil {
			// Turns that already run still count, so let them finish.
			if failed == nil {
				failed = o.err
			}
			if o.r.Error != "" {
				failed = errors.Join(failed, appendTrial(filepath.Join(m.dir, "errors.jsonl"), o.r))
			}
			continue
		}
		if err := appendTrial(m.file(o.job.combo), o.r); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		m.records[o.job.combo] = append(m.records[o.job.combo], o.r)
		grade := "pass"
		if !o.r.Passed {
			grade = "FAIL " + strings.Join(o.r.Failures, ", ")
		}
		if _, err := fmt.Fprintf(m.Out, "%-22s %-28s #%d %6d ms %6.2f credits  %s\n", o.job.combo, o.job.s.ID, o.job.trial, o.r.MS, o.r.Credits, grade); err != nil {
			return err
		}
	}
	if err := m.saveDecisions(stage); err != nil {
		return errors.Join(failed, err)
	}
	return errors.Join(failed, m.Status(stage))
}

func (m *Comparison) selected(c combo) bool {
	return (len(m.Models) == 0 || slices.Contains(m.Models, c.Model)) && (len(m.Levels) == 0 || slices.Contains(m.Levels, c.Level))
}

// refuse explains why a combination that was asked for by name does not run.
func (m *Comparison) refuse(d decisions, stage int) error {
	if len(m.Models) == 0 || len(m.Levels) == 0 {
		return nil
	}
	for _, model := range m.Models {
		for _, level := range m.Levels {
			c := combo{model, level}
			if !slices.Contains(m.levels(model), level) {
				return fmt.Errorf("%s has no level %s here, use %s", model, level, strings.Join(m.levels(model), ", "))
			}
			if v := d.verdicts[c]; v.Status != "in" && v.Status != "done" {
				return fmt.Errorf("%s does not run in stage %d: %s", c, stage, v.Reason)
			}
		}
	}
	return nil
}

func (m *Comparison) current() combo {
	if m.candidate != nil {
		return m.candidate.References[m.Setting]
	}
	p := inference.Profiles{}.TurnProfile(m.setting.turn)
	return combo{p.Model, p.Effort}
}

func (m *Comparison) saveDecisions(stage int) error {
	d := m.decide(stage)
	type row struct {
		Model  string `json:"model"`
		Level  string `json:"level"`
		Stage  int    `json:"stage"`
		Status string `json:"status"`
		Reason string `json:"reason,omitempty"`
	}
	var rows []row
	for _, c := range slices.SortedFunc(maps.Keys(d.verdicts), m.compareCombos) {
		v := d.verdicts[c]
		rows = append(rows, row{c.Model, c.Level, v.Stage, v.Status, v.Reason})
	}
	data, err := json.Marshal(map[string]any{"setting": m.Setting, "stage": stage, "current": m.current().String(), "combinations": rows}, json.Deterministic(true))
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(m.dir, "decisions.json"), data)
}

func (m *Comparison) compareCombos(a, b combo) int {
	return cmp.Or(cmp.Compare(slices.Index(m.models(), a.Model), slices.Index(m.models(), b.Model)),
		cmp.Compare(slices.Index(m.levels(a.Model), a.Level), slices.Index(m.levels(b.Model), b.Level)))
}

// Drop takes a combination out by hand, for a mistake that only a reader sees.
func (m *Comparison) Drop(c combo, reason string) error {
	if strings.TrimSpace(reason) == "" || !slices.Contains(m.levels(c.Model), c.Level) {
		return errors.New("name a model, a level and a reason")
	}
	if m.dropped == nil {
		m.dropped = map[string]string{}
	}
	m.dropped[c.String()] = reason
	data, err := json.Marshal(m.dropped, json.Deterministic(true))
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(m.dir, "dropped.json"), data)
}

// DropNamed drops a combination written as model/level.
func (m *Comparison) DropNamed(name, reason string) error {
	c, err := m.parseCombo(name)
	if err != nil {
		return err
	}
	return m.Drop(c, reason)
}
