package evals

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
	"waddleby.local/waddleby/turn"
)

// storedRun is one line of a compact result file. It has no answer text. See
// models/results.schema.json.
type storedRun struct {
	Schema int    `json:"schema"`
	Role   string `json:"role"`
	Case   string `json:"case"`
	Stage  int    `json:"stage"`
	Unseen bool   `json:"unseen,omitzero"`
	Must   bool   `json:"must,omitzero"`
	Model  string `json:"model"`
	Level  string `json:"level"`
	// Returned is the model name in the answer, and Tier what was asked for.
	Returned     []string  `json:"returned,omitempty"`
	Tier         string    `json:"tier"`
	Kind         string    `json:"kind"` // quality, speed, anchor or cache
	Trial        int       `json:"trial"`
	Date         time.Time `json:"date,omitzero"`
	Runner       string    `json:"runner"`
	SignIn       string    `json:"signIn,omitempty"`
	Build        string    `json:"build,omitempty"`
	Set          string    `json:"set,omitempty"`
	Input        string    `json:"input,omitempty"`
	Instructions string    `json:"instructions,omitempty"`
	Tools        string    `json:"tools,omitempty"`
	Passed       bool      `json:"passed"`
	Failures     []string  `json:"failures,omitempty"`
	MS           int64     `json:"ms"`
	FirstMS      int64     `json:"firstMs,omitzero"`
	PreviewMS    int64     `json:"previewMs,omitzero"`
	Requests     int       `json:"requests"`
	Tokens       tokens    `json:"tokens"`
	Credits      float64   `json:"credits"`
	Retries      int       `json:"retries,omitzero"`
	Error        string    `json:"error,omitempty"`
	Called       []string  `json:"called,omitempty"` // Tools in order.
	Answer       string    `json:"answer,omitempty"` // Fingerprint of the full record.
	Void         string    `json:"void,omitempty"`   // See trialRecord.
}

// vote is one judgement of a blind round.
type vote struct {
	Schema        int    `json:"schema"`
	Role          string `json:"role"`
	Round         string `json:"round"`
	Case          string `json:"case"`
	First         string `json:"first"` // model/level
	Second        string `json:"second"`
	Better        string `json:"better"` // first, second or tie
	SeriousFirst  bool   `json:"seriousFirst,omitzero"`
	SeriousSecond bool   `json:"seriousSecond,omitzero"`
	Grader        string `json:"grader"`
	GraderModel   string `json:"graderModel,omitempty"`
	Guide         string `json:"guide,omitempty"`
	Note          string `json:"note,omitempty"`
	Void          string `json:"void,omitempty"` // See trialRecord.
}

// manifest names everything that could change a result.
type manifest struct {
	Schema int       `json:"schema"`
	Run    string    `json:"run"`
	Saved  time.Time `json:"saved"`
	// Commit has the instructions, tools, cases and graders of this run. A
	// pull request keeps it reachable after a squash merge.
	Commit string                  `json:"commit,omitempty"`
	Fetch  string                  `json:"fetch,omitempty"`
	Models []contender             `json:"models"`
	Prices string                  `json:"prices"`
	Roles  map[string]manifestRole `json:"roles"`
	Notes  []string                `json:"notes,omitempty"`
}

type manifestRole struct {
	Current combo `json:"current"`
	Winner  combo `json:"winner"`
	// Sets has the checksum of each stage, and Prompts of each case.
	Sets    map[string]string     `json:"sets"`
	Prompts map[string]promptHash `json:"prompts"`
	Graders []graderInfo          `json:"graders,omitempty"`
	Builds  []string              `json:"builds,omitempty"`
	Runner  string                `json:"runner"`
	Runs    int                   `json:"runs"`
	Notes   []string              `json:"notes,omitempty"`
}

type promptHash struct {
	Instructions string `json:"instructions"`
	Tools        string `json:"tools"`
}

type graderInfo struct {
	Name  string `json:"name"`
	Model string `json:"model"`
	Level string `json:"level,omitempty"`
	Guide string `json:"guide,omitempty"` // Fingerprint of its instructions.
}

func fingerprint(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data))[:16] }

