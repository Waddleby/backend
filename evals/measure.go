package evals

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// numbers describe one combination in a report.
type numbers struct {
	Model     string   `json:"model"`
	Level     string   `json:"level"`
	Current   bool     `json:"current,omitzero"`
	Stage     int      `json:"stage"`
	Status    string   `json:"status"`
	Reason    string   `json:"reason,omitempty"`
	Cases     int      `json:"cases"`
	Quality   float64  `json:"quality"`            // Weighted percent over all cases so far.
	Unseen    *float64 `json:"fullSet,omitempty"`  // Stage 3 alone.
	Missed    []string `json:"missed,omitempty"`   // Must-pass cases that failed twice.
	Unsteady  []string `json:"unsteady,omitempty"` // Must-pass cases that failed once.
	Failed    []string `json:"failed,omitempty"`   // Other failed cases.
	Turns     int      `json:"turns"`              // Including repeats.
	MedianMS  int64    `json:"medianMs"`           // Under shared load.
	SlowMS    int64    `json:"p95Ms"`
	FirstMS   int64    `json:"medianFirstMs"`
	PreviewMS int64    `json:"medianPreviewMs"`
	Per100    float64  `json:"creditsPer100"`
	Cached    float64  `json:"cachedShare"`  // Share of all input tokens.
	Output    float64  `json:"outputTokens"` // Mean per case.
	Reasoning float64  `json:"reasoningTokens"`
	Refused   float64  `json:"refusedCalls"`        // Tool calls per 100 turns that the agent turned down.
	Quiet     *pace    `json:"quietSpeed,omitzero"` // Alone and alternating.
}

type pace struct {
	Turns     int     `json:"turns"`
	MedianMS  int64   `json:"medianMs"`
	SlowMS    int64   `json:"p95Ms"`
	FirstMS   int64   `json:"medianFirstMs"`
	PreviewMS int64   `json:"medianPreviewMs"`
	Cached    float64 `json:"cachedShare"`
	Per100    float64 `json:"creditsPer100"`
}

// say writes progress. A closed terminal must not end a paid run.
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

func quantile(list []int64, q float64) int64 {
	if len(list) == 0 {
		return 0
	}
	list = slices.Sorted(slices.Values(list))
	return list[min(len(list)-1, int(q*float64(len(list))))]
}

func paceOf(list []trialRecord) pace {
	var all, first, preview []int64
	var credits float64
	var t tokens
	for _, r := range list {
		all = append(all, r.MS)
		if r.FirstMS > 0 {
			first = append(first, r.FirstMS)
		}
		if r.PreviewMS > 0 {
			preview = append(preview, r.PreviewMS)
		}
		credits += r.Credits
		t.Input += r.Tokens.Input
		t.Cached += r.Tokens.Cached
	}
	n := float64(max(1, len(list)))
	return pace{len(list), median(all), quantile(all, 0.95), median(first), median(preview), float64(t.Cached) / float64(max(1, t.Input)), 100 * credits / n}
}

func (m *Comparison) speeds() (map[combo][]trialRecord, error) {
	list, err := readTrials(filepath.Join(m.dir, "speed.jsonl"))
	by := map[combo][]trialRecord{}
	for _, r := range list {
		if r.Error == "" {
			c := combo{r.Model, r.Level}
			by[c] = append(by[c], r)
		}
	}
	return by, err
}

func (m *Comparison) summary(stage int) ([]numbers, decisions, error) {
	d := m.decide(stage)
	speeds, err := m.speeds()
	if err != nil {
		return nil, d, err
	}
	var rows []numbers
	for _, c := range slices.SortedFunc(maps.Keys(d.verdicts), m.compareCombos) {
		v := d.verdicts[c]
		n := numbers{Model: c.Model, Level: c.Level, Current: c == m.current(), Stage: v.Stage, Status: v.Status, Reason: v.Reason}
		var cases []scenario
		for s := range min(stage, v.Stage, 2) + 1 {
			cases = append(cases, m.stage(s)...)
		}
		t := m.count(c, cases, false)
		if v.Stage == 3 {
			full := m.count(c, m.stage(3), true)
			if full.done > 0 {
				p := full.percent()
				n.Unseen = &p
			}
			t.score, t.weight, t.open = t.score+full.score, t.weight+full.weight, t.open+full.open
			t.missed, t.failed = append(t.missed, full.missed...), append(t.failed, full.failed...)
			t.done += full.done
		}
		n.Cases, n.Quality, n.Missed, n.Unsteady, n.Failed = t.done, t.percent(), t.missed, t.unsteady, t.failed
		list := m.records[c]
		p := paceOf(list)
		n.Turns, n.MedianMS, n.SlowMS, n.FirstMS, n.PreviewMS, n.Per100, n.Cached = p.Turns, p.MedianMS, p.SlowMS, p.FirstMS, p.PreviewMS, p.Per100, p.Cached
		for _, r := range list {
			n.Output += float64(r.Tokens.Output) / float64(len(list))
			n.Reasoning += float64(r.Tokens.Reasoning) / float64(len(list))
			for _, p := range r.Parts {
				n.Refused += 100 * float64(len(p.Trace.Rejected)) / float64(len(list))
			}
		}
		if list := speeds[c]; len(list) > 0 {
			q := paceOf(list)
			n.Quiet = &q
		}
		rows = append(rows, n)
	}
	return rows, d, nil
}

