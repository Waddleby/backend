package evals

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// tally sums up what is known about one combination on some cases.
type tally struct {
	cases, done   int
	weight, score float64 // Score counts weighted passes, up to weight.
	open          float64 // Weight of cases without a result yet.
	missed        []string
	unsteady      []string
	failed        []string
	ms            map[string]int64
	jobs          []job
}

func (t tally) complete() bool { return len(t.jobs) == 0 && t.cases > 0 }
func (t tally) clean() bool {
	return t.complete() && len(t.failed) == 0 && len(t.missed) == 0
}
func (t tally) percent() float64 {
	if t.weight == t.open {
		return 0
	}
	return 100 * t.score / (t.weight - t.open)
}

// best is the result if everything that is left passes.
func (t tally) best() float64 { return 100 * (t.score + t.open) / t.weight }

func median(list []int64) int64 {
	if len(list) == 0 {
		return 0
	}
	list = slices.Sorted(slices.Values(list))
	return list[len(list)/2]
}

// count reads the results of some cases. A failed must-pass case is repeated
// once before it counts. In the full set every case runs twice, and a third
// time if the two differ.
func (m *Comparison) count(c combo, cases []scenario, full bool) tally {
	t := tally{ms: map[string]int64{}}
	for _, s := range cases {
		t.cases++
		t.weight += s.Weight
		var runs []trialRecord
		for _, r := range m.records[c] {
			if r.Case == s.ID && r.Kind == "" && !slices.ContainsFunc(runs, func(v trialRecord) bool { return v.Trial == r.Trial }) {
				runs = append(runs, r)
			}
		}
		slices.SortFunc(runs, func(a, b trialRecord) int { return cmp.Compare(a.Trial, b.Trial) })
		passes, want := 0, 1
		var ms []int64
		for _, r := range runs {
			if r.Passed {
				passes++
			}
			ms = append(ms, r.MS)
		}
		if full {
			want = max(2, m.Repeats)
			if len(runs) >= 2 && passes%len(runs) != 0 {
				want = max(want, 3)
			}
		} else if s.Must && len(runs) > 0 && !runs[0].Passed {
			want = 2
		}
		if len(runs) < want {
			t.open += s.Weight
			for n := 1; n <= want; n++ {
				if !slices.ContainsFunc(runs, func(r trialRecord) bool { return r.Trial == n }) {
					t.jobs = append(t.jobs, job{c, s, n})
				}
			}
			continue
		}
		t.done++
		t.ms[s.ID] = median(ms)
		switch {
		case full:
			t.score += s.Weight * float64(passes) / float64(len(runs))
			if s.Must && 2*passes < len(runs) {
				t.missed = append(t.missed, s.ID)
			} else if passes < len(runs) {
				t.failed = append(t.failed, s.ID)
			}
		case runs[0].Passed:
			t.score += s.Weight
		case s.Must && passes > 0:
			t.score += s.Weight
			t.unsteady = append(t.unsteady, s.ID)
		case s.Must:
			t.missed = append(t.missed, s.ID)
		default:
			t.failed = append(t.failed, s.ID)
		}
	}
	return t
}

// slower returns how many times longer a combination takes on shared cases.
func (t tally) slower(than tally, drift float64) (factor float64, cases int) {
	var mine, theirs []int64
	for id, ms := range t.ms {
		if other, ok := than.ms[id]; ok {
			mine, theirs = append(mine, ms), append(theirs, other)
		}
	}
	// Nobody notices a difference between two very short turns.
	if len(mine) == 0 || median(theirs) == 0 || median(mine) < 500 {
		return 0, 0
	}
	return float64(median(mine)) / float64(median(theirs)) / drift, len(mine)
}

// verdict tells where a combination stands. Status is in, done, out, skipped
// or waiting.
type verdict struct {
	Stage  int
	Status string
	Reason string
}

type decisions struct {
	verdicts map[combo]verdict
	jobs     []job
	blocked  string
	final    []combo // Reached the full set, best first.
}