// prompts returns the fingerprint of what each case sends first. Texts, if
// set, receives every distinct text.
func (m *Comparison) prompts(ctx context.Context, texts map[string][]byte) (map[string]promptHash, error) {
	out := map[string]promptHash{}
	for _, c := range m.cases {
		var instructions, tools []string
		steps := c.turns()
		at := 0
		cfg := Config{Live: true, Saved: true, Skills: m.Skills}
		cfg.Provider = func(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error, opts inference.Options) (turn.Answer, error) {
			step := steps[at]
			at++
			asked := opts
			asked.Trace = &inference.Trace{}
			text, defined, err := plan.Prompt(ctx, r, asked)
			if err != nil {
				return turn.Answer{}, err
			}
			for _, data := range [][]byte{[]byte(text), defined} {
				if texts != nil {
					texts[fingerprint(data)] = data
				}
			}
			instructions, tools = append(instructions, fingerprint([]byte(text))), append(tools, fingerprint(defined))
			if step.Site != nil {
				return turn.Answer{Final: step.Replay.Reply, Metrics: turn.Metrics{Tokens: 1}}, nil
			}
			a, err := replay(ctx, step, r, opts.Skills, opts.Trace)
			a.Metrics.Tokens = 1
			return a, err
		}
		if c.Site != nil && c.Site.Real != nil {
			// The first request needs no browser.
			r, err := c.request()
			if err == nil {
				_, err = cfg.Provider(ctx, r, nil, nil, inference.Options{})
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", c.ID, err)
			}
		} else if _, err := cfg.evaluate(ctx, c, 1); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		join := func(list []string) string {
			if len(list) == 1 {
				return list[0]
			}
			return fingerprint([]byte(strings.Join(list, " ")))
		}
		out[c.ID] = promptHash{join(instructions), join(tools)}
	}
	return out, nil
}

func (m *Comparison) compact(r trialRecord, kind string, prompts map[string]promptHash, unseen map[string]bool, must map[string]bool) (storedRun, error) {
	data, err := json.Marshal(r, json.Deterministic(true))
	if err != nil {
		return storedRun{}, err
	}
	v := storedRun{Schema: 1, Role: m.Setting, Case: r.Case, Stage: r.Stage, Unseen: unseen[r.Case], Must: must[r.Case], Model: r.Model, Level: r.Level, Tier: "default", Kind: kind,
		Trial: r.Trial, Date: r.Started.UTC().Truncate(time.Second), Runner: cmp.Or(r.Runner, "waddleby"), SignIn: r.SignIn, Build: r.Build, Set: r.Set, Input: r.Input, Instructions: prompts[r.Case].Instructions, Tools: prompts[r.Case].Tools,
		Passed: r.Passed, Failures: r.Failures, MS: r.MS, FirstMS: r.FirstMS, PreviewMS: r.PreviewMS, Tokens: r.Tokens, Credits: math4(r.Credits), Retries: r.Retries, Error: r.Error, Answer: fingerprint(data)}
	if r.Priority {
		v.Tier = "priority"
	}
	for _, p := range r.Parts {
		v.Requests += len(p.Requests)
		for _, x := range p.Requests {
			if x.Model != "" && !slices.Contains(v.Returned, x.Model) {
				v.Returned = append(v.Returned, x.Model)
			}
		}
		for _, c := range p.Calls {
			v.Called = append(v.Called, c.Tool)
		}
	}
	return v, nil
}

func math4(v float64) float64 { return float64(int64(v*10000+0.5)) / 10000 }

// Saving names a run and where it goes.
type Saving struct {
	Store, Archive, Run string
	Commit, Fetch       string
	Winner              string
	Notes               []string
}

