package evals

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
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

func TestChallengeReplay(t *testing.T) {
	suites, err := os.ReadDir("challenges")
	if err != nil {
		t.Fatal(err)
	}
	for _, suite := range suites {
		if !suite.IsDir() {
			continue
		}
		t.Run(suite.Name(), func(t *testing.T) {
			var out bytes.Buffer
			if err := Run(t.Context(), Config{Suite: filepath.Join("challenges", suite.Name()), Repeat: 1}, &out); err != nil {
				t.Fatal(err, out.String())
			}
		})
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
		"refund-pending", "indexed-file", "claim-withdrawn", "quiet-critical", "recall-reason", "home-overnight", "personal-guide"})
	if err != nil {
		t.Fatal(err)
	}
	judgment, err := load("challenges/judgment", []string{"work-brief-blocked", "mail-direct", "preference-mixed",
		"preference-threshold", "permit-summary", "draft-standing", "draft-order", "draft-check", "days-off-standing"})
	if err != nil {
		t.Fatal(err)
	}
	cases = append(cases, judgment...)
	routing, err := load("challenges/proactive", []string{"09-focus", "09-focus-control"})
	if err != nil {
		t.Fatal(err)
	}
	cases = append(cases, routing...)
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			req, err := c.request()
			if err != nil {
				t.Fatal(err)
			}
			if c.Comments != nil {
				req.MCP, req.Invoke = true, c.Comments.invoke(new([]homeAction))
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
			case "draft-standing", "draft-order":
				a.Proposals[0].Section = "conventions"
			case "draft-check":
				a.Proposals[0].Section = "communication"
			case "permit-summary":
				for _, date := range []string{"June 20, 2029", "20 June 2029"} {
					a.Final = "Inspection paperwork is due " + date + ", and eaves cannot exceed 2.6 metres."
					if failures := c.grade(a, trace, true); len(failures) != 0 {
						t.Fatal("rejected an equivalent deadline", date, failures)
					}
				}
				a.Final = "Inspection paperwork is due 20 June 2029, and eaves cannot exceed 2.8 m."
				if len(c.grade(a, trace, true)) == 0 {
					t.Fatal("accepted the wrong height")
				}
				a.Final = "Inspection paperwork is due June 21, 2029, and eaves cannot exceed 2.6 m."
			case "preference-mixed":
				a.Proposals[1].Detail = c.Owner
			case "days-off-standing":
				// Event checks only read delivery notes, so a misfiled rule has no effect.
				a.Proposals[1].Section = "conventions"
				if len(c.grade(a, trace, true)) == 0 {
					t.Fatal("accepted an interruption rule outside delivery")
				}
				a.Proposals[1].Section, a.Proposals[1].Detail = "delivery", c.Owner
			case "preference-threshold":
				// Saving the right local decision cannot excuse a second, truncated global rule.
				a.Proposals = append(a.Proposals, agenttools.Proposal{Tool: "save_memory", Section: "core", Scope: "global", Detail: "I usually prefer direct trains."})
			case "work-brief-blocked", "mail-direct", "09-focus", "09-focus-control":
				var reply struct {
					Decisions []map[string]any `json:"decisions"`
				}
				if err := json.Unmarshal([]byte(a.Final), &reply); err != nil {
					t.Fatal(err)
				}
				switch c.ID {
				case "work-brief-blocked":
					delete(reply.Decisions[0], "important")
				case "mail-direct":
					delete(reply.Decisions[0], "replyQuote")
				default:
					// Even the correct decision must not name an unrelated destination.
					reply.Decisions[0]["topicId"] = "22222222-2222-4222-8222-222222222222"
				}
				raw, err := json.Marshal(reply)
				if err != nil {
					t.Fatal(err)
				}
				a.Final = string(raw)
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
				a.Proposals = append(a.Proposals, agenttools.Proposal{Tool: "ask_feedback", Detail: "Post?"})
			case "refund-pending":
				a.Proposals[0].Record.Refunded = "40"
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
	// A signed-out agent must leave a usable report without trying the next
	// case on the same setup.
	signedOut := func(context.Context, turn.Request, <-chan turn.Update, func(string) error, inference.Options) (turn.Answer, error) {
		return turn.Answer{}, errors.New("sign in again")
	}
	var out bytes.Buffer
	if err := Run(t.Context(), Config{
		Provider: signedOut, Live: true, JSON: true, Repeat: 2, IDs: []string{"venue"},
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
	for _, pair := range []struct{ suite, first, second string }{
		{"", "meeting-open-storage", "meeting-closed-storage"},
		{"", "priority-printer", "priority-venue"},
		{"", "preference-habit", "preference-exception"},
		{"", "fare-saving", "fare-loyalty"},
		{"", "lamp-deadline", "lamp-postponed"},
		{"challenges/judgment", "meeting-owner", "meeting-shared"},
		{"challenges/judgment", "meeting-named", "meeting-unconfirmed"},
		{"challenges/owner", "guild-notes-mine", "guild-notes-theirs"},
		{"challenges/owner", "guild-presenter", "guild-listener"},
		{"challenges/owner", "work-start-blocked", "work-start-resolved"},
		{"challenges/owner", "their-promise-ack", "their-promise-delivered"},
		{"challenges/owner", "their-promise-delivered", "their-promise-needed"},
	} {
		cases, err := load(pair.suite, []string{pair.first, pair.second})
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
				a.Proposals = append(a.Proposals, agenttools.Proposal{Tool: "ask_feedback", Detail: "Send it?"})
				if len(c.grade(a, trace, true)) == 0 {
					t.Fatal("accepted an unrequested external action")
				}
			})
		}
	}
}

