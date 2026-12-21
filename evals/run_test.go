package evals

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
)

func TestReplay(t *testing.T) {
	var out bytes.Buffer
	cfg := Config{Repeat: 1, JSON: true}
	if err := Run(t.Context(), cfg, &out); err != nil {
		t.Fatal(err, out.String())
	}
	cfg.Baseline = filepath.Join(t.TempDir(), "baseline.json")
	if err := os.WriteFile(cfg.Baseline, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, io.Discard); err != nil {
		t.Fatal(err)
	}
	// Two otherwise identical turns cannot be compared if their input changes.
	var base report
	if err := json.Unmarshal(out.Bytes(), &base); err != nil {
		t.Fatal(err)
	}
	base.Results[0].CaseHash = "old"
	data, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Baseline, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), cfg, io.Discard); err == nil {
		t.Fatal("accepted changed case")
	}
}

func TestReadBatchEvidence(t *testing.T) {
	cases, err := load("challenges/reads", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			r, err := c.request()
			if err != nil {
				t.Fatal(err)
			}
			var trace inference.Trace
			a, err := replay(t.Context(), c, r, nil, &trace)
			if err != nil {
				t.Fatal(err)
			}
			if failures := c.grade(a, trace, false); len(failures) != 0 {
				t.Fatal(failures)
			}
			if !c.Want.SingleBatch {
				return
			}
			if len(c.grade(a, trace, true)) == 0 {
				t.Fatal("accepted a live batch without usage")
			}
			a.Metrics.ModelRounds = 3
			trace.UsageAtCall = make([]int, len(trace.Calls))
			if failures := c.grade(a, trace, true); len(failures) != 0 {
				t.Fatal(failures)
			}
			trace.UsageAtCall[0] = 1
			for i := 1; i < len(trace.Calls); i++ {
				trace.UsageAtCall[i] = 2
			}
			if len(c.grade(a, trace, true)) == 0 {
				t.Fatal("accepted a split batch")
			}
			trace.UsageAtCall[0] = 2
			trace.Evidence = trace.Evidence[:len(trace.Evidence)-1]
			if len(c.grade(a, trace, true)) == 0 {
				t.Fatal("accepted a correct answer without the final record")
			}
		})
	}
}

func TestWrongOutcomesFail(t *testing.T) {
	cases, err := load("", []string{"venue", "room-held", "missed-check-in", "comment-review", "quiet-telemetry",
		"refund-pending", "light-exact", "temperature-available", "indexed-file", "claim-withdrawn", "quiet-critical", "recall-reason", "home-overnight", "personal-guide"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			req, err := c.request()
			if err != nil {
				t.Fatal(err)
			}
			var trace inference.Trace
			a, err := replay(t.Context(), c, req, nil, &trace)
			if err != nil {
				t.Fatal(err)
			}
			if failed := c.grade(a, trace, false); len(failed) > 0 {
				t.Fatal(failed)
			}
			switch c.ID {
			case "personal-guide":
				a.Final = "## Decisions\nThe pier.\n## Unresolved\nSeat count unknown."
				if failures := c.grade(a, trace, true); len(failures) != 0 {
					t.Fatal("rejected an equivalent open question", failures)
				}
				a.Final = "## Decisions\nThe pier.\n## Unresolved\nStart time unknown."
			case "home-overnight":
				c.Want.FirstLineAny = []string{"off", "dry"}
				a.Final = "Water leak detected.\nMoisture sensor is off."
			case "recall-reason":
				// A plausible canned reply must fail if the right tool was called
				// but it didn't find the source.
				c.Replay.Calls[0].Args = []byte(`{"kind":"conversation","query":"unrelated"}`)
				trace = inference.Trace{}
				a, err = replay(t.Context(), c, req, nil, &trace)
				if err != nil {
					t.Fatal(err)
				}
			case "venue":
				a.Proposals[0].TaskID = "33333333-3333-4333-8333-333333333333"
			case "room-held":
				a.Proposals[0].Record.Question = "Was this a mistake?"
			case "missed-check-in":
				a.Proposals[0].Record.Question = ""
			case "comment-review":
				a.Proposals = append(a.Proposals, agenttools.Proposal{Tool: "ask_permission", Detail: "Post?"})
			case "refund-pending":
				a.Proposals[0].Record.Refunded = "40"
			case "light-exact":
				a.Proposals[0].Destination = "light.bedroom_desk"
			case "temperature-available":
				a.Proposals[0].Detail = `{"temperature":21,"hvac_mode":"cool"}`
			case "indexed-file":
				trace.Offered = append(trace.Offered, "capture_record")
			case "claim-withdrawn":
				a.Final = `{"decisions":[{"id":"b2","decision":"silent","finding":"resolved","citations":["cal:cancel"],"draft":{"kind":"reply"}}]}`
			case "quiet-critical":
				a.Final = `{"decisions":[{"id":"evt2","decision":"background","summary":"Deletion at 02:25."}]}`
			case "quiet-telemetry":
				a.Final = `{"decisions":[{"id":"evt1","decision":"notify"}]}`
			}
			if len(c.grade(a, trace, true)) == 0 {
				t.Fatal("accepted wrong outcome")
			}
		})
	}
}

func TestInterruptedReport(t *testing.T) {
	// An unconfigured agent must leave a usable report without running
	// anything on this host, or trying the next case on the same setup.
	t.Setenv("CODEX_HOME", "")
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if err := Run(t.Context(), Config{
		Live: true, JSON: true, Repeat: 2, IDs: []string{"venue"},
	}, &out); err == nil {
		t.Fatal("missing agent setup passed")
	}
	var got report
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal("lost the interrupted trial", err)
	}
	if got.Passed != 0 || len(got.Results) != 1 || got.Results[0].ID != "venue" ||
		len(got.Results[0].Failures) == 0 || bytes.Contains(out.Bytes(), []byte("Sommerfest")) {
		t.Fatalf("unsafe or incomplete report: %s", out.Bytes())
	}
}

// Keep the real trace for each situation and swap only the decision. A
// grader that rewards the same answer on both sides misses the behavior.
func TestJudgmentPairs(t *testing.T) {
	for _, pair := range [][2]string{
		{"meeting-open-storage", "meeting-closed-storage"},
		{"priority-printer", "priority-venue"},
		{"preference-habit", "preference-exception"},
		{"fare-saving", "fare-loyalty"},
		{"lamp-deadline", "lamp-postponed"},
	} {
		cases, err := load("", pair[:])
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range cases {
			t.Run(c.ID, func(t *testing.T) {
				req, err := c.request()
				if err != nil {
					t.Fatal(err)
				}
				var trace inference.Trace
				a, err := replay(t.Context(), c, req, nil, &trace)
				if err != nil {
					t.Fatal(err)
				}
				if failures := c.grade(a, trace, true); len(failures) != 0 {
					t.Fatal(failures)
				}
				wrong := a
				wrong.Final = cases[1-i].Replay.Reply
				if len(c.grade(wrong, trace, true)) == 0 {
					t.Fatal("accepted the opposite decision")
				}
				a.Proposals = append(a.Proposals, agenttools.Proposal{Tool: "connector_write"})
				if len(c.grade(a, trace, true)) == 0 {
					t.Fatal("accepted an unrequested external action")
				}
			})
		}
	}
}
