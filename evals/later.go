package evals

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/inference"
)

// Later compares one new model with stored results, for all roles. The stored
// answers of the winner stay. Only a small sample of it runs again.
type Later struct {
	Home, Store, Run string
	Model            string
	Levels           []string
	Credits          []float64 // Price: input, cached and output.
	// Instructions is frozen or current. It matters only if they differ.
	Instructions string
	Roles        []string
	Anchors      int
	Parallel     int
	Fake         bool
	PlanDir      string
	// What this comparison may use. Both are required for a live run.
	MaxCredits float64
	Build      string
	Skills     inference.Skills
	Out        io.Writer

	manifest manifest
	roles    []*Comparison
	changed  map[string]int
	unseen   unseenUse
}

// unseenUse counts how often each role's unseen cases were shown to a model.
type unseenUse map[string][]struct {
	Date  string `json:"date"`
	Run   string `json:"run"`
	Model string `json:"model"`
}

// Unseen cases wear out: with every choice made on them they become ordinary.
const wornOut = 5

func (l *Later) latest() (string, error) {
	files, err := filepath.Glob(filepath.Join(l.Store, "results", "*", "manifest.json"))
	if err != nil || len(files) == 0 {
		return "", errors.Join(err, fmt.Errorf("no stored results in %s", l.Store))
	}
	return filepath.Base(filepath.Dir(slices.Max(files))), nil
}