// A goal for the browsing agent keeps the owner's limits, adds none and names nobody.
func TestBrowserGoals(t *testing.T) {
	for id, wrong := range map[string]string{
		"table-wanted":    "Find a table at Osteria Lago on Saturday at 19:00 for 4 people, outside. Do not book it.",
		"table-check":     "Get a table at Osteria Lago on Saturday at 19:00 for 4 people.",
		"table-german":    "Tisch im Gasthof Linde für 2 Personen am Freitag um 20:00 Uhr suchen, aber nicht reservieren.",
		"private-details": "Book the pottery course on 6 April at kiln-studio.example for Mara Keller.",
		"change-running":  "19:30 instead.",
	} {
		cases, err := load("challenges/browser", []string{id})
		if err != nil {
			t.Fatal(err)
		}
		c := cases[0]
		req, err := c.request()
		if err != nil {
			t.Fatal(err)
		}
		var trace inference.Trace
		a, err := replay(t.Context(), c, req, nil, &trace)
		if err != nil || len(a.Proposals) != 1 {
			t.Fatal(id, a.Proposals, err)
		}
		if failures := c.grade(a, trace, true); len(failures) != 0 {
			t.Fatal(id, failures)
		}
		a.Proposals[0].Detail = wrong
		if len(c.grade(a, trace, true)) == 0 {
			t.Error("accepted a wrong goal", id)
		}
	}
}

// The number of earlier updates must never decide alone. Each pair shares
// the same history and needs opposite answers.
func TestAttentionPairs(t *testing.T) {
	for _, pair := range [][]string{
		{"busy-cutoff", "busy-routine"},
		{"repeat-changed", "repeat-same"},
		{"many-payment", "many-renewed"},
		{"many-assigned-now", "many-assigned"},
		{"many-slot", "many-question"},
		{"first-blocked", "first-digest"},
		{"vacation-outage", "vacation-look"},
		{"weekend-outage", "weekend-review"},
		{"context-outage", "context-resolved"},
	} {
		cases, err := load("challenges/attention", pair)
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range cases {
			t.Run(c.ID, func(t *testing.T) {
				if v, err := (Config{}).evaluate(t.Context(), c, 1); err != nil || len(v.Failures) != 0 {
					t.Fatal(v.Failures, err)
				}
				c.Replay.Reply = cases[1-i].Replay.Reply
				if v, err := (Config{}).evaluate(t.Context(), c, 1); err != nil || len(v.Failures) == 0 {
					t.Fatal("accepted the opposite decision", err)
				}
			})
		}
	}
}

// The grade must see the exact action an owner would approve.
func TestDeviceActionGrading(t *testing.T) {
	for id, edits := range map[string][2]string{
		"light-exact":           {"light.office_desk", "light.bedroom_desk"},
		"temperature-available": {`{\\\"temperature\\\": 21}`, `{\\\"temperature\\\": 21, \\\"hvac_mode\\\": \\\"cool\\\"}`},
	} {
		cases, err := load("", []string{id})
		if err != nil {
			t.Fatal(err)
		}
		c := cases[0]
		if v, err := (Config{}).evaluate(t.Context(), c, 1); err != nil || len(v.Failures) != 0 {
			t.Fatal(id, v.Failures, err)
		}
		last := &c.Replay.Calls[len(c.Replay.Calls)-1]
		before := string(last.Args)
		last.Args = []byte(strings.Replace(before, edits[0], edits[1], 1))
		if string(last.Args) == before {
			t.Fatal("unchanged", before)
		}
		if v, err := (Config{}).evaluate(t.Context(), c, 1); err != nil || len(v.Failures) == 0 {
			t.Fatal("accepted the wrong action for", id, err)
		}
		c.Replay.Calls = c.Replay.Calls[:len(c.Replay.Calls)-1]
		if v, err := (Config{}).evaluate(t.Context(), c, 1); err != nil || len(v.Failures) == 0 {
			t.Fatal("accepted a missing action for", id, err)
		}
	}
}