// Status prints every combination with its result and reason.
func (m *Comparison) Status(stage int) error {
	rows, d, err := m.summary(stage)
	if err != nil {
		return err
	}
	say(m.Out, "\n%s, stage %d. Current setting %s\n", m.Setting, stage, m.current())
	if d.blocked != "" {
		say(m.Out, "Blocked: %s\n", d.blocked)
	}
	for _, r := range rows {
		mark := " "
		if r.Current {
			mark = "*"
		}
		say(m.Out, "%s %-20s %-8s S%d %-8s %3d cases %4.0f%%  %6.1f s  %7.2f credits/100  %s\n", mark, r.Model, r.Level, r.Stage, r.Status, r.Cases, r.Quality, float64(r.MedianMS)/1000, r.Per100, r.Reason)
	}
	var v sharedState
	if err := m.shared.change(func(now *sharedState) { v = *now }); err != nil {
		return err
	}
	mine := v.Used[budgetOf(m.Setting)]
	var rules policy
	if err := readJSON(filepath.Join(filepath.Dir(m.shared.dir), "policy.json"), &rules); err != nil {
		return err
	}
	limit := rules.Guides[budgetOf(m.Setting)]
	var all Budget
	for _, b := range v.Used {
		all.Turns += b.Turns
		all.Credits += b.Credits
	}
	_, err = fmt.Fprintf(m.Out, "Used by this role: %d turns (guide %d), %.1f credits (guide %.0f). All roles: %d of %d turns, %.1f of %.0f credits.\n",
		mine.Turns, limit.Turns, mine.Credits, limit.Credits, all.Turns, m.shared.limits.Turns, all.Credits, m.shared.limits.Credits)
	return errors.Join(err, m.shared.stopped())
}

// Report writes all numbers for the final report.
func (m *Comparison) Report(stage int) error {
	rows, d, err := m.summary(stage)
	if err != nil {
		return err
	}
	if d.blocked != "" {
		return errors.New(d.blocked)
	}
	out := map[string]any{"setting": m.Setting, "stage": stage, "current": m.current().String(), "frozen": m.frozen, "combinations": rows}
	data, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return err
	}
	path := filepath.Join(m.dir, "summary.json")
	if err := replaceFile(path, data); err != nil {
		return err
	}
	_, err = fmt.Fprintln(m.Out, path)
	return err
}