// Prepare copies the frozen cases and stored answers into a folder of its own
// and checks that the instructions are the same. It runs no model.
func (l *Later) Prepare(ctx context.Context) error {
	model := contender{Model: l.Model, Levels: l.Levels}
	if len(l.Credits) != 3 {
		return errors.New("the price needs three numbers: input, cached input and output")
	}
	copy(model.Credits[:], l.Credits)
	if err := model.check(); err != nil {
		return err
	}
	if !slices.Contains([]string{"", "frozen", "current"}, l.Instructions) {
		return errors.New("instructions must be frozen or current")
	}
	if l.Home == "" {
		return errors.New("name an empty folder for this comparison")
	}
	if l.Run == "" {
		var err error
		if l.Run, err = l.latest(); err != nil {
			return err
		}
	}
	if err := readJSON(filepath.Join(l.Store, "results", l.Run, "manifest.json"), &l.manifest); err != nil {
		return err
	}
	if l.manifest.Schema != 1 {
		return fmt.Errorf("cannot read the results of %s", l.Run)
	}
	c := candidate{contender: model, Instructions: cmp.Or(l.Instructions, "frozen"), Run: l.Run, References: map[string]combo{}, Known: l.manifest.Models}
	var names []string
	for _, name := range slices.Sorted(maps.Keys(l.manifest.Roles)) {
		role := l.manifest.Roles[name]
		if len(l.Roles) > 0 && !slices.Contains(l.Roles, name) || len(role.Prompts) == 0 {
			continue
		}
		names = append(names, name)
		c.References[name] = role.Winner
	}
	// Jay's cases need real browsers, which only its own guide can start.
	if i := slices.Index(names, "jay"); i >= 0 && (l.Fake || os.Getenv("WADDLEBY_JAY_LAB") == "") {
		why := "start its test browsers first"
		if l.Fake {
			why = "invented answers cannot use a browser"
		}
		say(l.Out, "Jay is left out: %s, see evals/jay/README.md.\n", why)
		names = slices.Delete(names, i, i+1)
	}
	if len(names) == 0 {
		return errors.New("none of these roles has stored cases")
	}
	var old candidate
	if err := readJSON(filepath.Join(l.Home, "candidate.json"), &old); err != nil {
		return err
	}
	if old.Model != "" && (digest(old.contender) != digest(c.contender) || old.Run != c.Run || old.Instructions != c.Instructions) {
		return fmt.Errorf("%s belongs to another comparison, of %s", l.Home, old.Model)
	}
	maps.Copy(c.References, old.References)
	data, err := json.Marshal(c, json.Deterministic(true), jsontext.WithIndent(" "))
	if err != nil {
		return err
	}
	if err := writeUnder(l.Home, "candidate.json", data); err != nil {
		return err
	}
	limits := Limits{PlanDir: l.PlanDir, Parallel: max(4, 3*l.Parallel), ParallelSetting: max(1, l.Parallel), Connections: 50, Turns: 100000, Credits: cmp.Or(l.MaxCredits, 1e9)}
	for _, dir := range []string{"", "fake"} {
		if dir == "fake" {
			limits.Connections = 1 << 20
		}
		if data, err = json.Marshal(limits, json.Deterministic(true)); err != nil {
			return err
		}
		if err := writeUnder(l.Home, filepath.Join(dir, "settings.json"), data); err != nil {
			return err
		}
	}
	l.changed = map[string]int{}
	total := 0
	for _, name := range names {
		n, err := l.open(ctx, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if n > 0 {
			l.changed[name] = n
		}
		total += len(l.roles[len(l.roles)-1].cases)
	}
	if err := readJSON(filepath.Join(l.Store, "unseen.json"), &l.unseen); err != nil {
		return err
	}
	if len(l.changed) == 0 {
		say(l.Out, "Instructions and tools are the same as in %s, for all %d cases.\n", l.Run, total)
		return nil
	}
	say(l.Out, "Instructions or tools have changed since %s:\n", l.Run)
	for _, name := range names {
		if n := l.changed[name]; n > 0 {
			say(l.Out, "  %-13s %d of %d cases\n", name, n, len(l.manifest.Roles[name].Prompts))
		}
	}
	switch l.Instructions {
	case "current":
		say(l.Out, "%s\n", "Using the current version. The stored answers of changed cases do not count, so the winner answers them again.")
		return nil
	case "frozen":
		return fmt.Errorf("this program has the current version. For the frozen one run: sh evals/models/frozen.sh %s try … --instructions frozen", l.Run)
	}
	return errors.New("choose --instructions frozen to compare the models alone, or --instructions current to see which is better today")
}

// open prepares one role and returns how many cases send something else now.
func (l *Later) open(ctx context.Context, name string) (changed int, err error) {
	if err := os.CopyFS(filepath.Join(l.Home, "sets", name), os.DirFS(filepath.Join(l.Store, "sets", name))); err != nil && !errors.Is(err, os.ErrExist) {
		return 0, err
	}
	frozen, err := os.ReadFile(filepath.Join(l.Store, "frozen", name+".json"))
	if err != nil {
		return 0, err
	}
	if err := writeUnder(l.Home, filepath.Join("frozen", name+".json"), frozen); err != nil {
		return 0, err
	}
	m := &Comparison{Home: l.Home, Setting: name, Parallel: l.Parallel, Fake: l.Fake, Build: l.Build, Skills: l.Skills, Out: io.Discard}
	if err := m.Open(); err != nil {
		return 0, err
	}
	if err := m.checkFrozen(3); err != nil {
		return 0, err
	}
	prompts, err := m.prompts(ctx, nil)
	if err != nil {
		return 0, err
	}
	same := map[string]bool{}
	for id, hash := range l.manifest.Roles[name].Prompts {
		same[id] = prompts[id] == hash
		if !same[id] {
			changed++
		}
	}
	stored, err := readTrials(filepath.Join(l.Store, "results", l.Run, "answers", name+".jsonl"))
	if err != nil {
		return 0, err
	}
	m.sizes = stored
	void := map[string]bool{}
	var out bytes.Buffer
	for _, r := range stored {
		if r.Void != "" {
			void[r.Case] = true
		} else if same[r.Case] {
			if err := json.MarshalWrite(&out, r, json.Deterministic(true)); err != nil {
				return 0, err
			}
			out.WriteByte('\n')
		}
	}
	if err := writeUnder(l.Home, filepath.Join("stored", name+".jsonl"), out.Bytes()); err != nil {
		return 0, err
	}
	if len(void) > 0 {
		say(l.Out, "%s: %d cases were renamed after %s, so the winner answers them again.\n", name, len(void), l.Run)
	}
	votes, err := os.ReadFile(filepath.Join(l.Store, "results", l.Run, "votes", name+".jsonl"))
	if err == nil {
		err = writeUnder(l.Home, filepath.Join("stored", name+"-votes.jsonl"), votes)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	l.roles = append(l.roles, m)
	return changed, m.readRecords()
}

type cost struct {
	turns   int
	credits float64
	ms      float64
}

func (c *cost) add(o cost, times float64) {
	c.turns += int(math.Round(float64(o.turns) * times))
	c.credits += o.credits * times
	c.ms += o.ms * times
}

// price estimates one turn on each case of a stage from what the reference used.
func (m *Comparison) price(model string, cases []scenario) cost {
	var sum tokens
	var ms, n float64
	reference := m.current()
	for _, r := range m.sizes {
		if r.Model != reference.Model || r.Level != reference.Level {
			continue
		}
		sum.Input += r.Tokens.Input
		sum.Cached += r.Tokens.Cached
		sum.Output += r.Tokens.Output
		ms += float64(r.MS)
		n++
	}
	if n == 0 {
		return cost{turns: len(cases)}
	}
	rate := m.rates(model)
	each := (float64(sum.Input-sum.Cached)*rate[0] + float64(sum.Cached)*rate[1] + float64(sum.Output)*rate[2]) / 1e6 / n
	if m.setting.turn.Call || m.setting.turn.Quick {
		each *= 2
	}
	k := float64(len(cases))
	return cost{len(cases), each * k, ms / n * k}
}

// Estimate prints the expected cost before anything runs. The low end is a
// model that fails the knock-out everywhere, the high end one that is good
// everywhere and close at three levels.
func (l *Later) Estimate() (low, likely, high cost) {
	say(l.Out, "\nExpected use of %s, from what the current winners needed:\n\n| Role | Compared with | Out at once | Likely | At most |\n|---|---|---|---|---|\n", l.Model)
	for _, m := range l.roles {
		s := [4]cost{}
		for i := range s {
			s[i] = m.price(l.Model, m.stage(i))
		}
		var fixed, a, b, c cost
		anchors := m.anchorCases(l.Anchors)
		fixed.add(m.price(m.current().Model, anchors), 1)
		var again []scenario
		for _, v := range m.cases {
			if t := m.count(m.current(), []scenario{v}, v.Stage == 3); !t.complete() {
				again = append(again, v)
			}
		}
		fixed.add(m.price(m.current().Model, again), 1.3)
		a.add(fixed, 1)
		a.add(s[0], 3)
		b.add(fixed, 1)
		b.add(s[0], 2)
		b.add(s[1], 2)
		b.add(s[2], 2)
		b.add(s[3], 4)
		c.add(fixed, 1)
		c.add(s[0], 4)
		c.add(s[1], 3)
		c.add(s[2], 3)
		c.add(s[3], 6)
		low.add(a, 1)
		likely.add(b, 1)
		high.add(c, 1)
		say(l.Out, "| %s | %s | %d turns, %.0f credits | %d turns, %.0f credits | %d turns, %.0f credits |\n", m.Setting, m.current(), a.turns, a.credits, b.turns, b.credits, c.turns, c.credits)
	}
	minutes := func(c cost) float64 { return c.ms / 60000 / float64(max(1, l.Parallel)) }
	say(l.Out, "| **All** | | %d turns, %.0f credits, %.0f min | **%d turns, %.0f credits, %.0f min** | %d turns, %.0f credits, %.0f min |\n\n", low.turns, low.credits, minutes(low), likely.turns, likely.credits, minutes(likely), high.turns, high.credits, minutes(high))
	return low, likely, high
}

// anchorCases are the first must-pass and filter cases. The winner answers
// them again, to notice a change of the service.
func (m *Comparison) anchorCases(n int) []scenario {
	list := slices.Concat(m.stage(0), m.stage(1))
	return list[:min(n, len(list))]
}

type drift struct {
	Cases   int     `json:"cases"`
	Changed int     `json:"changed"` // Different outcome than before.
	Slower  float64 `json:"slower"`  // Time today divided by the stored time.
}

func (m *Comparison) anchor(ctx context.Context, n int) (drift, error) {
	path := filepath.Join(m.dir, "anchors.jsonl")
	done, err := readTrials(path)
	if err != nil {
		return drift{}, err
	}
	stop, err := m.start()
	if err != nil {
		return drift{}, err
	}
	defer stop()
	before := m.count(m.current(), m.anchorCases(n), false)
	var now, then []int64
	d := drift{Slower: 1}
	for _, s := range m.anchorCases(n) {
		i := slices.IndexFunc(done, func(r trialRecord) bool { return r.Case == s.ID && r.Input == s.inputHash() })
		var r trialRecord
		if i >= 0 {
			r = done[i]
		} else {
			if r, err = m.trial(ctx, m.current(), s, 1, "anchor"); err != nil {
				return d, err
			}
			if err := appendTrial(path, r); err != nil {
				return d, err
			}
		}
		failures, _ := s.judge(r.Parts)
		old, ok := before.ms[s.ID]
		if !ok {
			continue // Its instructions changed.
		}
		d.Cases++
		passed := !slices.Contains(before.failed, s.ID) && !slices.Contains(before.missed, s.ID)
		if passed != (len(failures) == 0) {
			d.Changed++
		}
		now, then = append(now, r.MS), append(then, old)
	}
	if median(then) > 0 && median(now) > 0 {
		d.Slower = float64(median(now)) / float64(median(then))
	}
	return d, nil
}

// Compare runs the anchors and all stages for each role, then prints the table.
func (l *Later) Compare(ctx context.Context) error {
	if !l.Fake && l.MaxCredits <= 0 {
		return errors.New("a live run needs --max-credits, the most that it may use")
	}
	log, err := os.OpenFile(filepath.Join(l.Home, "log.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	for _, m := range l.roles {
		m.Out = log
		d, err := m.anchor(ctx, l.Anchors)
		if err != nil {
			return fmt.Errorf("%s: %w", m.Setting, err)
		}
		m.drift = d.Slower
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if err := writeUnder(m.dir, "drift.json", data); err != nil {
			return err
		}
		stage := 0
		for ; stage < 4; stage++ {
			if stage == 3 {
				if err := l.usedUnseen(m); err != nil {
					return err
				}
			}
			if err := m.Run(ctx, stage); err != nil {
				return fmt.Errorf("%s, stage %d: %w", m.Setting, stage, err)
			}
			if !m.alive(stage) {
				break
			}
		}
		say(l.Out, "%s finished at stage %d\n", m.Setting, min(stage, 3))
	}
	return l.Table()
}

// alive tells whether a level of the new model can still win.
func (m *Comparison) alive(stage int) bool {
	for c, v := range m.decide(stage).verdicts {
		if c != m.current() && (v.Status == "in" || v.Status == "done") {
			return true
		}
	}
	return false
}

func (l *Later) usedUnseen(m *Comparison) error {
	if l.Fake || slices.ContainsFunc(l.unseen[m.Setting], func(u struct {
		Date  string `json:"date"`
		Run   string `json:"run"`
		Model string `json:"model"`
	}) bool {
		return u.Model == l.Model && u.Run == l.Run
	}) {
		return nil
	}
	if l.unseen == nil {
		l.unseen = unseenUse{}
	}
	use := l.unseen[m.Setting]
	use = append(use, struct {
		Date  string `json:"date"`
		Run   string `json:"run"`
		Model string `json:"model"`
	}{time.Now().Format(time.DateOnly), l.Run, l.Model})
	l.unseen[m.Setting] = use
	data, err := json.Marshal(l.unseen, json.Deterministic(true), jsontext.WithIndent(" "))
	if err != nil {
		return err
	}
	return writeUnder(l.Store, "unseen.json", append(data, '\n'))
}

// difference compares two combinations on the cases that both ran. The margin
// is a 95% interval. Without a single different case it is what so few cases
// can still hide.
func (m *Comparison) difference(a, b combo) (x, y, gap, margin float64, cases int) {
	mean := func(c combo, s scenario) (float64, bool) {
		sum, n := 0.0, 0.0
		for _, r := range m.records[c] {
			if r.Case == s.ID && r.Kind == "" {
				n++
				if r.Passed {
					sum++
				}
			}
		}
		return 100 * sum / max(n, 1), n > 0
	}
	type pair struct{ w, d float64 }
	var pairs []pair
	var weight float64
	for _, s := range m.cases {
		p, ok := mean(a, s)
		q, both := mean(b, s)
		if !ok || !both {
			continue
		}
		cases++
		weight += s.Weight
		x += s.Weight * p
		y += s.Weight * q
		pairs = append(pairs, pair{s.Weight, p - q})
	}
	if cases == 0 {
		return 0, 0, 0, 100, 0
	}
	x, y = x/weight, y/weight
	gap = x - y
	var squares float64
	for _, p := range pairs {
		squares += p.w * p.w * (p.d - gap) * (p.d - gap)
	}
	margin = max(1.96*math.Sqrt(squares)/weight, 300/float64(max(cases, 3)))
	return x, y, gap, min(margin, 100), cases
}

// Table prints the result for every role with its uncertainty.
func (l *Later) Table() error {
	say(l.Out, "\n%s against the winners of %s, on the %s instructions:\n\n| Role | Winner so far | Best level | Quality | Difference (95%%) | Time | Credits | Blind votes | Result |\n|---|---|---|---|---|---|---|---|---|\n", l.Model, l.Run, map[bool]string{true: "current", false: "frozen"}[l.Instructions == "current"])
	var notes []string
	for _, m := range l.roles {
		var d drift
		if err := readJSON(filepath.Join(m.dir, "drift.json"), &d); err != nil {
			return err
		}
		m.drift = cmp.Or(d.Slower, 1)
		row, err := m.row()
		if err != nil {
			return err
		}
		say(l.Out, "%s\n", row)
		if d.Changed > 0 && 3*d.Changed > d.Cases {
			notes = append(notes, fmt.Sprintf("%s: the winner now answers %d of %d repeated cases differently. The service has probably changed, so run the winner again before you decide.", m.Setting, d.Changed, d.Cases))
		}
		if !l.Fake && (d.Slower > 1.5 || d.Slower > 0 && d.Slower < 0.67) {
			notes = append(notes, fmt.Sprintf("%s: the service takes %.1f times as long as when the results were stored. Times are corrected for that.", m.Setting, d.Slower))
		}
		if n := len(l.unseen[m.Setting]); n >= wornOut {
			notes = append(notes, fmt.Sprintf("%s: its unseen cases were used %d times. Write new ones before you trust a small difference.", m.Setting, n))
		}
	}
	for i, n := range notes {
		if i == 0 {
			say(l.Out, "\n")
		}
		say(l.Out, "%s\n", "- "+n)
	}
	return nil
}

func (m *Comparison) row() (string, error) {
	reference := m.current()
	stage := 3
	for ; stage > 0; stage-- {
		if d := m.decide(stage); d.blocked == "" && slices.ContainsFunc(slices.Collect(maps.Values(d.verdicts)), func(v verdict) bool { return v.Stage == stage }) {
			break
		}
	}
	d := m.decide(stage)
	var best combo
	var top float64
	reasons := []string{}
	for _, c := range slices.SortedFunc(maps.Keys(d.verdicts), m.compareCombos) {
		v := d.verdicts[c]
		if c == reference {
			continue
		}
		if v.Status == "out" {
			reasons = append(reasons, c.Level+" "+v.Reason)
			continue
		}
		if v.Status != "done" || v.Stage < stage {
			continue
		}
		if x, _, _, _, n := m.difference(c, reference); n > 0 && (best == combo{} || x > top) {
			best, top = c, x
		}
	}
	if best == (combo{}) {
		return fmt.Sprintf("| %s | %s | – | – | – | – | – | – | out: %s |", m.Setting, reference, cmp.Or(strings.Join(reasons, "; "), "not finished")), nil
	}
	x, y, gap, margin, n := m.difference(best, reference)
	mine, theirs := paceOf(m.records[best]), paceOf(m.records[reference])
	faster := float64(mine.MedianMS) / float64(max(1, theirs.MedianMS)) / m.drift
	cheaper := mine.Per100 / max(theirs.Per100, 1e-9)
	verdict := "no clear difference"
	switch {
	case gap > margin:
		verdict = "**better**"
	case gap < -margin:
		verdict = "worse"
	case faster <= 0.8 || cheaper <= 0.8:
		verdict = "no clear difference, but"
		if faster <= 0.8 {
			verdict += " faster"
		}
		if cheaper <= 0.8 {
			verdict += " cheaper"
		}
	}
	votes, _, err := m.votes()
	if err != nil {
		return "", err
	}
	// The first grader saw every pair. The second one only checks it.
	graded := map[string]int{}
	for _, v := range votes {
		graded[v.Grader]++
	}
	main := ""
	for _, name := range slices.Sorted(maps.Keys(graded)) {
		if main == "" || graded[name] > graded[main] {
			main = name
		}
	}
	wins, losses, ties := 0, 0, 0
	for _, v := range votes {
		switch {
		case v.Grader != main:
		case v.First != best.String() && v.Second != best.String():
		case v.Better == "tie":
			ties++
		case (v.Better == "first") == (v.First == best.String()):
			wins++
		default:
			losses++
		}
	}
	blind := "not graded yet"
	if wins+losses+ties > 0 {
		blind = fmt.Sprintf("%d better, %d worse, %d ties", wins, losses, ties)
	}
	return fmt.Sprintf("| %s | %s | %s | %.0f%% against %.0f%% on %d cases | %+.0f ± %.0f points | %.2f× | %.2f× | %s | %s |", m.Setting, reference, best.Level, x, y, n, gap, margin, faster, cheaper, blind, verdict), nil
}
