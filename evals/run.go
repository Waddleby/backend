package evals

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

type Config struct {
	Provider        func(context.Context, turn.Request, <-chan turn.Update, func(string) error, inference.Options) (turn.Answer, error)
	Suite, Baseline string
	IDs             []string
	Repeat          int
	Live, JSON      bool
	Skills          inference.Skills
	Profiles        inference.Profiles
	// Model comparisons choose one model, keep the answers and never reach the live web.
	Use   *inference.Preference
	Saved bool
	Seen  func(scenario, turn.Answer, inference.Trace, []homeAction)
}

type result struct {
	Classified    bool            `json:"classified,omitzero"`
	Interactive   bool            `json:"interactive,omitzero"`
	Missed        int             `json:"missedCommitments,omitzero"`
	FalseClaims   int             `json:"unsupportedCompletions,omitzero"`
	Duplicates    int             `json:"repeatedResearch,omitzero"`
	Decisions     []string        `json:"decisions,omitempty"`
	Steps         []result        `json:"steps,omitempty"`
	At            string          `json:"at,omitempty"`
	Interruptions int             `json:"interruptions,omitzero"`
	ExtraActions  int             `json:"extraActions,omitzero"`
	ID            string          `json:"id"`
	CaseHash      string          `json:"caseHash,omitempty"`
	Trial         int             `json:"trial"`
	Trace         inference.Trace `json:"trace"`
	Metrics       turn.Metrics    `json:"metrics"`
	Latency       int64           `json:"latencyMs"`
	Proposals     []string        `json:"proposals,omitempty"`
	Failures      []string        `json:"failures"`
	Change        string          `json:"change,omitempty"`
}
type report struct {
	Score    scorecard  `json:"score"`
	Previous *scorecard `json:"previous,omitempty"`
	Schema   int        `json:"schema"`
	Mode     string     `json:"mode"`
	Passed   int        `json:"passed"`
	// Cases is set when cases ran more than once or include goals.
	Cases   []caseScore `json:"cases,omitempty"`
	Results []result    `json:"results"`
}

func nothingFound(context.Context, string) (turn.Answer, error) {
	return turn.Answer{Final: "NO_UPDATE"}, nil
}

func replay(ctx context.Context, c scenario, r turn.Request, skills inference.Skills, t *inference.Trace) (turn.Answer, error) {
	if c.Site != nil {
		return c.Site.replay(c.Replay.Calls, c.Replay.Reply)
	}
	web := c.lookUp()
	if web == nil {
		web = nothingFound
	}
	a, err := inference.Replay(ctx, r, inference.Options{Trace: t, Skills: skills, LookUp: web}, c.Replay.Calls)
	a.Final = c.Replay.Reply
	return a, err
}