// decide applies the stage rules to all results so far. It has no memory of
// its own, so a repeated or resumed run always continues at the same point.
//
//   - Stage 0: a model that misses a must-pass case twice at medium gets one
//     try at its highest level. If it fails there too, the model is out.
//   - Stage 1: go down from medium while everything passes, and up only if
//     something is missing.
//   - Stage 2: at most four combinations besides the current setting.
//   - Stage 3: the best two, and a third only within the margin of error.
func (m *Comparison) decide(stage int) decisions {
	d := decisions{verdicts: map[combo]verdict{}}
	current := m.current()
	mark := func(c combo, stage int, status, reason string) { d.verdicts[c] = verdict{stage, status, reason} }
	out := func(c combo) bool { return d.verdicts[c].Status == "out" }
	limit := 4.0
	if m.setting.waits {
		limit = 2
	}
	knock, quick := m.stage(0), slices.Concat(m.stage(0), m.stage(1))
	add := func(c combo, at int, t tally) {
		if at == stage {
			d.jobs = append(d.jobs, t.jobs...)
		} else if !t.complete() && d.blocked == "" && m.current() != c {
			d.blocked = fmt.Sprintf("stage %d is not finished for %s", at, c)
		}
	}
	missed := func(t tally) string { return "missed twice: " + strings.Join(t.missed, ", ") }

	// Stage 0.
	start := map[string]string{}
	for _, model := range m.models() {
		levels := m.levels(model)
		top := levels[len(levels)-1]
		for _, l := range levels {
			mark(combo{model, l}, 0, "waiting", "")
		}
		middle := middleOf(levels)
		first := combo{model, middle}
		if reason := m.dropped[first.String()]; reason != "" {
			mark(first, 0, "out", "dropped by hand: "+reason)
		}
		t := m.count(first, knock, false)
		if len(t.missed) == 0 && !t.complete() {
			mark(first, 0, "in", "")
			add(first, 0, t)
			continue
		}
		if len(t.missed) == 0 {
			start[model] = middle
			if !out(first) {
				mark(first, 0, "done", "passed the knock-out")
			}
			continue
		}
		mark(first, 0, "out", missed(t))
		highest := combo{model, top}
		t = m.count(highest, knock, false)
		if len(t.missed) == 0 && !t.complete() {
			mark(highest, 0, "in", "last try after medium failed")
			add(highest, 0, t)
			continue
		}
		if len(t.missed) == 0 {
			start[model] = top
			mark(highest, 0, "done", "passed the knock-out after medium failed")
			continue
		}
		mark(highest, 0, "out", missed(t))
		for _, l := range levels {
			if c := (combo{model, l}); !out(c) {
				mark(c, 0, "skipped", "the model failed must-pass cases at medium and "+top)
			}
		}
	}
	if stage == 0 {
		return d
	}

	// Stage 1. The current setting always runs, as the measure for the others.
	base := m.count(current, quick, false)
	add(current, 1, base)
	if stage > 1 && !base.complete() && d.blocked == "" {
		d.blocked = "stage 1 is not finished for the current setting " + current.String()
	}
	if len(start) == 0 && slices.ContainsFunc(m.models(), func(model string) bool { return d.verdicts[combo{model, middleOf(m.levels(model))}].Status == "in" }) {
		d.blocked = "stage 0 is not finished for any model"
	}
	type ranked struct {
		combo combo
		tally tally
	}
	var good []ranked
	better := func(list []ranked, than float64, not combo) int {
		n := 0
		for _, r := range list {
			if r.combo != not && r.tally.complete() && r.tally.percent() > than {
				n++
			}
		}
		return n
	}
	// weigh returns why a combination is out, before it ran everything if possible.
	weigh := func(c combo, t, base tally, rivals []ranked, places int) string {
		if reason := m.dropped[c.String()]; reason != "" {
			return "dropped by hand: " + reason
		}
		if len(t.missed) > 0 {
			return missed(t)
		}
		if factor, n := t.slower(base, m.drift); c != current && n >= 5 && factor > limit {
			return fmt.Sprintf("too slow: %.1f times the current setting on %d cases, allowed %.0f", factor, n, limit)
		}
		if c != current && !t.complete() && better(rivals, t.best(), c) >= places {
			return fmt.Sprintf("can reach %.0f%% at most, and %d others are better", t.best(), places)
		}
		return ""
	}
	// Everything that has complete results competes for the four places.
	for _, model := range m.models() {
		for _, l := range m.levels(model) {
			c := combo{model, l}
			if t := m.count(c, quick, false); t.complete() && len(t.missed) == 0 && c != current && m.dropped[c.String()] == "" && start[model] != "" {
				good = append(good, ranked{c, t})
			}
		}
	}
	const places = 4
	for _, model := range m.models() {
		if start[model] == "" {
			if levels := m.levels(model); stage > 1 && d.blocked == "" && !out(combo{model, levels[len(levels)-1]}) {
				d.blocked = "stage 0 is not finished for " + model
			}
			continue
		}
		levels := m.levels(model)
		// visit returns the results at a level and whether they are final.
		visit := func(l string) (tally, bool) {
			c := combo{model, l}
			t := m.count(c, quick, false)
			if reason := weigh(c, t, base, good, places); reason != "" {
				mark(c, 1, "out", reason)
				return t, true
			}
			if !t.complete() {
				mark(c, 1, "in", "")
				add(c, 1, t)
				return t, false
			}
			mark(c, 1, "done", fmt.Sprintf("%.0f%% in the quick filter", t.percent()))
			return t, true
		}
		skip := func(reason string, list ...string) {
			for _, l := range list {
				if c := (combo{model, l}); d.verdicts[c].Status == "waiting" {
					mark(c, 1, "skipped", reason)
				}
			}
		}
		middle := middleOf(levels)
		at := slices.Index(levels, middle)
		lower, higher := levels[:at], levels[at+1:]
		if start[model] != middle {
			skip("medium missed must-pass cases", lower...)
			_, final := visit(start[model])
			switch {
			case !final:
			case out(combo{model, start[model]}):
				skip("the highest level is out", higher...)
			case len(higher) > 1:
				visit(higher[len(higher)-2])
			}
			continue
		}
		t, final := visit(middle)
		if !final {
			continue
		}
		if t.clean() || strings.HasPrefix(d.verdicts[combo{model, middle}].Reason, "too slow") {
			skip("medium passed everything or was too slow, so more reasoning has nothing to gain", higher...)
			for i, l := range slices.Backward(lower) {
				t, final := visit(l)
				if !final {
					break
				}
				if !t.clean() {
					skip(l+" already failed cases", levels[:i]...)
					break
				}
			}
			continue
		}
		skip("medium already failed cases", lower...)
		if len(higher) == 0 {
			continue
		}
		next := higher[0]
		up, final := visit(next)
		if !final {
			continue
		}
		switch {
		case up.clean():
			skip(next+" passed everything", higher[1:]...)
		case out(combo{model, next}):
			skip(next+" is out", higher[1:]...)
		case up.percent() <= t.percent():
			skip(next+" was not better than "+middle, higher[1:]...)
		case len(higher) > 1:
			visit(higher[1])
		}
	}
	if v := d.verdicts[current]; v.Status != "done" {
		note := "current setting, always measured"
		switch v.Status {
		case "out":
			note += ". By the rules it would be out: " + v.Reason
		case "skipped":
			note += ". " + v.Reason
		}
		status := "in"
		if base.complete() {
			status = "done"
		}
		mark(current, max(v.Stage, 1), status, note)
	}
	if stage == 1 || d.blocked != "" {
		return d
	}

	// Stage 2.
	order := func(list []ranked) {
		slices.SortStableFunc(list, func(a, b ranked) int {
			return cmp.Or(cmp.Compare(math.Round(b.tally.percent()), math.Round(a.tally.percent())),
				cmp.Compare(len(a.tally.unsteady), len(b.tally.unsteady)), cmp.Compare(medianOf(a.tally), medianOf(b.tally)))
		})
	}
	good = slices.DeleteFunc(good, func(r ranked) bool { return d.verdicts[r.combo].Status != "done" })
	order(good)
	for i, r := range good {
		if i >= places {
			mark(r.combo, 1, "out", fmt.Sprintf("place %d in the quick filter with %.0f%%, four go on", i+1, r.tally.percent()))
		}
	}
	good = good[:min(len(good), places)]
	short := slices.Concat(quick, m.stage(2))
	base = m.count(current, short, false)
	add(current, 2, base)
	if stage > 2 && !base.complete() {
		d.blocked = "stage 2 is not finished for the current setting " + current.String()
	}
	next := make([]ranked, len(good))
	for i, r := range good {
		next[i] = ranked{r.combo, m.count(r.combo, short, false)}
	}
	var left []ranked
	for _, r := range next {
		if reason := weigh(r.combo, r.tally, base, next, 2); reason != "" {
			mark(r.combo, 2, "out", reason)
			continue
		}
		if !r.tally.complete() {
			mark(r.combo, 2, "in", "")
			add(r.combo, 2, r.tally)
			continue
		}
		mark(r.combo, 2, "done", fmt.Sprintf("%.0f%% on the short list", r.tally.percent()))
		left = append(left, r)
	}
	if base.complete() {
		mark(current, 2, "done", fmt.Sprintf("current setting, %.0f%% on the short list", base.percent()))
	} else {
		mark(current, 2, "in", "current setting, always measured")
	}
	if stage == 2 || d.blocked != "" {
		return d
	}

	// Stage 3.
	order(left)
	for i, r := range left {
		if i < 2 {
			d.final = append(d.final, r.combo)
			continue
		}
		gap, margin := m.margin(left[1].combo, r.combo, short)
		if i == 2 && gap <= margin {
			d.final = append(d.final, r.combo)
			continue
		}
		mark(r.combo, 2, "out", fmt.Sprintf("place %d on the short list with %.0f%%, %.0f points behind with a margin of %.0f", i+1, r.tally.percent(), gap, margin))
	}
	if !slices.Contains(d.final, current) {
		d.final = append(d.final, current)
	}
	for _, c := range d.final {
		t := m.count(c, m.stage(3), true)
		if t.complete() {
			mark(c, 3, "done", fmt.Sprintf("%.0f%% in the full set", t.percent()))
			continue
		}
		mark(c, 3, "in", "")
		d.jobs = append(d.jobs, t.jobs...)
	}
	return d
}

func medianOf(t tally) int64 {
	var ms []int64
	for _, v := range t.ms {
		ms = append(ms, v)
	}
	return median(ms)
}

// margin compares two combinations case by case. The margin is one standard
// error of the difference, in points.
func (m *Comparison) margin(a, b combo, cases []scenario) (gap, margin float64) {
	var sum, squares, weight float64
	for _, s := range cases {
		one := []scenario{s}
		x := s.Weight * (m.count(a, one, false).percent() - m.count(b, one, false).percent())
		sum += x
		squares += x * x
		weight += s.Weight
	}
	if weight == 0 {
		return 0, 0
	}
	return sum / weight, math.Sqrt(squares) / weight
}
