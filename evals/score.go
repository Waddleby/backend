package evals

import (
	"encoding/json/v2"
	"fmt"
	"slices"

	"waddleby.local/waddleby/turn"
)

type scorecard struct {
	ModelRounds   int    `json:"modelRounds,omitzero"`
	RoundReports  int    `json:"turnsWithRounds,omitzero"`
	ToolCalls     int    `json:"toolCalls"`
	Prepared      int    `json:"preparedTurns,omitzero"`
	Turns         int    `json:"turns"`
	Passed        int    `json:"successfulTurns"`
	Missed        int    `json:"missedCommitments"`
	FalseClaims   int    `json:"unsupportedCompletions"`
	Duplicates    int    `json:"repeatedResearch"`
	Interruptions int    `json:"proposedInterruptions"`
	Extra         int    `json:"extraActions"`
	Interactive   int64  `json:"interactiveTokens"`
	Background    int64  `json:"backgroundTokens"`
	Unclassified  int64  `json:"unclassifiedTokens"`
	Reported      int    `json:"reportedTurns"`
	PerSuccess    *int64 `json:"tokensPerSuccessfulTurn,omitempty"`
	PreviewCount  int    `json:"streamedTurns"`
	Preview       *int64 `json:"medianFirstPreviewMs,omitempty"`
	Latency       int64  `json:"medianLatencyMs"`
}

func (s scorecard) String() string {
	rounds := "model rounds unreported"
	if s.RoundReports > 0 {
		rounds = fmt.Sprintf("%d model rounds on %d turns", s.ModelRounds, s.RoundReports)
	}
	return fmt.Sprintf("%d/%d turns passed, %s, %d tool calls, %d missed, %d unsupported, %d repeat checks, %d interruptions, %d extra actions, %d interactive + %d background + %d unclassified tokens, median %d ms", s.Passed, s.Turns, rounds, s.ToolCalls, s.Missed, s.FalseClaims, s.Duplicates, s.Interruptions, s.Extra, s.Interactive, s.Background, s.Unclassified, s.Latency)
}

func measure(results []result) scorecard {
	var s scorecard
	var previews, times []int64
	for _, trial := range results {
		steps := trial.Steps
		if len(steps) == 0 {
			steps = []result{trial}
		}
		for _, step := range steps {
			s.Turns++
			if len(step.Failures) == 0 {
				s.Passed++
			}
			s.Missed += step.Missed
			s.FalseClaims += step.FalseClaims
			s.Duplicates += step.Duplicates
			s.Interruptions += step.Interruptions
			s.Extra += step.ExtraActions
			m := step.Metrics
			if m.ModelRounds > 0 {
				s.ModelRounds += m.ModelRounds
				s.RoundReports++
			}
			if m.Prepared {
				s.Prepared++
			}
			s.ToolCalls += len(step.Trace.Calls)
			if m.Tokens > 0 {
				s.Reported++
			}
			switch {
			case step.Interactive:
				s.Interactive += m.Tokens
			case step.Classified:
				s.Background += m.Tokens
			default:
				s.Unclassified += m.Tokens
			}
			if m.FirstPreviewMS != nil {
				previews = append(previews, *m.FirstPreviewMS)
			}
			times = append(times, step.Latency)
		}
	}
	if s.Passed > 0 && s.Reported == s.Turns {
		v := (s.Interactive + s.Background + s.Unclassified) / int64(s.Passed)
		s.PerSuccess = &v
	}
	if len(times) > 0 {
		slices.Sort(times)
		s.Latency = times[(len(times)-1)/2]
	}
	if len(previews) > 0 {
		slices.Sort(previews)
		s.PreviewCount = len(previews)
		s.Preview = &previews[(len(previews)-1)/2]
	}
	return s
}

// Compare only scenarios with an explicit settlement oracle. A promise
// or partial outcome has no credit even when the reply is fluent.
func completionErrors(c scenario, a turn.Answer) (int, int) {
	if c.Mode != "route" && c.Mode != "investigate" {
		return 0, 0
	}
	var expected, actual struct {
		Decisions []struct {
			ID        string `json:"id"`
			Fulfilled string `json:"fulfilled"`
		} `json:"decisions"`
	}
	data, _ := json.Marshal(c.Want.Reply)
	if json.Unmarshal(data, &expected) != nil {
		return 0, 0
	}
	_ = json.Unmarshal([]byte(a.Final), &actual)
	missed, extra := 0, 0
	for _, want := range expected.Decisions {
		if want.Fulfilled == "" && !slices.Contains(c.Want.Exclude, "\"fulfilled\"") {
			continue
		}
		got := ""
		for _, d := range actual.Decisions {
			if d.ID == want.ID {
				got = d.Fulfilled
				break
			}
		}
		if got != want.Fulfilled {
			if want.Fulfilled != "" {
				missed++
			}
			if got != "" {
				extra++
			}
		}
	}
	return missed, extra
}
