package evals

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

const oneCase = `{"id":"%s","purpose":"Test","mode":"preferences","stage":%d,"must":%t,"owner":"{\"n\":\"%s\"}","replay":{"reply":"yes"},"want":{"proposals":[],"reply":"yes"}}`

// comparison sets up made-up cases: 3 for the knock-out, 6, 15 and 10.
func comparison(t *testing.T, settings ...string) string {
	t.Helper()
	home := t.TempDir()
	for _, setting := range settings {
		dir := filepath.Join(home, "sets", setting)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for stage, n := range []int{3, 6, 15, 10} {
			for i := range n {
				id := fmt.Sprintf("s%d-%02d", stage, i)
				if err := os.WriteFile(filepath.Join(dir, id+".json"), fmt.Appendf(nil, oneCase, id, stage, i == 0, id), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	limits := `{"parallel":3,"parallelPerSetting":2,"connectionsPerMinute":1000,"turns":2000,"credits":1000}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(limits), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

type script func(c combo, id string) (string, error)

func opened(t *testing.T, home string, answer script, turns *atomic.Int64) *Comparison {
	t.Helper()
	m := &Comparison{Home: home, Setting: "owl", Parallel: 2, Out: io.Discard}
	if err := m.Open(); err != nil {
		t.Fatal(err)
	}
	m.shared.unit = time.Millisecond
	m.run = func(_ context.Context, r turn.Request, _ <-chan turn.Update, _ func(string) error, o inference.Options) (turn.Answer, error) {
		turns.Add(1)
		time.Sleep(5 * time.Millisecond) // A busy machine must not make one side look too slow.
		var in struct{ N string }
		if err := json.Unmarshal([]byte(r.History[0].Body), &in, json.MatchCaseInsensitiveNames(true)); err != nil {
			return turn.Answer{}, err
		}
		o.Observed(inference.Exchange{Started: time.Now(), Input: 1000, Output: 100})
		text, err := answer(combo{o.Use.Model, o.Use.Effort}, in.N)
		return turn.Answer{Final: text, Metrics: turn.Metrics{Tokens: 1100, ModelRounds: 1}}, err
	}
	return m
}

// Bad models leave after the knock-out, one unlucky answer costs nothing, and
// a finished stage never runs again.
func TestComparisonStages(t *testing.T) {
	home := comparison(t, "owl")
	var turns atomic.Int64
	unlucky := map[string]bool{}
	answer := func(c combo, id string) (string, error) {
		switch {
		case c.Model == "gpt-6-luna" && id == "s0-01":
			return "no", nil
		case c.Model == "gpt-6.1-terra" && c.Level == "medium" && id == "s0-02":
			return "no", nil // xhigh passes.
		case c.Model == "gpt-6.2-sol" && c.Level == "low" && id == "s1-03":
			return "no", nil
		case c.Model == "gpt-6.2-sol" && id == "s0-00" && !unlucky[c.String()]:
			unlucky[c.String()] = true
			return "no", nil
		}
		return "yes", nil
	}
	m := opened(t, home, answer, &turns)
	m.Parallel = 1
	if err := m.Run(t.Context(), 0); err == nil || !strings.Contains(err.Error(), "not frozen") {
		t.Fatal("unfrozen cases ran:", err)
	}
	for stage := range 4 {
		if err := m.Freeze(t.Context(), stage, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Run(t.Context(), 2); err == nil {
		t.Fatal("stage 2 ran before the filter")
	}
	for stage := range 4 {
		if err := m.Run(t.Context(), stage); err != nil {
			t.Fatalf("stage %d: %v", stage, err)
		}
	}
	d := m.decide(3)
	for c, want := range map[combo]string{
		{"gpt-6-luna", "medium"}:    "out missed twice: s0-01",
		{"gpt-6-luna", "xhigh"}:     "out missed twice: s0-01",
		{"gpt-6-luna", "low"}:       "skipped the model failed",
		{"gpt-6.1-terra", "medium"}: "out missed twice: s0-02",
		{"gpt-6.1-terra", "low"}:    "skipped medium missed",
		{"gpt-6.2-sol", "high"}:     "skipped medium passed everything",
		{"gpt-6.3-astra", "low"}:    "done",
		{"gpt-6.3-astra", "xhigh"}:  "skipped medium passed everything",
	} {
		if v := d.verdicts[c]; !strings.HasPrefix(v.Status+" "+v.Reason, want) {
			t.Errorf("%s: %s %s, want %s", c, v.Status, v.Reason, want)
		}
	}
	if len(m.records[combo{"gpt-6-luna", "low"}]) > 0 || !slices.Contains(d.final, m.current()) || len(d.final) > 4 {
		t.Errorf("finalists %v", d.final)
	}
	// A close final can get more repeats. Finished runs stay.
	more := opened(t, home, answer, &turns)
	more.Repeats = 4
	if err := more.Run(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	for _, c := range d.final {
		if got := more.count(c, more.stage(3), true); !got.complete() || len(more.records[c]) != len(m.records[c])+2*len(more.stage(3)) {
			t.Errorf("%s has %d runs after more repeats, %d before", c, len(more.records[c]), len(m.records[c]))
		}
	}
	before := turns.Load()
	again := opened(t, home, answer, &turns)
	for stage := range 4 {
		if err := again.Run(t.Context(), stage); err != nil {
			t.Fatal(err)
		}
	}
	if turns.Load() != before {
		t.Errorf("%d turns ran again", turns.Load()-before)
	}
	again.Models, again.Levels = []string{"gpt-6-luna"}, []string{"low"}
	if err := again.Run(t.Context(), 1); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Error("a dropped combination was accepted:", err)
	}
	// A changed case needs a new checksum. A corrected expectation keeps the answers.
	path := filepath.Join(home, "sets", "owl", "s1-03.json")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), `"proposals":[],"reply":"yes"`, `"proposals":[],"containsAny":["yes","no"]`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	fixed := opened(t, home, answer, &turns)
	if err := fixed.Run(t.Context(), 1); err == nil {
		t.Fatal("a changed case ran without a new checksum")
	}
	if err := fixed.Freeze(t.Context(), 1, "both answers are right"); err != nil {
		t.Fatal(err)
	}
	if got := fixed.count(combo{"gpt-6.2-sol", "low"}, fixed.stage(1), false); len(got.failed) != 0 || !got.complete() {
		t.Errorf("stored answers were not graded again: %v", got.failed)
	}
}

// A refusal pauses everyone and is never held against the model. The plan's
// limit stops every process until someone clears it.
func TestComparisonRefusals(t *testing.T) {
	home := comparison(t, "owl")
	var turns atomic.Int64
	limit := false
	m := opened(t, home, func(combo, string) (string, error) {
		if turns.Load()%5 == 0 {
			return "", turn.ErrOverloaded
		}
		if limit {
			return "", errStopped
		}
		return "yes", nil
	}, &turns)
	if err := m.Freeze(t.Context(), 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	for c, list := range m.records {
		for _, r := range list {
			if !r.Passed {
				t.Errorf("%s failed %s: %v", c, r.Case, r.Failures)
			}
		}
	}
	if err := StopAll(home, "limit", ""); err != nil {
		t.Fatal(err)
	}
	if err := opened(t, home, nil, &turns).Run(t.Context(), 0); !errors.Is(err, errStopped) {
		t.Error("ran in spite of the stop switch:", err)
	}
	if err := StopAll(home, "", "reset"); err != nil {
		t.Fatal(err)
	}
}

// Nine processes share three places, one budget and the queue for quiet.
func TestSharedLimitsAcrossProcesses(t *testing.T) {
	if home := os.Getenv("COMPARE_CHILD"); home != "" {
		s, err := openShared(home)
		if err != nil {
			t.Fatal(err)
		}
		s.unit = time.Millisecond
		setting := os.Getenv("COMPARE_SETTING")
		log, err := os.OpenFile(filepath.Join(home, "log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if setting == "jay" {
			leave, err := s.quiet(t.Context(), setting)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fmt.Fprintf(log, "quiet %d\n", time.Now().UnixNano())
			time.Sleep(200 * time.Millisecond)
			_, _ = fmt.Fprintf(log, "noise %d\n", time.Now().UnixNano())
			if err := leave(); err != nil {
				t.Fatal(err)
			}
			return
		}
		for range 6 {
			release, err := s.begin(t.Context(), setting, false)
			if errors.Is(err, errBudget) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fmt.Fprintf(log, "+ %d\n", time.Now().UnixNano())
			time.Sleep(10 * time.Millisecond)
			_, _ = fmt.Fprintf(log, "- %d\n", time.Now().UnixNano())
			release()
		}
		return
	}
	home := comparison(t)
	limits := `{"parallel":3,"parallelPerSetting":2,"connectionsPerMinute":1000,"turns":40,"credits":1000}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(limits), 0o600); err != nil {
		t.Fatal(err)
	}
	var children []*exec.Cmd
	for _, setting := range []string{"wren", "pip", "call", "quick", "kite", "robin", "lark", "owl", "jay"} {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSharedLimitsAcrossProcesses$")
		c.Env = append(os.Environ(), "COMPARE_CHILD="+home, "COMPARE_SETTING="+setting)
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, c)
	}
	for _, c := range children {
		if err := c.Wait(); err != nil {
			t.Error(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(home, "log"))
	if err != nil {
		t.Fatal(err)
	}
	type event struct {
		at   int64
		kind string
	}
	var events []event
	for line := range strings.Lines(string(data)) {
		var e event
		if _, err := fmt.Sscan(line, &e.kind, &e.at); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	slices.SortFunc(events, func(a, b event) int { return int(a.at - b.at) })
	running, most, turns, quiet := 0, 0, 0, false
	for _, e := range events {
		switch e.kind {
		case "+":
			running++
			turns++
			if quiet {
				t.Error("a turn started during a speed measurement")
			}
		case "-":
			running--
		case "quiet":
			quiet = true
			if running > 0 {
				t.Error("quiet began while a turn ran")
			}
		case "noise":
			quiet = false
		}
		most = max(most, running)
	}
	if most > 3 || most < 2 || turns != 40 {
		t.Errorf("%d turns at the same time, %d in total", most, turns)
	}
}

// Roles share the total, but nobody starves and the finals come first.
func TestSharedTotal(t *testing.T) {
	l := Limits{Turns: 1000, Credits: 100}
	p := policy{Minimum: map[string]Budget{"pip": {100, 10}, "owl": {100, 10}, "jay": {100, 10}}, Finals: map[string]Budget{"pip": {200, 20}}, Last: map[string]Budget{"jay": {100, 10}}}
	for _, tc := range []struct {
		name   string
		used   map[string]Budget
		finals map[string]Budget
		group  string
		final  bool
		ok     bool
	}{
		{"far beyond its share while there is room", map[string]Budget{"lark": {450, 45}}, nil, "lark", false, true},
		{"other minimums and the finals are kept", map[string]Budget{"lark": {500, 55}}, nil, "lark", false, false},
		{"jay stops earlier", map[string]Budget{"lark": {300, 35}, "jay": {150, 15}}, nil, "jay", false, false},
		{"jay keeps its minimum", map[string]Budget{"lark": {500, 80}}, nil, "jay", false, true},
		{"finals may use what other work may not", map[string]Budget{"lark": {500, 60}, "pip": {100, 15}}, nil, "pip", true, true},
		{"finals leave the minimums", map[string]Budget{"lark": {500, 60}, "pip": {100, 25}}, nil, "pip", true, false},
		{"finished finals free their share", map[string]Budget{"lark": {450, 50}, "pip": {200, 25}}, map[string]Budget{"pip": {200, 20}}, "lark", false, true},
		{"a full set elsewhere is ordinary work", map[string]Budget{"lark": {500, 55}}, nil, "lark", true, false},
		{"nothing passes the total", map[string]Budget{"lark": {500, 100}}, nil, "pip", true, false},
	} {
		if err := p.allow(l, tc.used, tc.finals, tc.group, tc.final); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// A minimum that names only credits still counts.
	p = policy{Minimum: map[string]Budget{"jay": {Credits: 20}, "pip": {Credits: 60}}}
	used := map[string]Budget{"jay": {300, 15}, "lark": {100, 30}}
	if err := p.allow(l, used, nil, "jay", false); err != nil {
		t.Error("a minimum in credits alone was ignored:", err)
	}
	if err := p.allow(l, used, nil, "lark", false); err == nil {
		t.Error("another role took a reserved minimum")
	}
}