// Save writes one role into the store: cases, compact results, votes and the
// full answers of the current setting and the winner, which later blind rounds
// need. Everything else goes to the archive. Nothing is written if a file has
// something private in it.
func (m *Comparison) Save(ctx context.Context, s Saving) error {
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{2,40}$`).MatchString(s.Run) || s.Store == "" {
		return errors.New("saving needs a store and a short name such as 2026-12")
	}
	winner := m.current()
	if s.Winner != "" {
		var err error
		if winner, err = m.parseCombo(s.Winner); err != nil {
			return err
		}
	}
	texts := map[string][]byte{}
	prompts, err := m.prompts(ctx, texts)
	if err != nil {
		return err
	}
	unseen, must := map[string]bool{}, map[string]bool{}
	files := map[string][]byte{}
	for _, dir := range []string{"", "unseen"} {
		names, err := filepath.Glob(filepath.Join(m.sets(), dir, "*.json"))
		if err != nil {
			return err
		}
		for _, name := range names {
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			files[filepath.Join("sets", m.Setting, dir, filepath.Base(name))] = data
			if dir != "" {
				var c struct{ ID string }
				if err := json.Unmarshal(data, &c, json.MatchCaseInsensitiveNames(true)); err != nil {
					return err
				}
				unseen[c.ID] = true
			}
		}
	}
	for _, c := range m.cases {
		must[c.ID] = c.Must
	}
	frozen, err := json.Marshal(m.frozen, json.Deterministic(true))
	if err != nil {
		return err
	}
	files[filepath.Join("frozen", m.Setting+".json")] = append(frozen, '\n')
	var lines, answers, raw bytes.Buffer
	builds, runners := map[string]bool{}, map[string]bool{}
	runs := 0
	add := func(list []trialRecord, kind string) error {
		for _, r := range list {
			v, err := m.compact(r, kind, prompts, unseen, must)
			if err != nil {
				return err
			}
			if err := errors.Join(json.MarshalWrite(&lines, v, json.Deterministic(true)), json.MarshalWrite(&raw, r, json.Deterministic(true))); err != nil {
				return err
			}
			lines.WriteByte('\n')
			raw.WriteByte('\n')
			runs++
			builds[r.Build] = true
			runners[cmp.Or(r.Runner, "waddleby")] = true
			if c := (combo{r.Model, r.Level}); kind == "quality" && (c == winner || c == m.current()) {
				if err := json.MarshalWrite(&answers, r, json.Deterministic(true)); err != nil {
					return err
				}
				answers.WriteByte('\n')
			}
		}
		return nil
	}
	for _, c := range slices.SortedFunc(maps.Keys(m.records), m.compareCombos) {
		list := m.records[c]
		// A reference from an earlier run is stored there already.
		list = slices.DeleteFunc(slices.Clone(list), func(r trialRecord) bool { return r.stored })
		if err := add(list, "quality"); err != nil {
			return err
		}
	}
	for _, other := range []struct{ file, kind string }{{"speed", "speed"}, {"anchors", "anchor"}, {"errors", "quality"}} {
		list, err := readTrials(filepath.Join(m.dir, other.file+".jsonl"))
		if err != nil {
			return err
		}
		if err := add(list, other.kind); err != nil {
			return err
		}
	}
	base := filepath.Join("results", s.Run)
	files[filepath.Join(base, m.Setting+".jsonl")] = lines.Bytes()
	files[filepath.Join(base, "answers", m.Setting+".jsonl")] = answers.Bytes()
	votes, graders, err := m.votes()
	if err != nil {
		return err
	}
	if len(votes) > 0 {
		var out bytes.Buffer
		for _, v := range votes {
			if err := json.MarshalWrite(&out, v, json.Deterministic(true)); err != nil {
				return err
			}
			out.WriteByte('\n')
		}
		files[filepath.Join(base, "votes", m.Setting+".jsonl")] = out.Bytes()
	}
	list, err := os.ReadFile(filepath.Join(s.Store, "invented-domains.txt"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	invented := strings.Fields(string(list))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if found := private(files[name], invented); found != "" {
			return fmt.Errorf("%s contains %s. Nothing was saved", name, found)
		}
	}
	for name, data := range files {
		if err := writeUnder(s.Store, name, data); err != nil {
			return err
		}
	}
	if s.Archive != "" {
		where := filepath.Join(s.Archive, s.Run)
		if err := writeUnder(where, m.Setting+".jsonl.gz", zipped(raw.Bytes())); err != nil {
			return err
		}
		for hash, text := range texts {
			if err := writeUnder(where, filepath.Join("prompts", hash+".gz"), zipped(text)); err != nil {
				return err
			}
		}
	}
	sums := map[string]string{}
	for stage, f := range m.frozen.Stages {
		sums[stage] = f.Checksum
	}
	role := manifestRole{Current: m.current(), Winner: winner, Sets: sums, Prompts: prompts, Graders: graders, Builds: slices.Sorted(maps.Keys(builds)), Runner: strings.Join(slices.Sorted(maps.Keys(runners)), ", "), Runs: runs, Notes: s.Notes}
	if err := updateManifest(s, m.Setting, role, m.pricedModels()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(m.Out, "%s: %d runs, %d cases, %d votes, %d KB of answers\n", m.Setting, runs, len(m.cases), len(votes), answers.Len()/1000)
	return err
}

func (m *Comparison) pricedModels() []contender {
	if m.candidate != nil {
		return slices.Concat(m.field(), m.candidate.Known)
	}
	return contenders
}

const priceSource = "credits per million tokens for input, cached input and output"

func updateManifest(s Saving, setting string, role manifestRole, models []contender) error {
	name := filepath.Join("results", s.Run, "manifest.json")
	v := manifest{Schema: 1, Run: s.Run, Prices: priceSource}
	if err := readJSON(filepath.Join(s.Store, name), &v); err != nil {
		return err
	}
	v.Saved = time.Now().UTC().Truncate(time.Second)
	v.Commit, v.Fetch = cmp.Or(s.Commit, v.Commit), cmp.Or(s.Fetch, v.Fetch)
	for _, c := range models {
		if !slices.ContainsFunc(v.Models, func(k contender) bool { return k.Model == c.Model }) {
			v.Models = append(v.Models, c)
		}
	}
	if v.Roles == nil {
		v.Roles = map[string]manifestRole{}
	}
	v.Roles[setting] = role
	var out bytes.Buffer
	if err := json.MarshalWrite(&out, v, json.Deterministic(true), jsontext.WithIndent(" ")); err != nil {
		return err
	}
	out.WriteByte('\n')
	return writeUnder(s.Store, name, out.Bytes())
}

func writeUnder(root, name string, data []byte) error {
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func zipped(data []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, _ = w.Write(data) // A buffer does not fail.
	_ = w.Close()
	return out.Bytes()
}

// votes collects all finished blind rounds with the graders' models, which
// graders.json in the round's folder names.
func (m *Comparison) votes() ([]vote, []graderInfo, error) {
	keys, err := filepath.Glob(m.blindKey("*"))
	if err != nil {
		return nil, nil, err
	}
	var list []vote
	var graders []graderInfo
	for _, file := range keys {
		round := strings.TrimPrefix(strings.TrimSuffix(filepath.Base(file), ".json"), m.Setting+"-")
		dir := m.blindDir(round)
		if _, err := os.Stat(filepath.Join(dir, "items.jsonl")); err != nil {
			continue // The key of a role with a longer name.
		}
		var key map[string]blindKey
		if err := readJSON(file, &key); err != nil {
			return nil, nil, err
		}
		guide, err := os.ReadFile(filepath.Join(dir, "GUIDE.md"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		var named []graderInfo
		if err := readJSON(filepath.Join(dir, "graders.json"), &named); err != nil {
			return nil, nil, err
		}
		files, _ := filepath.Glob(filepath.Join(dir, "grades-*.jsonl"))
		for _, file := range files {
			info := graderInfo{Name: strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "grades-"), ".jsonl"), Model: "not recorded"}
			for _, v := range named {
				if v.Name == info.Name {
					info = v
				}
			}
			info.Guide = fingerprint(guide)
			graders = append(graders, info)
			grades, err := readLines[blindGrade](file)
			if err != nil {
				return nil, nil, err
			}
			for _, g := range grades {
				k, ok := key[g.Item]
				if !ok {
					return nil, nil, fmt.Errorf("%s: unknown item %s", filepath.Base(file), g.Item)
				}
				if k.Earlier != "" {
					continue // Only a check of the grader.
				}
				better := map[string]string{"1": "first", "2": "second", "tie": "tie"}[g.Better]
				list = append(list, vote{Schema: 1, Role: m.Setting, Round: round, Case: k.Case, First: k.First, Second: k.Second, Better: better,
					SeriousFirst: slices.Contains(g.Serious, 1), SeriousSecond: slices.Contains(g.Serious, 2), Grader: info.Name, GraderModel: strings.TrimSpace(info.Model + " " + info.Level), Guide: info.Guide, Note: g.Note})
			}
		}
	}
	return list, graders, nil
}

// These never belong in a test set. Made-up addresses use reserved names.
var (
	localPath = regexp.MustCompile(`(/Users/|/home/|/private/(tmp|var)/|/var/folders/|[A-Z]:\\\\Users\\\\)[\w.-]+`)
	secret    = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[abp]-[\w-]{10,}|eyJ[\w-]{20,}\.[\w-]{10,}|AKIA[0-9A-Z]{16})|BEGIN [A-Z ]*PRIVATE KEY`)
	mail      = regexp.MustCompile(`[\w.+-]+@([\w-]+\.)+[A-Za-z]{2,}`)
	reserved  = regexp.MustCompile(`(?i)(^|[@.])(example|invalid|test|localhost)(\.(com|org|net|ch|de))?$`)
	field     = regexp.MustCompile(`"\w+":`)
)

// private returns what must not be stored, without the value itself. The
// file invented-domains.txt lists others that no real address is meant by. The
// names of this computer's user are checked too, but never written anywhere.
func private(data []byte, invented []string) string {
	switch {
	case localPath.Match(data):
		return "a local path"
	case secret.Match(data):
		return "something like a secret"
	}
	for _, address := range mail.FindAllString(string(data), -1) {
		if _, domain, _ := strings.Cut(address, "@"); !reserved.MatchString(address) && !slices.Contains(invented, domain) {
			return "a mail address outside the reserved example names"
		}
	}
	if u, err := user.Current(); err == nil {
		words := strings.Fields(u.Name)
		data = field.ReplaceAll(data, nil) // A user can be called runner, like a field.
		for _, word := range append(words, u.Username) {
			if len(word) > 3 && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(word)+`\b`).Match(data) {
				return "the name of this computer's user"
			}
		}
	}
	return ""
}
