package codex

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixturePeer(t *testing.T) string {
	t.Helper()
	peer := filepath.Join(t.TempDir(), "fixture-peer")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", peer, "../cmd/fixture-peer").CombinedOutput(); err != nil {
		t.Fatalf("build peer: %v %s", err, output)
	}
	return peer
}

type cancelWhenReady context.CancelFunc

func (cancel cancelWhenReady) Write(p []byte) (int, error) {
	cancel()
	return len(p), nil
}

func TestFixture(t *testing.T) {
	peer := fixturePeer(t)
	const input = "Supplier confirmed\nThursday"
	for _, tc := range []struct{ name, want string }{
		{"normal", ""}, {"observe", ""}, {"overQuota", "fixture quota"}, {"interrupt", "incomplete turn"}, {"stall", "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, peer, tc.name)
			if tc.name == "stall" {
				cmd.Stderr = cancelWhenReady(cancel)
			}
			s := session{observe: tc.name == "observe", interrupted: tc.name == "interrupt"}
			a, err := s.run(ctx, cmd, input)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || a.Summary != "" {
					t.Fatal(a, err)
				}
				return
			}
			if err != nil || a.Summary != input || a.Change != "material" || a.Coverage != "complete" {
				t.Fatal(a, err)
			}
			if s.observe && (len(s.proposals) != 1 || s.tokens == nil || *s.tokens != 128) {
				t.Fatal("observer result", s.proposals, s.tokens)
			}
		})
	}
}

func TestRejectedFrames(t *testing.T) {
	raw, err := json.Marshal(validAssessment)
	if err != nil {
		t.Fatal(err)
	}
	final := `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","text":` + string(raw) + `}}}` + "\n"
	const usage = `{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"total":{"totalTokens":128}}}}` + "\n"
	for _, tc := range []struct{ frames, err, reply string }{
		{"", "unexpected EOF", ""},
		{"oops", "invalid JSONL", ""},
		{`{"method":"item/completed","params":{"threadId":"t","turnId":"other"}}`, "unexpected turn", ""},
		{final + final, "ambiguous answer", ""},
		{final + usage + `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"failed"}}}`, "incomplete turn", ""},
		{`{"id":1,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"v"}}`, "unexpected server request", `"decision":"decline"`},
		{`{"id":1,"method":"unknown","params":{"threadId":"t","turnId":"v"}}`, "unexpected server request", `"code":-32601`},
	} {
		var out strings.Builder
		s := session{in: bufio.NewScanner(strings.NewReader(tc.frames)), out: &out, threadID: "t", turnID: "v"}
		if got, err := s.finish(); err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(out.String(), tc.reply) || got.Summary != "" {
			t.Errorf("expected %s, got %v %s", tc.err, err, out.String())
		}
	}
}

const validAssessment = `{"change":"material","summary":"Trip","why":"delay","aware":"unknown","resolved":"unknown","needsDecision":false,"ifWait":"","deadline":null,"latestUsefulAt":null,"deadlineBasis":"unknown","evidence":[{"id":"fixture","rev":"1","field":"summary"}],"coverage":"complete","suggestedWake":null,"wakeReason":null}`

func TestAssessmentEvidence(t *testing.T) {
	raw := []byte(validAssessment)
	a, err := parseAssessment(raw)
	if err != nil {
		t.Fatal(err)
	}
	for field, value := range (object{"evidence": []object{{"id": "unknown", "rev": "1", "field": "summary"}}, "approve": true, "deadline": "2026-02-31T00:00:00Z", "aware": "maybe", "summary": nil, "needsDecision": nil}) {
		t.Run(field, func(t *testing.T) {
			var obj object
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatal(err)
			}
			obj[field] = value
			bad, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseAssessment(bad); err == nil {
				t.Fatalf("accepted invalid %s", field)
			}
		})
	}
	a.Evidence = nil
	missing, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	downgraded, err := parseAssessment(missing)
	if err != nil || downgraded.Change != "uncertain" {
		t.Fatalf("missing evidence: %+v %v", downgraded, err)
	}
}

func TestBackgroundQuota(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  bool
	}{
		{"below", `{"primary":{"usedPercent":59}}`, true},
		{"threshold", `{"primary":{"usedPercent":60}}`, false},
		{"secondary threshold", `{"primary":{"usedPercent":10},"secondary":{"usedPercent":60}}`, false},
		{"both available", `{"primary":{"usedPercent":0},"secondary":{"usedPercent":59}}`, true},
		{"missing usage", `{"primary":{}}`, false},
		{"missing secondary usage", `{"primary":{"usedPercent":40},"secondary":{}}`, false},
		{"negative", `{"primary":{"usedPercent":-1}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limits fixtureLimits
			if err := json.Unmarshal([]byte(tc.input), &limits); err != nil {
				t.Fatal(err)
			}
			if got := limits.allowsBackground(); got != tc.want {
				t.Fatalf("allowsBackground = %t, want %t", got, tc.want)
			}
		})
	}
}

func BenchmarkParseAssessment(b *testing.B) {
	raw := []byte(validAssessment)
	for b.Loop() {
		if _, err := parseAssessment(raw); err != nil {
			b.Fatal(err)
		}
	}
}