// Speed measures the finalists alone, one turn at a time and in changing
// order, so that every combination meets the same conditions. It waits for
// quiet and lets the others go on after ten minutes.
func (m *Comparison) Speed(ctx context.Context, repeat, count int) error {
	if err := m.checkFrozen(1); err != nil {
		return err
	}
	var combos []combo
	for _, model := range m.Models {
		for _, level := range m.Levels {
			if slices.Contains(m.levels(model), level) {
				combos = append(combos, combo{model, level})
			}
		}
	}
	if len(combos) == 0 {
		d := m.decide(3)
		if d.blocked != "" {
			return errors.New(d.blocked)
		}
		combos = d.final
	}
	cases := slices.Concat(m.stage(1), m.stage(0))
	cases = cases[:min(count, len(cases))]
	done, err := m.speeds()
	if err != nil {
		return err
	}
	stop, err := m.start()
	if err != nil {
		return err
	}
	defer stop()
	type timed struct {
		job
		tier string
	}
	tiers := []string{""}
	if m.Tiers {
		tiers = []string{"default", "priority"}
	}
	var jobs []timed
	for n := 1; n <= repeat; n++ {
		for _, s := range cases {
			var order []timed
			for _, c := range combos {
				for _, tier := range tiers {
					order = append(order, timed{job{c, s, n}, tier})
				}
			}
			rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			for _, j := range order {
				if !slices.ContainsFunc(done[j.combo], func(r trialRecord) bool {
					return r.Case == s.ID && r.Trial == n && r.Input == s.inputHash() && (j.tier == "" || r.Priority == (j.tier == "priority"))
				}) {
					jobs = append(jobs, j)
				}
			}
		}
	}
	for len(jobs) > 0 {
		say(m.Out, "waiting for quiet, %d turns left\n", len(jobs))
		leave, err := m.shared.quiet(ctx, m.Setting)
		if err != nil {
			return err
		}
		for end := time.Now().Add(quietLimit); len(jobs) > 0 && time.Now().Before(end); jobs = jobs[1:] {
			j := jobs[0]
			m.tier = j.tier
			r, err := m.trial(ctx, j.combo, j.s, j.trial, "speed")
			m.tier = ""
			if err == nil {
				err = appendTrial(filepath.Join(m.dir, "speed.jsonl"), r)
			}
			if err != nil {
				return errors.Join(err, leave())
			}
			say(m.Out, "%-22s %-28s #%d %6d ms\n", j.combo, j.s.ID, j.trial, r.MS)
		}
		if err := leave(); err != nil {
			return err
		}
	}
	return m.Status(1)
}

// pretend answers like the offline control. It fails, waits and refuses often
// enough to try every rule without a provider.
func (m *Comparison) pretend(ctx context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error, opts inference.Options) (turn.Answer, error) {
	use := opts.Preference(r)
	if err := m.shared.connecting(ctx); err != nil {
		return turn.Answer{}, err
	}
	ms := map[string]int64{"none": 10, "low": 15, "medium": 25, "high": 45, "xhigh": 80}[use.Effort]
	x := inference.Exchange{Started: time.Now(), Model: use.Model, FirstMS: ms / 2, MS: ms}
	if err := pause(ctx, time.Duration(ms)*time.Millisecond); err != nil {
		return turn.Answer{}, err
	}
	if rand.N(40) == 0 {
		x.Error = "rate_limit_exceeded"
		opts.Observed(x)
		return turn.Answer{}, turn.ErrOverloaded
	}
	x.Input, x.Cached, x.Output, x.Reasoning = 6000, 2000, 300, 100
	owner := r.History[len(r.History)-1].Body
	for _, c := range m.cases {
		for _, s := range c.turns() {
			if len(c.Steps) == 0 {
				q, err := s.request()
				if err != nil || q.History[len(q.History)-1].Body != owner {
					continue
				}
			} else if s.Owner != owner && r.Interactive {
				continue
			}
			x.Calls = s.Replay.Calls
			opts.Observed(x)
			// Weak models fail more, and more so with little reasoning.
			chance := map[string]int{"gpt-6-luna": 45, "gpt-6.1-terra": 12, "gpt-6.2-sol": 5, "fake-worse": 60, "fake-new": 2}[use.Model]
			if use.Effort == "none" || use.Effort == "low" {
				chance *= 2
			}
			if rand.N(100) < chance {
				return turn.Answer{Final: "I do not know."}, nil
			}
			if s.Site != nil {
				for _, call := range s.Replay.Calls {
					if err := siteCall(call, r.Act); err != nil {
						return turn.Answer{}, err
					}
				}
				return turn.Answer{Final: s.Replay.Reply}, nil
			}
			a, err := replay(ctx, s, r, opts.Skills, opts.Trace)
			a.Metrics.ModelRounds, a.Metrics.Tokens = 1, 6300
			return a, err
		}
	}
	return turn.Answer{}, errors.New("no control for this turn")
}

func (m *Comparison) parseCombo(s string) (combo, error) {
	model, level, ok := strings.Cut(s, "/")
	if c := (combo{model, level}); !ok || c != m.current() && (!slices.Contains(m.models(), model) || !slices.Contains(m.levels(model), level)) {
		return combo{}, fmt.Errorf("%q is not a model/level pair such as gpt-6.2-sol/low", cmp.Or(s, "(empty)"))
	}
	return combo{model, level}, nil
}