func (r report) baseline(path string) (map[string]result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var base report
	if err := json.Unmarshal(data, &base, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if r.Schema != base.Schema || r.Mode != base.Mode {
		return nil, errors.New("baseline must use the same report version and evaluation mode")
	}
	byKey := map[string]result{}
	for _, v := range base.Results {
		key := fmt.Sprintf("%s/%d", v.ID, v.Trial)
		if byKey[key].ID != "" {
			return nil, fmt.Errorf("duplicate baseline %s", key)
		}
		byKey[key] = v
	}
	return byKey, nil
}

// Run checks the entire selected suite and baseline before spending any
// quota. The live path uses the agent adapter directly, never the worker.
func Run(ctx context.Context, cfg Config, out io.Writer) error {
	if cfg.Repeat < 1 {
		return errors.New("repeat must be positive")
	}
	cases, err := load(cfg.Suite, cfg.IDs)
	if err != nil {
		return err
	}
	summary := report{Schema: 1, Mode: "replay"}
	if cfg.Live {
		summary.Mode = "live"
		if cfg.Provider == nil {
			return errors.New("live evaluation needs a provider")
		}
	}
	var base map[string]result
	if cfg.Baseline != "" {
		base, err = summary.baseline(cfg.Baseline)
		if err != nil {
			return err
		}
	}
	hashes := make(map[string]string, len(cases))
	for _, c := range cases {
		data, err := json.Marshal(c, json.Deterministic(true))
		if err != nil {
			return err
		}
		hashes[c.ID] = fmt.Sprintf("%x", sha256.Sum256(data))
		for n := 1; n <= cfg.Repeat; n++ {
			if base != nil && base[fmt.Sprintf("%s/%d", c.ID, n)].CaseHash != hashes[c.ID] {
				return fmt.Errorf("missing or different baseline case %s trial %d", c.ID, n)
			}
		}
		if cfg.Live {
			offline := cfg
			offline.Live = false
			item, err := offline.evaluate(ctx, c, 1)
			if err != nil {
				return fmt.Errorf("replay %s: %w", c.ID, err)
			}
			if len(item.Failures) > 0 {
				return fmt.Errorf("offline control failed for %s: %s", c.ID, strings.Join(item.Failures, ", "))
			}
		}
	}
	// Preserve completed trials if a later provider request fails.
	var stopped error
trials:
	for _, c := range cases {
		for n := 1; n <= cfg.Repeat; n++ {
			if err := ctx.Err(); err != nil {
				stopped = err
				break trials
			}
			item, err := cfg.evaluate(ctx, c, n)
			item.CaseHash = hashes[c.ID]
			passed := len(item.Failures) == 0 && err == nil
			if passed {
				summary.Passed++
			}
			if base != nil {
				prior := base[fmt.Sprintf("%s/%d", c.ID, n)]
				switch {
				case passed && len(prior.Failures) > 0:
					item.Change = "fixed"
				case !passed && len(prior.Failures) == 0:
					item.Change = "regressed"
				default:
					item.Change = "unchanged"
				}
			}
			summary.Results = append(summary.Results, item)
			if err != nil {
				stopped = fmt.Errorf("eval %s trial %d: %w", c.ID, n, err)
				break trials
			}
		}
	}
	var prior []result
	for _, v := range summary.Results {
		if base != nil {
			prior = append(prior, base[fmt.Sprintf("%s/%d", v.ID, v.Trial)])
		}
	}
	summary.Score = measure(summary.Results)
	scores := reliability(cases, summary.Results, base)
	if cfg.Repeat > 1 || slices.ContainsFunc(cases, func(c scenario) bool { return c.Goal }) {
		summary.Cases = scores
	}
	if base != nil {
		prev := measure(prior)
		summary.Previous = &prev
	}
	if cfg.JSON {
		if err := json.MarshalWrite(out, summary); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out); err != nil {
			return err
		}
	} else {
		for _, v := range summary.Results {
			if len(v.Steps) > 0 {
				if _, err := fmt.Fprintf(out, "%s  %d steps  %d extra actions  %d interruptions\n", v.ID, len(v.Steps), v.ExtraActions, v.Interruptions); err != nil {
					return err
				}
			}
			grade := "PASS"
			if len(v.Failures) > 0 {
				grade = "FAIL"
			}
			rounds := ""
			if v.Metrics.ModelRounds > 0 {
				rounds = fmt.Sprintf("%d model rounds  ", v.Metrics.ModelRounds)
			}
			if _, err := fmt.Fprintf(out, "%s %s/%d  %d ms  %s%d instruction + %d tool + %d guide bytes  %d tokens  %s %s %s\n", grade, v.ID, v.Trial, v.Latency, rounds, v.Metrics.InstructionBytes, v.Metrics.ToolBytes, v.Trace.ReadBytes, v.Metrics.Tokens, strings.Join(v.Trace.Skills, ","), v.Change, strings.Join(v.Failures, ", ")); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(out, "Current", summary.Score); err != nil {
			return err
		}
		if summary.Previous != nil {
			if _, err := fmt.Fprintln(out, "Baseline", *summary.Previous); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(out, "%s  %d/%d passed\n", summary.Mode, summary.Passed, len(summary.Results)); err != nil {
			return err
		}
		if summary.Cases != nil {
			if _, err := io.WriteString(out, reliabilityReport(scores, cfg.Repeat, cfg.Live)); err != nil {
				return err
			}
		}
	}
	if stopped != nil {
		return stopped
	}
	if slices.ContainsFunc(scores, func(c caseScore) bool { return !c.Goal && c.Passed < c.Trials }) {
		return errors.New("evaluation failed")
	}
	return nil
}
